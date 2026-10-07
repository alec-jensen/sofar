//go:build integration

package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math/big"
	"testing"

	"github.com/fxamacker/cbor/v2"
)

// softKey is a software authenticator: it makes real attestations and assertions the way a device would.
type softKey struct {
	priv   *ecdsa.PrivateKey
	credID []byte
	count  uint32
	rpID   string
}

func newSoftKey(rpID string) *softKey {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	id := make([]byte, 32)
	rand.Read(id)
	return &softKey{priv: k, credID: id, rpID: rpID}
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (k *softKey) clientData(typ, challenge, origin string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin, "crossOrigin": false})
	return b
}

func (k *softKey) register(challenge, origin string) []byte {
	rp := sha256.Sum256([]byte(k.rpID))
	x, y := k.priv.PublicKey.X.FillBytes(make([]byte, 32)), k.priv.PublicKey.Y.FillBytes(make([]byte, 32))
	cose, _ := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: x, -3: y})
	auth := append([]byte{}, rp[:]...)
	auth = append(auth, 0x45)
	auth = binary.BigEndian.AppendUint32(auth, k.count)
	auth = append(auth, make([]byte, 16)...)
	auth = binary.BigEndian.AppendUint16(auth, uint16(len(k.credID)))
	auth = append(auth, k.credID...)
	auth = append(auth, cose...)
	att, _ := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": auth})
	out, _ := json.Marshal(map[string]any{"id": b64(k.credID), "rawId": b64(k.credID), "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64(k.clientData("webauthn.create", challenge, origin)), "attestationObject": b64(att)}, "clientExtensionResults": map[string]any{}})
	return out
}

func (k *softKey) assert(challenge, origin string) []byte {
	k.count++
	rp := sha256.Sum256([]byte(k.rpID))
	auth := append([]byte{}, rp[:]...)
	auth = append(auth, 0x05)
	auth = binary.BigEndian.AppendUint32(auth, k.count)
	cd := k.clientData("webauthn.get", challenge, origin)
	h := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, auth...), h[:]...))
	r, s, _ := ecdsa.Sign(rand.Reader, k.priv, digest[:])
	sig, _ := asn1.Marshal(struct{ R, S *big.Int }{r, s})
	out, _ := json.Marshal(map[string]any{"id": b64(k.credID), "rawId": b64(k.credID), "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64(cd), "authenticatorData": b64(auth), "signature": b64(sig), "userHandle": b64([]byte("sofar-owner"))}, "clientExtensionResults": map[string]any{}})
	return out
}

func challengeOf(t *testing.T, out map[string]any) string {
	t.Helper()
	opts := out["options"].(map[string]any)["publicKey"].(map[string]any)
	return opts["challenge"].(string)
}

func TestS19_19_PasskeyRegisterAndLogin(t *testing.T) {
	c := signedIn(t)
	key := newSoftKey("sofar.test")

	// registering needs a fresh step-up
	c.must("POST", "/api/v1/passkeys/register/begin", `{}`, 403)
	c.must("POST", "/api/v1/security/step-up", `{"password":"`+pw+`"}`, 200)
	begin := c.must("POST", "/api/v1/passkeys/register/begin", `{}`, 200)
	reg := key.register(challengeOf(t, begin), origin)
	code, _, _ := c.do("POST", "/api/v1/passkeys/register/finish?label=laptop&key="+begin["key"].(string), string(reg))
	if code != 200 {
		t.Fatalf("register: %d", code)
	}
	if l := c.must("GET", "/api/v1/passkeys", "", 200)["items"].([]any); len(l) != 1 || l[0].(map[string]any)["label"] != "laptop" {
		t.Fatalf("%v", l)
	}
	// a wrong origin or a replayed challenge is refused
	b2 := c.must("POST", "/api/v1/passkeys/register/begin", `{}`, 200)
	bad := newSoftKey("sofar.test").register(challengeOf(t, b2), "http://evil.test")
	if code, _, _ := c.do("POST", "/api/v1/passkeys/register/finish?key="+b2["key"].(string), string(bad)); code != 400 {
		t.Fatalf("a registration from another origin: %d", code)
	}

	// signed out, the passkey signs in
	c.do("POST", "/api/v1/auth/logout", `{}`)
	if code, _, _ := c.do("GET", "/api/v1/glance", ""); code != 401 {
		t.Fatalf("%d", code)
	}
	lb := c.must("POST", "/api/v1/auth/passkey/begin", `{}`, 200)
	assertion := key.assert(challengeOf(t, lb), origin)
	if code, _, _ := c.do("POST", "/api/v1/auth/passkey/finish?key="+lb["key"].(string), string(assertion)); code != 200 || c.cookie == nil {
		t.Fatalf("passkey login: %d", code)
	}
	if code, _, _ := c.do("GET", "/api/v1/security/login-history", ""); code != 200 {
		t.Fatal(code)
	}
	var kind string
	c.srv.DB.QueryRow(`SELECT kind FROM login_history ORDER BY id DESC LIMIT 1`).Scan(&kind)
	if kind != "passkey" {
		t.Fatalf("recorded as a passkey sign-in: %s", kind)
	}

	// the same assertion cannot be replayed, and a different key is refused
	c.do("POST", "/api/v1/auth/logout", `{}`)
	if code, _, _ := c.do("POST", "/api/v1/auth/passkey/finish?key="+lb["key"].(string), string(assertion)); code != 401 {
		t.Fatalf("a challenge answers once: %d", code)
	}
	lb2 := c.must("POST", "/api/v1/auth/passkey/begin", `{}`, 200)
	stranger := newSoftKey("sofar.test")
	if code, _, _ := c.do("POST", "/api/v1/auth/passkey/finish?key="+lb2["key"].(string), string(stranger.assert(challengeOf(t, lb2), origin))); code != 401 {
		t.Fatalf("a key that was never registered: %d", code)
	}
	if c.cookie != nil {
		t.Fatal("no session for a failed passkey")
	}
}

func TestS19_19_NoPasskeysMeansNoBeginAndRemovalNeedsStepUp(t *testing.T) {
	c := signedIn(t)
	c.must("POST", "/api/v1/auth/passkey/begin", `{}`, 404)
	c.must("DELETE", "/api/v1/passkeys/abc", "", 403)
	c.must("POST", "/api/v1/security/step-up", `{"password":"`+pw+`"}`, 200)
	c.must("DELETE", "/api/v1/passkeys/abc", "", 404)
}
