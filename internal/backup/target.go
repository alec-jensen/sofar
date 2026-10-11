package backup

import (
	"bytes"
	"context"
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

// Target is where a scheduled backup goes: a folder on this server, or a WebDAV share. Secrets in it are sealed
// before it is stored.
type Target struct {
	Kind         string `json:"kind"` // local | webdav
	Path         string `json:"path,omitempty"`
	URL          string `json:"url,omitempty"` // the webdav collection
	Username     string `json:"username,omitempty"`
	Password     string `json:"password,omitempty"`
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
	default:
		return errors.New("choose a folder or webdav")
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
