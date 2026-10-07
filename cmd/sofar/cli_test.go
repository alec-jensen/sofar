package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestS19_18_CLISendsTheTokenAsABearerAndNeverPrintsIt(t *testing.T) {
	var gotAuth, gotBody, gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotMethod, gotPath = r.Header.Get("Authorization"), r.Method, r.URL.RequestURI()
		b := make([]byte, 100)
		n, _ := r.Body.Read(b)
		gotBody = string(b[:n])
		if r.URL.Path == "/api/v1/nope" {
			w.WriteHeader(403)
		}
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	env := func(k string) string {
		return map[string]string{"SOFAR_TOKEN": "sofar_secret_token", "SOFAR_URL": srv.URL + "/"}[k]
	}
	var out bytes.Buffer
	if err := runAPI([]string{"get", "/api/v1/glance?x=1"}, env, nil, nil, &out, srv.Client()); err != nil || out.String() != `{"ok":true}` {
		t.Fatalf("%v %q", err, out.String())
	}
	if gotAuth != "Bearer sofar_secret_token" || gotMethod != "GET" || gotPath != "/api/v1/glance?x=1" {
		t.Fatalf("%s %s %s", gotAuth, gotMethod, gotPath)
	}
	out.Reset()
	if err := runAPI([]string{"POST", "/api/v1/x", "--data", "-"}, env, nil, strings.NewReader(`{"a":1}`), &out, srv.Client()); err != nil || gotBody != `{"a":1}` {
		t.Fatalf("%v %q", err, gotBody)
	}
	err := runAPI([]string{"GET", "/api/v1/nope"}, env, nil, nil, &out, srv.Client())
	if err == nil || strings.Contains(err.Error(), "sofar_secret_token") {
		t.Fatalf("a refusal is an error that does not carry the token: %v", err)
	}
	// from a file, and refusing to run without one
	file := func(string) ([]byte, error) { return []byte("from-file\n"), nil }
	runAPI([]string{"GET", "/api/v1/glance"}, func(k string) string {
		return map[string]string{"SOFAR_TOKEN_FILE": "/run/secrets/t", "SOFAR_URL": srv.URL}[k]
	}, file, nil, &out, srv.Client())
	if gotAuth != "Bearer from-file" {
		t.Fatal(gotAuth)
	}
	if runAPI([]string{"GET", "/api/v1/glance"}, func(string) string { return "" }, nil, nil, &out, srv.Client()) == nil {
		t.Fatal("no token, no call")
	}
	if runAPI([]string{"GET", "/etc/passwd"}, env, nil, nil, &out, srv.Client()) == nil {
		t.Fatal("api paths only")
	}
}
