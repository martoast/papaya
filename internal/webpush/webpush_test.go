package webpush

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// decrypt is the receiver's side of RFC 8291, as a browser does it: read the
// RFC 8188 header, derive the same keys with the receiver's private key and
// open the one record.
func decrypt(t *testing.T, body []byte, ua *ecdh.PrivateKey, auth []byte) []byte {
	t.Helper()
	if len(body) < headerLen {
		t.Fatalf("body of %d bytes is shorter than the header", len(body))
	}
	salt := body[:16]
	rs := binary.BigEndian.Uint32(body[16:20])
	idlen := int(body[20])
	if idlen != 65 {
		t.Fatalf("idlen = %d, want 65", idlen)
	}
	asPub := body[21 : 21+idlen]
	ct := body[21+idlen:]
	if uint32(len(ct)) > rs {
		t.Fatalf("record of %d bytes over rs %d", len(ct), rs)
	}
	as, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := ua.ECDH(as)
	if err != nil {
		t.Fatal(err)
	}
	cek, nonce, err := deriveKeys(secret, auth, salt, ua.PublicKey().Bytes(), asPub)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := newGCM(cek)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	// Strip the padding: zeros back to the delimiter, which must be 0x02
	// (the last record).
	i := len(rec) - 1
	for i >= 0 && rec[i] == 0 {
		i--
	}
	if i < 0 || rec[i] != 0x02 {
		t.Fatalf("no last-record delimiter")
	}
	return rec[:i]
}

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := decodeKey(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The example of RFC 8291 Appendix A, byte for byte.
func TestRFC8291Example(t *testing.T) {
	plaintext := []byte("When I grow up, I want to be a watermelon")
	asPriv, err := ecdh.P256().NewPrivateKey(mustB64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	if got := b64.EncodeToString(asPriv.PublicKey().Bytes()); got != "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8" {
		t.Fatalf("as_public = %s", got)
	}
	uaPriv, err := ecdh.P256().NewPrivateKey(mustB64(t, "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"))
	if err != nil {
		t.Fatal(err)
	}
	uaPub := mustB64(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4")
	if !bytes.Equal(uaPriv.PublicKey().Bytes(), uaPub) {
		t.Fatal("ua_public does not match ua_private")
	}
	salt := mustB64(t, "DGv6ra1nlYgDCS1FRnbzlw")
	auth := mustB64(t, "BTBZMqHH6r4Tts7J_aSIgg")

	body, err := encrypt(plaintext, uaPub, auth, salt, asPriv)
	if err != nil {
		t.Fatal(err)
	}
	const want = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if got := b64.EncodeToString(body); got != want {
		t.Fatalf("body =\n%s\nwant\n%s", got, want)
	}
	if got := decrypt(t, body, uaPriv, auth); !bytes.Equal(got, plaintext) {
		t.Fatalf("decrypted %q", got)
	}
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	ua, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	rand.Read(auth)
	for _, n := range []int{0, 1, 300, MaxPayload} {
		msg := bytes.Repeat([]byte{'x'}, n)
		eph, _ := ecdh.P256().GenerateKey(rand.Reader)
		salt := make([]byte, 16)
		rand.Read(salt)
		body, err := encrypt(msg, ua.PublicKey().Bytes(), auth, salt, eph)
		if err != nil {
			t.Fatalf("%d bytes: %v", n, err)
		}
		if len(body) > recordSize {
			t.Fatalf("%d bytes: body of %d is over %d", n, len(body), recordSize)
		}
		if got := decrypt(t, body, ua, auth); !bytes.Equal(got, msg) {
			t.Fatalf("%d bytes: round trip differs", n)
		}
	}
	eph, _ := ecdh.P256().GenerateKey(rand.Reader)
	if _, err := encrypt(make([]byte, MaxPayload+1), ua.PublicKey().Bytes(), auth, make([]byte, 16), eph); err == nil {
		t.Fatal("a payload over the limit was encrypted")
	}
}

func verify(token string, pub *ecdsa.PublicKey) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	return ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
}

func TestTokenVerifies(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	tok, err := p.token("https://web.push.apple.com", now)
	if err != nil {
		t.Fatal(err)
	}
	if !verify(tok, &key.PublicKey) {
		t.Fatal("the token's signature does not verify")
	}
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if verify(tok, &other.PublicKey) {
		t.Fatal("the token verifies with another key")
	}
	parts := strings.Split(tok, ".")
	var hdr struct{ Typ, Alg string }
	var claims struct {
		Aud string
		Exp int64
		Sub string
	}
	json.Unmarshal(mustB64(t, parts[0]), &hdr)
	json.Unmarshal(mustB64(t, parts[1]), &claims)
	if hdr.Alg != "ES256" || hdr.Typ != "JWT" {
		t.Fatalf("header %+v", hdr)
	}
	if claims.Aud != "https://web.push.apple.com" || claims.Sub != Subject {
		t.Fatalf("claims %+v", claims)
	}
	if d := time.Unix(claims.Exp, 0).Sub(now); d <= 0 || d > 12*time.Hour {
		t.Fatalf("exp %v from now", d)
	}
}

func TestOpenKeepsTheKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat", "vapid.pem")
	a, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	b, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if a.PublicKey() != b.PublicKey() {
		t.Fatal("a second open made a new key")
	}
	if pub := mustB64(t, a.PublicKey()); len(pub) != 65 || pub[0] != 4 {
		t.Fatalf("public key is not an uncompressed point (%d bytes)", len(pub))
	}
	os.WriteFile(path, []byte("junk"), 0o600)
	if _, err := Open(path); err == nil {
		t.Fatal("a broken key file was replaced silently")
	}
}

func TestSend(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p, _ := New(key)

	var got *http.Request
	var body []byte
	status := http.StatusCreated
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
	}))
	defer srv.Close()
	p.Client = srv.Client()
	sub := Subscription{Endpoint: srv.URL + "/push/abc", P256dh: b64.EncodeToString(ua.PublicKey().Bytes()), Auth: b64.EncodeToString(auth)}

	if err := p.Send(context.Background(), sub, []byte(`{"title":"hi"}`)); err != nil {
		t.Fatal(err)
	}
	if got.Header.Get("Content-Encoding") != "aes128gcm" || got.Header.Get("Urgency") != "high" || got.Header.Get("TTL") != "86400" {
		t.Fatalf("headers %v", got.Header)
	}
	authz := got.Header.Get("Authorization")
	if !strings.HasPrefix(authz, "vapid t=") || !strings.HasSuffix(authz, ", k="+p.PublicKey()) {
		t.Fatalf("authorization %q", authz)
	}
	tok := strings.TrimSuffix(strings.TrimPrefix(authz, "vapid t="), ", k="+p.PublicKey())
	if !verify(tok, &key.PublicKey) {
		t.Fatal("the token does not verify")
	}
	var claims struct{ Aud string }
	json.Unmarshal(mustB64(t, strings.Split(tok, ".")[1]), &claims)
	if claims.Aud != srv.URL {
		t.Fatalf("aud %q, want the endpoint's origin %q", claims.Aud, srv.URL)
	}
	if string(decrypt(t, body, ua, auth)) != `{"title":"hi"}` {
		t.Fatal("the push service got something else")
	}

	for _, code := range []int{http.StatusNotFound, http.StatusGone} {
		status = code
		if err := p.Send(context.Background(), sub, []byte("x")); !errors.Is(err, ErrGone) {
			t.Fatalf("%d: %v, want ErrGone", code, err)
		}
	}
	status = http.StatusTooManyRequests
	err := p.Send(context.Background(), sub, []byte("x"))
	if err == nil || errors.Is(err, ErrGone) || strings.Contains(err.Error(), "/push/abc") {
		t.Fatalf("429: %v", err)
	}
}

func TestValidEndpoint(t *testing.T) {
	for _, ok := range []string{
		"https://fcm.googleapis.com/fcm/send/abc",
		"https://updates.push.services.mozilla.com/wpush/v2/abc",
		"https://web.push.apple.com/QK1abc",
		"https://wns2-par02p.notify.windows.com/w/?token=abc",
	} {
		if err := ValidEndpoint(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"http://fcm.googleapis.com/x",
		"https://evil.example/x",
		"https://push.apple.com.evil.example/x",
		"https://127.0.0.1/x",
		"https://web.push.apple.com:8443/x",
		"https://user@web.push.apple.com/x",
		"not a url",
	} {
		if err := ValidEndpoint(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestValidKeys(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	pub := b64.EncodeToString(ua.PublicKey().Bytes())
	auth := b64.EncodeToString(make([]byte, 16))
	if err := ValidKeys(pub, auth); err != nil {
		t.Fatal(err)
	}
	if err := ValidKeys(pub+"==", auth+"=="); err != nil {
		t.Fatalf("padded keys: %v", err)
	}
	if ValidKeys("AAAA", auth) == nil || ValidKeys(pub, "AAAA") == nil {
		t.Fatal("bad keys accepted")
	}
}
