package alerts

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/netguard"
)

// Message is what a channel delivers. Text only: no amounts beyond what the alert already says.
type Message struct {
	Title    string
	Body     string
	URL      string
	Critical bool
	Count    int
}

// Channel delivers a message somewhere.
type Channel interface {
	Kind() string
	Send(ctx context.Context, m Message) error
}

// Config is a channel's stored configuration. Secret fields are sealed at rest by the store.
type Config struct {
	Kind string            `json:"kind"`
	Name string            `json:"name"`
	Opts map[string]string `json:"opts"`
}

// Secret option names: sealed in the database, never returned to the app.
var secretOpts = map[string]bool{"token": true, "password": true, "secret": true, "user_key": true, "webhook_url": true, "app_token": true}

// Kinds of channel.
const (
	KindPush     = "push"
	KindEmail    = "email"
	KindNtfy     = "ntfy"
	KindGotify   = "gotify"
	KindPushover = "pushover"
	KindTelegram = "telegram"
	KindMatrix   = "matrix"
	KindDiscord  = "discord"
	KindWebhook  = "webhook"
)

// Kinds lists every kind that can be configured (push and the inbox are built in).
var Kinds = []string{KindEmail, KindNtfy, KindGotify, KindPushover, KindTelegram, KindMatrix, KindDiscord, KindWebhook}

// ErrConfig means a channel is missing something it needs.
var ErrConfig = errors.New("alerts: that channel is not set up completely")

// httpClient returns the outbound client. A user-configured self-hosted
// endpoint (ntfy, Gotify) may sit on a private address, so private addresses are
// allowed only when the owner turned "allow private address" on for that channel.
func httpClient(o map[string]string) *http.Client {
	if o["allow_private"] == "true" {
		return &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return netguard.NewOutboundClient()
}

func need(o map[string]string, keys ...string) error {
	for _, k := range keys {
		if strings.TrimSpace(o[k]) == "" {
			return fmt.Errorf("%w: %s", ErrConfig, k)
		}
	}
	return nil
}

func do(ctx context.Context, c *http.Client, req *http.Request) error {
	req = req.WithContext(ctx)
	resp, err := c.Do(req)
	if err != nil {
		return errors.New("alerts: the channel could not be reached")
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("alerts: the channel answered HTTP %d", resp.StatusCode)
	}
	return nil
}

type httpChannel struct {
	kind string
	send func(ctx context.Context, c *http.Client, o map[string]string, m Message) (*http.Request, error)
	o    map[string]string
}

func (h httpChannel) Kind() string { return h.kind }
func (h httpChannel) Send(ctx context.Context, m Message) error {
	req, err := h.send(ctx, httpClient(h.o), h.o, m)
	if err != nil {
		return err
	}
	return do(ctx, httpClient(h.o), req)
}

func text(m Message) string {
	if m.Body == "" {
		return m.Title
	}
	return m.Title + ": " + m.Body
}

// NewChannel builds a channel from its configuration.
func NewChannel(c Config) (Channel, error) {
	o := c.Opts
	if o == nil {
		o = map[string]string{}
	}
	switch c.Kind {
	case KindNtfy:
		if err := need(o, "url", "topic"); err != nil {
			return nil, err
		}
		return httpChannel{KindNtfy, func(ctx context.Context, _ *http.Client, o map[string]string, m Message) (*http.Request, error) {
			req, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(o["url"], "/")+"/"+url.PathEscape(o["topic"]), strings.NewReader(m.Body))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Title", m.Title)
			if m.Critical {
				req.Header.Set("Priority", "high")
			}
			if o["token"] != "" {
				req.Header.Set("Authorization", "Bearer "+o["token"])
			}
			return req, nil
		}, o}, nil
	case KindGotify:
		if err := need(o, "url", "token"); err != nil {
			return nil, err
		}
		return httpChannel{KindGotify, func(ctx context.Context, _ *http.Client, o map[string]string, m Message) (*http.Request, error) {
			prio := 4
			if m.Critical {
				prio = 8
			}
			b, _ := json.Marshal(map[string]any{"title": m.Title, "message": m.Body, "priority": prio})
			req, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(o["url"], "/")+"/message", bytes.NewReader(b))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Gotify-Key", o["token"])
			return req, nil
		}, o}, nil
	case KindPushover:
		if err := need(o, "app_token", "user_key"); err != nil {
			return nil, err
		}
		return httpChannel{KindPushover, func(ctx context.Context, _ *http.Client, o map[string]string, m Message) (*http.Request, error) {
			base := o["url"]
			if base == "" {
				base = "https://api.pushover.net"
			}
			f := url.Values{"token": {o["app_token"]}, "user": {o["user_key"]}, "title": {m.Title}, "message": {m.Body}}
			if m.Critical {
				f.Set("priority", "1")
			}
			req, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(base, "/")+"/1/messages.json", strings.NewReader(f.Encode()))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return req, nil
		}, o}, nil
	case KindTelegram:
		if err := need(o, "token", "chat_id"); err != nil {
			return nil, err
		}
		return httpChannel{KindTelegram, func(ctx context.Context, _ *http.Client, o map[string]string, m Message) (*http.Request, error) {
			base := o["url"]
			if base == "" {
				base = "https://api.telegram.org"
			}
			b, _ := json.Marshal(map[string]any{"chat_id": o["chat_id"], "text": text(m)})
			req, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(base, "/")+"/bot"+o["token"]+"/sendMessage", bytes.NewReader(b))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			return req, nil
		}, o}, nil
	case KindMatrix:
		if err := need(o, "url", "token", "room"); err != nil {
			return nil, err
		}
		return httpChannel{KindMatrix, func(ctx context.Context, _ *http.Client, o map[string]string, m Message) (*http.Request, error) {
			b, _ := json.Marshal(map[string]any{"msgtype": "m.text", "body": text(m)})
			txn := strconv.FormatInt(time.Now().UnixNano(), 36)
			req, err := http.NewRequest(http.MethodPut, strings.TrimSuffix(o["url"], "/")+"/_matrix/client/v3/rooms/"+url.PathEscape(o["room"])+"/send/m.room.message/"+txn, bytes.NewReader(b))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+o["token"])
			return req, nil
		}, o}, nil
	case KindDiscord:
		if err := need(o, "webhook_url"); err != nil {
			return nil, err
		}
		return httpChannel{KindDiscord, func(ctx context.Context, _ *http.Client, o map[string]string, m Message) (*http.Request, error) {
			b, _ := json.Marshal(map[string]any{"content": text(m)})
			req, err := http.NewRequest(http.MethodPost, o["webhook_url"], bytes.NewReader(b))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			return req, nil
		}, o}, nil
	case KindWebhook:
		if err := need(o, "url", "secret"); err != nil {
			return nil, err
		}
		return httpChannel{KindWebhook, func(ctx context.Context, _ *http.Client, o map[string]string, m Message) (*http.Request, error) {
			b, _ := json.Marshal(map[string]any{"title": m.Title, "body": m.Body, "url": m.URL, "critical": m.Critical, "count": m.Count})
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			req, err := http.NewRequest(http.MethodPost, o["url"], bytes.NewReader(b))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Sofar-Timestamp", ts)
			req.Header.Set("X-Sofar-Signature", Sign(o["secret"], ts, b))
			return req, nil
		}, o}, nil
	case KindEmail:
		if err := need(o, "addr", "from", "to"); err != nil {
			return nil, err
		}
		return emailChannel{o}, nil
	}
	return nil, fmt.Errorf("%w: unknown kind %q", ErrConfig, c.Kind)
}

