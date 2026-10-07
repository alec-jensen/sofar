package alerts

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type hit struct {
	method, path string
	header       http.Header
	body         string
}

func server(t *testing.T, status int) (*httptest.Server, *[]hit) {
	var mu sync.Mutex
	var hits []hit
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		hits = append(hits, hit{r.Method, r.URL.Path, r.Header.Clone(), string(b)})
		mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(s.Close)
	return s, &hits
}

var msg = Message{Title: "overspend", Body: "you are over by $25", Critical: true}

func send(t *testing.T, c Config) error {
	t.Helper()
	ch, err := NewChannel(c)
	if err != nil {
		return err
	}
	return ch.Send(context.Background(), msg)
}

func TestS19_3_Channel_ntfy(t *testing.T) {
	s, hits := server(t, 200)
	if err := send(t, Config{Kind: KindNtfy, Opts: map[string]string{"url": s.URL, "topic": "sofar alerts", "token": "tk", "allow_private": "true"}}); err != nil {
		t.Fatal(err)
	}
	h := (*hits)[0]
	if h.method != "POST" || h.path != "/sofar%20alerts" && h.path != "/sofar alerts" || h.header.Get("Title") != "overspend" || h.header.Get("Priority") != "high" || h.header.Get("Authorization") != "Bearer tk" || h.body != "you are over by $25" {
		t.Fatalf("%+v", h)
	}
}

func TestS19_3_Channel_gotify(t *testing.T) {
	s, hits := server(t, 200)
	if err := send(t, Config{Kind: KindGotify, Opts: map[string]string{"url": s.URL, "token": "gt", "allow_private": "true"}}); err != nil {
		t.Fatal(err)
	}
	h := (*hits)[0]
	var b map[string]any
	json.Unmarshal([]byte(h.body), &b)
	if h.path != "/message" || h.header.Get("X-Gotify-Key") != "gt" || b["title"] != "overspend" || b["priority"] != float64(8) {
		t.Fatalf("%+v", h)
	}
}

func TestS19_3_Channel_pushover(t *testing.T) {
	s, hits := server(t, 200)
	if err := send(t, Config{Kind: KindPushover, Opts: map[string]string{"url": s.URL, "app_token": "a", "user_key": "u", "allow_private": "true"}}); err != nil {
		t.Fatal(err)
	}
	h := (*hits)[0]
	f, _ := url.ParseQuery(h.body)
	if h.path != "/1/messages.json" || f.Get("token") != "a" || f.Get("user") != "u" || f.Get("priority") != "1" || f.Get("message") != "you are over by $25" {
		t.Fatalf("%+v", h)
	}
}

func TestS19_3_Channel_telegram(t *testing.T) {
	s, hits := server(t, 200)
	if err := send(t, Config{Kind: KindTelegram, Opts: map[string]string{"url": s.URL, "token": "123:abc", "chat_id": "42", "allow_private": "true"}}); err != nil {
		t.Fatal(err)
	}
	h := (*hits)[0]
	var b map[string]any
	json.Unmarshal([]byte(h.body), &b)
	if h.path != "/bot123:abc/sendMessage" || b["chat_id"] != "42" || b["text"] != "overspend: you are over by $25" {
		t.Fatalf("%+v", h)
	}
}

func TestS19_3_Channel_matrix(t *testing.T) {
	s, hits := server(t, 200)
	if err := send(t, Config{Kind: KindMatrix, Opts: map[string]string{"url": s.URL, "token": "mt", "room": "!room:example.org", "allow_private": "true"}}); err != nil {
		t.Fatal(err)
	}
	h := (*hits)[0]
	if h.method != "PUT" || !strings.HasPrefix(h.path, "/_matrix/client/v3/rooms/") || !strings.Contains(h.path, "/send/m.room.message/") || h.header.Get("Authorization") != "Bearer mt" {
		t.Fatalf("%+v", h)
	}
}

