package main

import (
	"io"
	"os"
	"testing"
)

func TestCredStoreTokenPipeDeliversOnceAndWipes(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()

	st := &credStore{tokenPipe: pw}
	tok := []byte("sk-ant-oat01-fake-pipe-token")
	if !st.set(tok, 0) {
		t.Fatal("set returned false")
	}
	got, err := io.ReadAll(pr)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "sk-ant-oat01-fake-pipe-token\n" {
		t.Fatalf("pipe read = %q, want token+newline", string(got))
	}
	// A second set (e.g. hub reconnect) succeeds cleanly without panicking on nil pipe.
	if !st.set([]byte("sk-ant-oat01-fake-pipe-token"), 0) {
		t.Fatal("second set returned false")
	}
	st.close()
}

func TestCredStoreTokenPipeClosesOnRevokeBeforeDelivery(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()

	st := &credStore{tokenPipe: pw}
	st.clear()
	got, err := io.ReadAll(pr)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("expected empty EOF after clear, got %q", string(got))
	}
}
