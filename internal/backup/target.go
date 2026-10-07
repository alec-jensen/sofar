package backup

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Target is where a scheduled backup goes. Secrets in it are sealed before it is stored.
type Target struct {
	Kind         string `json:"kind"` // local | webdav | s3
	Path         string `json:"path,omitempty"`
	URL          string `json:"url,omitempty"` // webdav collection, or an s3 endpoint
	Username     string `json:"username,omitempty"`
	Password     string `json:"password,omitempty"`
	Bucket       string `json:"bucket,omitempty"`
	Region       string `json:"region,omitempty"`
	AccessKey    string `json:"access_key,omitempty"`
	SecretKey    string `json:"secret_key,omitempty"`
	Prefix       string `json:"prefix,omitempty"`
	AllowPrivate bool   `json:"allow_private,omitempty"`
}

// Validate checks a target before it is saved.
func (t Target) Validate() error {
	switch t.Kind {
	case "local":
		if !filepath.IsAbs(t.Path) {
			return errors.New("give the folder as a full path")
		}
	case "webdav":
		u, err := url.Parse(t.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return errors.New("give the webdav address as a full web address")
		}
	case "s3":
		u, err := url.Parse(t.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return errors.New("give the storage endpoint as a full web address")
		}
		if t.Bucket == "" || t.AccessKey == "" || t.SecretKey == "" {
			return errors.New("a bucket, an access key and a secret key are needed")
		}
	default:
		return errors.New("choose a folder, webdav or s3-compatible storage")
	}
	return nil
}

// Client builds the http client for a target: public addresses only, unless the owner allowed a private one.
type Client func(allowPrivate bool) *http.Client

// FileName is the name a backup is saved under.
func FileName(at time.Time) string {
	return "sofar-backup-" + at.UTC().Format("20060102-150405") + ".sofarbak"
}

// Put saves data under name and, for a folder, keeps only the newest keep files.
func Put(ctx context.Context, cl Client, t Target, name string, data []byte, keep int, now time.Time) error {
	switch t.Kind {
	case "local":
		return putLocal(t, name, data, keep)
	case "webdav":
		u := strings.TrimRight(t.URL, "/") + "/" + url.PathEscape(name)
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(data))
		if err != nil {
			return err
		}
		if t.Username != "" {
			req.SetBasicAuth(t.Username, t.Password)
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		return do(cl(t.AllowPrivate), req, "webdav")
	case "s3":
		key := strings.Trim(t.Prefix, "/")
		if key != "" {
			key += "/"
		}
		key += name
		u, err := url.Parse(strings.TrimRight(t.URL, "/") + "/" + t.Bucket + "/" + key)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), bytes.NewReader(data))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		sum := sha256.Sum256(data)
		req.Header.Set("x-amz-content-sha256", hex.EncodeToString(sum[:]))
		region := t.Region
		if region == "" {
			region = "us-east-1"
		}
		SignV4(req, t.AccessKey, t.SecretKey, region, "s3", hex.EncodeToString(sum[:]), now)
		return do(cl(t.AllowPrivate), req, "s3")
	}
	return errors.New("unknown target")
}

func do(c *http.Client, req *http.Request, what string) error {
	res, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("%s: could not connect", what)
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("%s: the server answered %d", what, res.StatusCode)
	}
	return nil
}

func putLocal(t Target, name string, data []byte, keep int) error {
	if err := os.MkdirAll(t.Path, 0o700); err != nil {
		return errors.New("local: the folder could not be created")
	}
	final := filepath.Join(t.Path, filepath.Base(name))
	tmp := final + ".part"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return errors.New("local: the file could not be written")
	}
	if err := os.Rename(tmp, final); err != nil {
		os.Remove(tmp)
		return errors.New("local: the file could not be saved")
	}
	if keep > 0 {
		old, _ := filepath.Glob(filepath.Join(t.Path, "sofar-backup-*.sofarbak"))
		sort.Strings(old) // the name carries the time, so the oldest sort first
		for len(old) > keep {
			os.Remove(old[0])
			old = old[1:]
		}
	}
	return nil
}

func hmacSHA(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return m.Sum(nil)
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = strings.ReplaceAll(url.PathEscape(s), "+", "%2B")
	}
	return strings.Join(parts, "/")
}

// SignV4 signs req with AWS Signature Version 4, over the host, every x-amz-* header and the content type that are set.
// payloadHash is the hex sha256 of the body.
func SignV4(req *http.Request, accessKey, secretKey, region, service, payloadHash string, now time.Time) {
	now = now.UTC()
	amz := now.Format("20060102T150405Z")
	day := now.Format("20060102")
	req.Header.Set("x-amz-date", amz)
	host := req.URL.Host
	signed := map[string]string{"host": host}
	for k, v := range req.Header {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-amz-") || lk == "content-type" || lk == "range" {
			signed[lk] = strings.TrimSpace(v[0])
		}
	}
	var names []string
	for k := range signed {
		names = append(names, k)
	}
	sort.Strings(names)
	var canonHeaders strings.Builder
	for _, k := range names {
		canonHeaders.WriteString(k + ":" + signed[k] + "\n")
	}
	path := escapePath(req.URL.Path)
	if req.URL.Path == "" {
		path = "/"
	}
	canon := strings.Join([]string{req.Method, path, req.URL.RawQuery, canonHeaders.String(), strings.Join(names, ";"), payloadHash}, "\n")
	scope := day + "/" + region + "/" + service + "/aws4_request"
	ch := sha256.Sum256([]byte(canon))
	toSign := "AWS4-HMAC-SHA256\n" + amz + "\n" + scope + "\n" + hex.EncodeToString(ch[:])
	k := hmacSHA([]byte("AWS4"+secretKey), day)
	k = hmacSHA(k, region)
	k = hmacSHA(k, service)
	k = hmacSHA(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA(k, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+accessKey+"/"+scope+", SignedHeaders="+strings.Join(names, ";")+", Signature="+sig)
}
