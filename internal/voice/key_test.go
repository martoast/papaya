package voice

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A synthetic secret, never a real key.
const fakeKey = "sk-synthetic-0123456789abcdefSECRET"

func writeKey(t *testing.T, mode os.FileMode, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

// The key file must be a private regular file holding one key; anything
// else fails closed, and the refusal never quotes the file.
func TestKeyFileMustBePrivateAndRegular(t *testing.T) {
	ok := writeKey(t, 0o600, fakeKey+"\n")
	if k, err := readKeyFile(ok); err != nil || k != fakeKey {
		t.Fatalf("a private key file: %v", err)
	}
	if _, err := readKeyFile(writeKey(t, 0o440, fakeKey)); err != nil {
		t.Fatalf("owner and group read-only: %v", err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(ok, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readKeyFile(link); err != nil {
		t.Fatalf("a mounted path that resolves to a private file: %v", err)
	}
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{
		"readable by others": writeKey(t, 0o604, fakeKey),
		"writable by group":  writeKey(t, 0o660, fakeKey),
		"writable by others": writeKey(t, 0o602, fakeKey),
		"empty":              writeKey(t, 0o600, "  \n"),
		"two words":          writeKey(t, 0o600, fakeKey+" "+fakeKey),
		"too big":            writeKey(t, 0o600, strings.Repeat("k", maxKeyBytes+1)),
		"a directory":        t.TempDir(),
		"a fifo":             fifo,
		"missing":            filepath.Join(t.TempDir(), "nope"),
	} {
		k, err := readKeyFile(p)
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
		if k != "" || strings.Contains(err.Error(), fakeKey) {
			t.Errorf("%s: the refusal quotes the key", name)
		}
	}
}

// A provider refusal that quotes the key or session reaches the hub as its
// error code only.
func TestProviderErrorsNeverEchoSecrets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided: ` + fakeKey + ` for session sess_SECRET123","code":"invalid_api_key"}}`))
	}))
	defer srv.Close()
	l := &Live{KeyFile: writeKey(t, 0o600, fakeKey), BaseURL: srv.URL}
	_, _, err := l.Start(context.Background(), "v=0\r\n", Options{})
	if err == nil {
		t.Fatal("a refused call started")
	}
	if strings.Contains(err.Error(), fakeKey) || strings.Contains(err.Error(), "sess_SECRET123") {
		t.Fatalf("the error echoes secret material: %v", err)
	}
	if !strings.Contains(err.Error(), "invalid_api_key") {
		t.Fatalf("the code is lost: %v", err)
	}
	if got := providerError([]byte(`{"error":{"code":"` + fakeKey + ` x"}}`)); got != "no reason given" {
		t.Fatalf("a code that is not a code: %q", got)
	}
	if errors.Is(err, ErrOff) {
		t.Fatal("a refusal is not 'off'")
	}
}
