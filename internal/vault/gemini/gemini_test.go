package gemini

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/vault"
)

func TestImportAndRefresh(t *testing.T) {
	now := time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.PostForm.Get("refresh_token") == "bad-rt" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		if r.PostForm.Get("client_id") != "cid" || r.PostForm.Get("client_secret") != "csec" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "ya29.fresh",
			"expires_in":   3599,
			"token_type":   "Bearer",
		})
	}))
	defer srv.Close()

	cl := &Client{
		HTTP:         srv.Client(),
		TokenURL:     srv.URL,
		ClientID:     "cid",
		ClientSecret: "csec",
		Now:          func() time.Time { return now },
	}

	raw := []byte(`{"token":{"access_token":"old","token_type":"Bearer","refresh_token":"1//good-rt","expiry":"2026-12-05T17:00:00Z","expires_in":3599},"auth_method":"consumer","id_token_email":"alex@example.com"}`)
	got, err := cl.ImportCLIToken(context.Background(), raw)
	if err != nil {
		t.Fatalf("ImportCLIToken: %v", err)
	}
	if got.AccessToken != "ya29.fresh" || got.RefreshToken != "1//good-rt" || got.Email != "alex@example.com" {
		t.Fatalf("unexpected signin fields")
	}
	if got.ExpiresAt != now.Add(3599*time.Second).UnixMilli() {
		t.Fatalf("unexpected expiresAt: %d", got.ExpiresAt)
	}
	if got.String() != "[secret]" {
		t.Fatalf("SignIn.String() leaked")
	}

	// Rejected refresh token -> vault.Rejected
	rot, err := cl.Refresh(context.Background(), vault.Stored{RefreshToken: "bad-rt"})
	if err == nil || rot.Outcome != vault.Rejected {
		t.Fatalf("expected Rejected, got %+v err=%v", rot, err)
	}
	if strings.Contains(err.Error(), "bad-rt") {
		t.Fatalf("error leaked refresh token")
	}
}
