//go:build integration

package api

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// fakeIdP is a tiny OpenID Connect provider: discovery, keys and a token endpoint.
type fakeIdP struct {
	srv     *httptest.Server
	key     *rsa.PrivateKey
	subject string
	nonce   string
}

func newIdP(t *testing.T) *fakeIdP {
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	p := &fakeIdP{key: k, subject: "owner-1"}
	mux := http.NewServeMux()
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"issuer": p.srv.URL, "authorization_endpoint": p.srv.URL + "/auth", "token_endpoint": p.srv.URL + "/token",
			"jwks_uri": p.srv.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}, "subject_types_supported": []string{"public"}})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &k.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("code_verifier") == "" {
			w.WriteHeader(400)
			return
		}
		signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: k}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k1"))
		tok, _ := jwt.Signed(signer).Claims(map[string]any{"iss": p.srv.URL, "sub": p.subject, "aud": "sofar-client", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": p.nonce, "name": "The Owner"}).Serialize()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": tok})
	})
	return p
}

func nonceAndState(t *testing.T, loc string) (string, string) {
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" || q.Get("state") == "" || q.Get("nonce") == "" {
		t.Fatalf("PKCE, a state and a nonce are all sent: %s", loc)
	}
	return q.Get("state"), q.Get("nonce")
}

func TestS19_19_OIDCLinkThenSignIn(t *testing.T) {
	c := signedIn(t)
	idp := newIdP(t)
	c.must("PUT", "/api/v1/oidc", `{"enabled":true,"allow_private":true,"issuer":"`+idp.srv.URL+`","client_id":"sofar-client","client_secret":"shh"}`, 403)
	c.must("POST", "/api/v1/security/step-up", `{"password":"`+pw+`"}`, 200)
	// a provider on a private address is refused unless the owner allowed it
	c.must("PUT", "/api/v1/oidc", `{"enabled":true,"issuer":"`+idp.srv.URL+`","client_id":"sofar-client","client_secret":"shh"}`, 200)
	if code, _, _ := c.do("GET", "/api/v1/auth/oidc/start", ""); code != 404 {
		t.Fatalf("a loopback provider without allow_private: %d", code)
	}
	c.must("PUT", "/api/v1/oidc", `{"enabled":true,"allow_private":true,"issuer":"http://localhost.evil.test","client_id":"x"}`, 400)
	st := c.must("PUT", "/api/v1/oidc", `{"enabled":true,"allow_private":true,"issuer":"`+idp.srv.URL+`","client_id":"sofar-client","client_secret":"shh"}`, 200)
	if st["linked"] != false || st["client_secret_set"] != true {
		t.Fatalf("%v", st)
	}
	var stored string
	c.srv.DB.QueryRow(`SELECT value::text FROM settings WHERE key='oidc'`).Scan(&stored)
	if contains(stored, "shh") {
		t.Fatal("the client secret is sealed")
	}

	// signing in before anything is linked is refused
	code, _, res := c.do("GET", "/api/v1/auth/oidc/start", "")
	if code != 302 {
		t.Fatalf("start: %d", code)
	}
	state, nonce := nonceAndState(t, res.Header.Get("Location"))
	idp.nonce = nonce
	c.do("POST", "/api/v1/auth/logout", `{}`)
	if code, _, _ = c.do("GET", "/api/v1/auth/oidc/callback?code=abc&state="+state, ""); code != 403 || c.cookie != nil {
		t.Fatalf("an identity that was never linked is not the owner: %d", code)
	}

	// link from a signed-in, freshly confirmed session
	c2 := signedInAgain(t, c)
	c2.must("POST", "/api/v1/oidc/link", `{}`, 403)
	c2.must("POST", "/api/v1/security/step-up", `{"password":"`+pw+`"}`, 200)
	link := c2.must("POST", "/api/v1/oidc/link", `{}`, 200)["url"].(string)
	state, nonce = nonceAndState(t, link)
	idp.nonce = nonce
	// the callback arrives from the provider with no cookies at all
	anon := &client{t: t, h: c.h, srv: c.srv}
	if code, _, _ = anon.do("GET", "/api/v1/auth/oidc/callback?code=abc&state="+state, ""); code != 302 {
		t.Fatalf("link callback: %d", code)
	}
	if code, _, _ = anon.do("GET", "/api/v1/auth/oidc/callback?code=abc&state="+state, ""); code != 400 {
		t.Fatalf("a state answers once: %d", code)
	}
	if got := c2.must("GET", "/api/v1/oidc", "", 200); got["linked"] != true {
		t.Fatalf("%v", got)
	}

	// now the linked identity signs in
	code, _, res = anon.do("GET", "/api/v1/auth/oidc/start", "")
	state, nonce = nonceAndState(t, res.Header.Get("Location"))
	idp.nonce = nonce
	if code, _, _ = anon.do("GET", "/api/v1/auth/oidc/callback?code=abc&state="+state, ""); code != 302 || anon.cookie == nil {
		t.Fatalf("the linked identity signs in: %d", code)
	}
	if code, _, _ = anon.do("GET", "/api/v1/glance", ""); code != 200 {
		t.Fatalf("%d", code)
	}

	// a different person at the same provider is refused, and so is a wrong nonce
	other := &client{t: t, h: c.h, srv: c.srv}
	idp.subject = "someone-else"
	_, _, res = other.do("GET", "/api/v1/auth/oidc/start", "")
	state, nonce = nonceAndState(t, res.Header.Get("Location"))
	idp.nonce = nonce
	if code, _, _ = other.do("GET", "/api/v1/auth/oidc/callback?code=abc&state="+state, ""); code != 403 || other.cookie != nil {
		t.Fatalf("%d", code)
	}
	idp.subject = "owner-1"
	_, _, res = other.do("GET", "/api/v1/auth/oidc/start", "")
	state, _ = nonceAndState(t, res.Header.Get("Location"))
	idp.nonce = "forged"
	if code, _, _ = other.do("GET", "/api/v1/auth/oidc/callback?code=abc&state="+state, ""); code != 400 {
		t.Fatalf("a nonce that does not match: %d", code)
	}
	// unlinking needs the password again
	c2.must("POST", "/api/v1/security/step-up", `{"password":"`+pw+`"}`, 200)
	if got := c2.must("DELETE", "/api/v1/oidc/link", "", 200); got["linked"] != false {
		t.Fatal(got)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// signedInAgain signs in with the password on a fresh client (the first one signed out above).
func signedInAgain(t *testing.T, like *client) *client {
	t.Helper()
	c := &client{t: t, h: like.h, srv: like.srv}
	if code, _, _ := c.do("POST", "/api/v1/auth/login", `{"username":"alec","password":"`+pw+`"}`); code != 200 {
		t.Fatalf("login: %d", code)
	}
	return c
}
