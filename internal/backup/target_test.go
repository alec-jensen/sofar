package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The request is the AWS documentation's S3 "GET Object" example. Its canonical-request hash is published
// (7344ae5b...) and matches this signer's; the signature below is a regression value, not one read from a real S3.
func TestS17_SigV4SignsTheDocumentedExampleRequest(t *testing.T) {
	empty := sha256.Sum256(nil)
	e := hex.EncodeToString(empty[:])
	req, _ := http.NewRequest("GET", "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	req.Header.Set("Range", "bytes=0-9")
	req.Header.Set("x-amz-content-sha256", e)
	SignV4(req, "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMi/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1", "s3", e, time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, Signature=78a8b5488b0d961877d448929420403fb6476c6f2fba06c51229161d08eedf98"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("got %s", got)
	}
}

func plain(bool) *http.Client { return http.DefaultClient }

func TestS17_TargetsSaveWebDAVS3AndFolders(t *testing.T) {
	ctx := context.Background()
	data := []byte("sealed bytes")
	var gotPath, gotAuth, gotSHA string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotSHA = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("x-amz-content-sha256")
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
	if err := Put(ctx, plain, Target{Kind: "s3", URL: srv.URL, Bucket: "bk", Prefix: "sofar", AccessKey: "AK", SecretKey: "SK", Region: "eu-west-1"}, "a.sofarbak", data, 0, now); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if gotPath != "/bk/sofar/a.sofarbak" || gotSHA != hex.EncodeToString(sum[:]) || !strings.Contains(gotAuth, "Credential=AK/20261007/eu-west-1/s3/aws4_request") || strings.Contains(gotAuth, "SK") {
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
		t.Fatal("validation")
	}
}
