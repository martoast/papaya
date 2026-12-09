// Package webpush sends Web Push notifications to browsers: the VAPID key
// pair of the hub (RFC 8292), the message encryption a push service passes
// on unread (RFC 8291, aes128gcm content coding of RFC 8188), and the one
// request a push service takes (RFC 8030).
//
// A browser that subscribes hands the page an endpoint on its vendor's push
// service and two keys; the hub keeps them and posts encrypted messages to
// the endpoint. The push service learns who sent it (the VAPID key) and when,
// never what.
package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/hkdf"
)

// Subscription is what a browser's PushManager.subscribe answers: the
// endpoint to post to and the receiver's keys, as base64url (padded or not).
type Subscription struct {
	Endpoint string
	// P256dh is the receiver's ECDH public key, an uncompressed P-256 point.
	P256dh string
	// Auth is the 16-byte authentication secret.
	Auth string
}

// ErrGone: the push service no longer knows the subscription (404 or 410).
// The browser unsubscribed, or the person took the permission away; the
// caller deletes it.
var ErrGone = errors.New("webpush: subscription gone")

// Subject is the contact the VAPID token names (RFC 8292 sub). It is a
// placeholder on purpose: no real address leaves the hub. Some push
// services reject a subject that is not a well-formed mailto: or https: URL,
// so it has a dotted domain; example.com is reserved and reaches nobody.
const Subject = "mailto:papaya@example.com"

const (
	// recordSize is the RFC 8188 record size. One record carries the whole
	// message; push services accept a body of at most 4096 bytes.
	recordSize = 4096
	// headerLen is salt (16) + rs (4) + idlen (1) + keyid (65).
	headerLen = 16 + 4 + 1 + 65
	// MaxPayload is the longest plaintext one message carries: the body
	// limit less the header, the padding delimiter and the AEAD tag.
	MaxPayload = recordSize - headerLen - 1 - 16
	// tokenLife is how long a VAPID token is valid. RFC 8292 allows up to
	// 24 hours; Apple refuses more than one hour ahead of its clock less
	// than 24, and twelve leaves room for a skewed clock either way.
	tokenLife = 12 * time.Hour
	// defaultTTL is how long a push service keeps a message for a device
	// that is offline. A notification about an agent waiting is stale by
	// the next day.
	defaultTTL = 24 * time.Hour
)

// Pusher sends messages with one VAPID key pair.
type Pusher struct {
	key *ecdsa.PrivateKey
	pub []byte // uncompressed point, 65 bytes
	// Client posts to the push services. Nil uses a client with a 30 s
	// timeout.
	Client *http.Client
	// Now is the clock for the VAPID token; nil uses the system clock.
	Now func() time.Time
	// TTL is how long a push service holds a message; zero is 24 hours.
	TTL time.Duration
}

// Open loads the VAPID key pair kept at path, or makes one and writes it
// there (0600) when there is none. The key must outlive restarts: every
// subscription is bound to the public key it was made with, and a new key
// would leave all of them unusable.
func Open(path string) (*Pusher, error) {
	key, err := loadKey(path)
	if errors.Is(err, os.ErrNotExist) {
		key, err = createKey(path)
	}
	if err != nil {
		return nil, err
	}
	return newPusher(key)
}

// New returns a Pusher over key, which must be on P-256. For tests and for
// callers that keep the key themselves.
func New(key *ecdsa.PrivateKey) (*Pusher, error) { return newPusher(key) }

func newPusher(key *ecdsa.PrivateKey) (*Pusher, error) {
	if key == nil || key.Curve != elliptic.P256() {
		return nil, errors.New("webpush: the VAPID key must be on P-256")
	}
	ek, err := key.ECDH()
	if err != nil {
		return nil, fmt.Errorf("webpush: VAPID key: %w", err)
	}
	return &Pusher{key: key, pub: ek.PublicKey().Bytes()}, nil
}

func loadKey(path string) (*ecdsa.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(raw)
	if blk == nil || blk.Type != "EC PRIVATE KEY" {
		return nil, fmt.Errorf("webpush: %s holds no EC private key", path)
	}
	key, err := x509.ParseECPrivateKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("webpush: %s: %w", path, err)
	}
	return key, nil
}

