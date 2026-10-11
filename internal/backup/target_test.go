package backup

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func plain(bool) *http.Client { return http.DefaultClient }

func TestS17_TargetsSaveWebDAVAndFolders(t *testing.T) {
	ctx := context.Background()
	data := []byte("sealed bytes")
	var gotPath, gotAuth string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		gotBody = make([]byte, r.ContentLength)
		r.Body.Read(gotBody)
		if r.Method != "PUT" {
			w.WriteHeader(405)
		}
	}))
	defer srv.Close()
	now := time.Date(2026, 10, 7, 3, 30, 0, 0, time.UTC)

	if err := Put(ctx, plain, Target{Kind: "webdav", URL: srv.URL + "/dav/", Username: "me", Password: "pw"}, "a.sofarbak", data, 0, now); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/dav/a.sofarbak" || !strings.HasPrefix(gotAuth, "Basic ") || !bytes.Equal(gotBody, data) {
		t.Fatalf("%s %s", gotPath, gotAuth)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }))
	defer bad.Close()
	err := Put(ctx, plain, Target{Kind: "webdav", URL: bad.URL, Username: "me", Password: "hunter2"}, "a", data, 0, now)
	if err == nil || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), bad.URL) {
		t.Fatalf("a failure says what happened and nothing secret: %v", err)
	}

	dir := t.TempDir()
	for i := 0; i < 5; i++ {
		if err := Put(ctx, plain, Target{Kind: "local", Path: dir}, FileName(now.Add(time.Duration(i)*time.Hour)), data, 3, now); err != nil {
			t.Fatal(err)
		}
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.sofarbak"))
	if len(files) != 3 || !strings.HasSuffix(files[0], "20261007-053000.sofarbak") {
		t.Fatalf("the newest three are kept: %v", files)
	}
	if st, _ := os.Stat(files[0]); st.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatal("a backup is readable only by its owner")
	}
	if (Target{Kind: "local", Path: "relative"}).Validate() == nil || (Target{Kind: "s3", URL: "https://x"}).Validate() == nil || (Target{Kind: "ftp"}).Validate() == nil {
		t.Fatal("validation: a relative folder, a kind that does not exist (s3 is not offered) and ftp are all refused")
	}
}