func TestS19_3_Channel_discord(t *testing.T) {
	s, hits := server(t, 204)
	if err := send(t, Config{Kind: KindDiscord, Opts: map[string]string{"webhook_url": s.URL + "/api/webhooks/1/x", "allow_private": "true"}}); err != nil {
		t.Fatal(err)
	}
	var b map[string]any
	json.Unmarshal([]byte((*hits)[0].body), &b)
	if (*hits)[0].path != "/api/webhooks/1/x" || b["content"] != "overspend: you are over by $25" {
		t.Fatalf("%+v", (*hits)[0])
	}
}

func TestS19_3_Channel_signedWebhook(t *testing.T) {
	s, hits := server(t, 200)
	if err := send(t, Config{Kind: KindWebhook, Opts: map[string]string{"url": s.URL + "/hook", "secret": "shh", "allow_private": "true"}}); err != nil {
		t.Fatal(err)
	}
	h := (*hits)[0]
	ts, sig := h.header.Get("X-Sofar-Timestamp"), h.header.Get("X-Sofar-Signature")
	if !Verify("shh", ts, []byte(h.body), sig) {
		t.Fatalf("the receiver can verify it: %+v", h)
	}
	if Verify("other", ts, []byte(h.body), sig) || Verify("shh", ts, []byte(h.body+" "), sig) {
		t.Fatal("a wrong secret or a changed body fails")
	}
}

func TestS19_3_Channel_email(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		w := func(s string) { c.Write([]byte(s + "\r\n")) }
		w("220 fake")
		var data strings.Builder
		in := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			l := strings.TrimRight(line, "\r\n")
			switch {
			case in && l == ".":
				in = false
				w("250 ok")
				got <- data.String()
			case in:
				data.WriteString(l + "\n")
			case strings.HasPrefix(l, "EHLO"), strings.HasPrefix(l, "HELO"):
				w("250 fake")
			case strings.HasPrefix(l, "DATA"):
				in = true
				w("354 go")
			case strings.HasPrefix(l, "QUIT"):
				w("221 bye")
				return
			default:
				w("250 ok")
			}
		}
	}()
	if err := send(t, Config{Kind: KindEmail, Opts: map[string]string{"addr": ln.Addr().String(), "from": "sofar@example.org", "to": "me@example.org", "allow_private": "true"}}); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-got:
		if !strings.Contains(m, "Subject: overspend") || !strings.Contains(m, "you are over by $25") || !strings.Contains(m, "To: me@example.org") {
			t.Fatalf("%q", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no mail")
	}
	if err := send(t, Config{Kind: KindEmail, Opts: map[string]string{"addr": ln.Addr().String(), "from": "sofar@example.org", "to": "me@example.org"}}); err == nil {
		t.Fatal("a mail server on this machine is refused unless the owner allowed a private address")
	}
	if err := send(t, Config{Kind: KindEmail, Opts: map[string]string{"addr": "x:1", "from": "a@b\r\nBcc: c@d", "to": "me@example.org"}}); !errors.Is(err, ErrConfig) {
		t.Fatalf("a header cannot be injected through a setting: %v", err)
	}
}

func TestS19_3_ChannelErrorsAndMissingConfig(t *testing.T) {
	for _, k := range Kinds {
		if _, err := NewChannel(Config{Kind: k}); !errors.Is(err, ErrConfig) {
			t.Errorf("%s with nothing set must say it is not set up: %v", k, err)
		}
	}
	if _, err := NewChannel(Config{Kind: "carrier-pigeon"}); !errors.Is(err, ErrConfig) {
		t.Fatal("unknown kind")
	}
	s, _ := server(t, 500)
	if err := send(t, Config{Kind: KindNtfy, Opts: map[string]string{"url": s.URL, "topic": "t", "allow_private": "true"}}); err == nil || strings.Contains(err.Error(), s.URL) {
		t.Fatalf("a failing channel reports an error that does not echo the address: %v", err)
	}
	// private addresses are refused unless the owner allowed them for that channel
	s2, _ := server(t, 200)
	if err := send(t, Config{Kind: KindNtfy, Opts: map[string]string{"url": s2.URL, "topic": "t"}}); err == nil {
		t.Fatal("a loopback address is blocked by default")
	}
}