// Sign is the signature of a webhook: HMAC-SHA256 over the timestamp, a dot and the body.
func Sign(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Verify checks a signature in constant time.
func Verify(secret, timestamp string, body []byte, sig string) bool {
	return hmac.Equal([]byte(Sign(secret, timestamp, body)), []byte(sig))
}

// sendMail is smtp.SendMail over a connection that is refused unless the address is public (or the owner allowed a
// private mail server), so the mail channel cannot be aimed at the server's own network.
func sendMail(ctx context.Context, addr string, auth smtp.Auth, from, to string, msg []byte, allowPrivate bool) error {
	var conn net.Conn
	var err error
	if allowPrivate {
		conn, err = (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = netguard.DialPublic(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	host, _, _ := net.SplitHostPort(addr)
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if err = c.Hello("localhost"); err != nil {
		return err
	}
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err = c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	if auth != nil {
		if ok, _ := c.Extension("AUTH"); ok {
			if err = c.Auth(auth); err != nil {
				return err
			}
		}
	}
	if err = c.Mail(from); err != nil {
		return err
	}
	if err = c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err = w.Write(msg); err != nil {
		return err
	}
	if err = w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

type emailChannel struct{ o map[string]string }

func (emailChannel) Kind() string { return KindEmail }

func (e emailChannel) Send(ctx context.Context, m Message) error {
	o := e.o
	for _, v := range []string{o["from"], o["to"], m.Title} {
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("%w: line breaks are not allowed in headers", ErrConfig)
		}
	}
	msg := "From: " + o["from"] + "\r\nTo: " + o["to"] + "\r\nSubject: " + m.Title + "\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + m.Body + "\r\n"
	var auth smtp.Auth
	if o["username"] != "" {
		host := o["addr"]
		if i := strings.LastIndex(host, ":"); i > 0 {
			host = host[:i]
		}
		auth = smtp.PlainAuth("", o["username"], o["password"], host)
	}
	done := make(chan error, 1)
	go func() {
		done <- sendMail(ctx, o["addr"], auth, o["from"], o["to"], []byte(msg), o["allow_private"] == "true")
	}()
	select {
	case err := <-done:
		if err != nil {
			return errors.New("alerts: the mail server did not accept the message")
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(30 * time.Second):
		return errors.New("alerts: the mail server took too long")
	}
}