// createKey makes a key and writes it beside path first, then renames it
// into place, so a crash never leaves half a key. It reads the file back, so
// of two processes racing the one renamed last decides for both.
func createKey(path string) (*ecdsa.PrivateKey, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("webpush: %w", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("webpush: generate VAPID key: %w", err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("webpush: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".vapid-*")
	if err != nil {
		return nil, fmt.Errorf("webpush: %w", err)
	}
	defer os.Remove(tmp.Name())
	err = tmp.Chmod(0o600)
	if err == nil {
		err = pem.Encode(tmp, &pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return nil, fmt.Errorf("webpush: write VAPID key: %w", err)
	}
	return loadKey(path)
}

// PublicKey is the VAPID public key as the browser's applicationServerKey
// wants it: the uncompressed point, base64url without padding.
func (p *Pusher) PublicKey() string { return b64.EncodeToString(p.pub) }

var b64 = base64.RawURLEncoding

// decodeKey reads a browser's base64url key, padded or not; some browsers
// and libraries hand out standard base64.
func decodeKey(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	s = strings.NewReplacer("+", "-", "/", "_").Replace(s)
	return b64.DecodeString(s)
}

// Send encrypts payload for sub and posts it to sub's push service. A 404
// or 410 answer is ErrGone. The error never carries the endpoint's path or
// the keys.
func (p *Pusher) Send(ctx context.Context, sub Subscription, payload []byte) error {
	u, err := url.Parse(sub.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("webpush: the endpoint is not an https URL")
	}
	uaPub, err := decodeKey(sub.P256dh)
	if err != nil {
		return errors.New("webpush: the p256dh key is not base64url")
	}
	auth, err := decodeKey(sub.Auth)
	if err != nil || len(auth) != 16 {
		return errors.New("webpush: the auth secret is not 16 bytes of base64url")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	eph, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	body, err := encrypt(payload, uaPub, auth, salt, eph)
	if err != nil {
		return err
	}
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	jwt, err := p.token(u.Scheme+"://"+u.Host, now())
	if err != nil {
		return err
	}
	ttl := p.TTL
	if ttl <= 0 {
		ttl = defaultTTL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("webpush: bad endpoint")
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", strconv.Itoa(int(ttl/time.Second)))
	req.Header.Set("Urgency", "high")
	req.Header.Set("Authorization", "vapid t="+jwt+", k="+p.PublicKey())
	client := p.Client
	if client == nil {
		client = defaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		// The transport's error names the whole URL; keep only the host.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("webpush: post to %s: %w", u.Host, err)
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return ErrGone
	default:
		return fmt.Errorf("webpush: %s answered %d: %s", u.Host, resp.StatusCode, oneLine(msg))
	}
}

var defaultClient = &http.Client{Timeout: 30 * time.Second}

func oneLine(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// token is the VAPID JWT (RFC 8292 section 2): ES256 over aud (the push
// service's origin), exp and sub.
func (p *Pusher) token(aud string, now time.Time) (string, error) {
	hdr := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, err := json.Marshal(struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}{aud, now.Add(tokenLife).Unix(), Subject})
	if err != nil {
		return "", err
	}
	signing := hdr + "." + b64.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, p.key, sum[:])
	if err != nil {
		return "", fmt.Errorf("webpush: sign VAPID token: %w", err)
	}
	// JWS wants r and s as two fixed 32-byte halves, not DER.
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + b64.EncodeToString(sig), nil
}

// encrypt is RFC 8291 section 3 with the salt and the sender's ephemeral
// key given, so the RFC's example can be reproduced in a test.
func encrypt(plaintext, uaPub, auth, salt []byte, eph *ecdh.PrivateKey) ([]byte, error) {
	if len(plaintext) > MaxPayload {
		return nil, fmt.Errorf("webpush: payload of %d bytes is over %d", len(plaintext), MaxPayload)
	}
	ua, err := ecdh.P256().NewPublicKey(uaPub)
	if err != nil {
		return nil, errors.New("webpush: the p256dh key is not a P-256 point")
	}
	secret, err := eph.ECDH(ua)
	if err != nil {
		return nil, fmt.Errorf("webpush: %w", err)
	}
	asPub := eph.PublicKey().Bytes()
	cek, nonce, err := deriveKeys(secret, auth, salt, uaPub, asPub)
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(cek)
	if err != nil {
		return nil, err
	}
	// One record, the last: the content, then the delimiter 0x02 (no
	// padding beyond it).
	rec := make([]byte, 0, len(plaintext)+1)
	rec = append(rec, plaintext...)
	rec = append(rec, 0x02)

	out := make([]byte, 0, headerLen+len(rec)+gcm.Overhead())
	out = append(out, salt...)
	out = binary.BigEndian.AppendUint32(out, recordSize)
	out = append(out, byte(len(asPub)))
	out = append(out, asPub...)
	return gcm.Seal(out, nonce, rec, nil), nil
}

// deriveKeys is the key schedule shared by both ends: the input keying
// material from the ECDH secret and the auth secret (RFC 8291 3.3, 3.4),
// then the content key and nonce from it and the salt (RFC 8188 2.2, 2.3).
func deriveKeys(secret, auth, salt, uaPub, asPub []byte) (cek, nonce []byte, err error) {
	info := append(append([]byte("WebPush: info\x00"), uaPub...), asPub...)
	ikm := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, secret, auth, info), ikm); err != nil {
		return nil, nil, err
	}
	prk := hkdf.Extract(sha256.New, ikm, salt)
	cek = make([]byte, 16)
	if _, err := io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: aes128gcm\x00")), cek); err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, 12)
	if _, err := io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: nonce\x00")), nonce); err != nil {
		return nil, nil, err
	}
	return cek, nonce, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

// pushHosts are the push services of the browsers people use: Chrome, Edge
// and Android (FCM), Firefox (Mozilla autopush), Safari on Apple devices
// (APNs web push) and Windows (WNS). An endpoint is posted to by the hub, so
// one anywhere else would let a caller make the hub send requests into the
// tailnet or the hub's own network.
var pushHosts = []string{
	"fcm.googleapis.com",
	"android.googleapis.com",
	"push.services.mozilla.com",
	"push.apple.com",
	"notify.windows.com",
}

// ValidEndpoint reports whether endpoint is an https URL on a known push
// service, so that it may be stored.
func ValidEndpoint(endpoint string) error {
	if len(endpoint) > 2048 {
		return errors.New("the endpoint is too long")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return errors.New("the endpoint is not an https URL")
	}
	host := strings.ToLower(u.Hostname())
	if net.ParseIP(host) != nil || (u.Port() != "" && u.Port() != "443") {
		return errors.New("the endpoint is not on a push service")
	}
	for _, h := range pushHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return nil
		}
	}
	return errors.New("the endpoint is not on a known push service")
}

// ValidKeys reports whether p256dh and auth are a receiver's keys as a
// browser gives them.
func ValidKeys(p256dh, auth string) error {
	pub, err := decodeKey(p256dh)
	if err != nil {
		return errors.New("the p256dh key is not base64url")
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil {
		return errors.New("the p256dh key is not a P-256 point")
	}
	a, err := decodeKey(auth)
	if err != nil || len(a) != 16 {
		return errors.New("the auth secret is not 16 bytes")
	}
	return nil
}
