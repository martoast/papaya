package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/webpush"
)

func TestPushPayloadStaysOnPapayaAndFitsOnePush(t *testing.T) {
	for in, want := range map[string]string{
		"/?thread=th-1":            "/?thread=th-1",
		"https://evil.example/":    "/",
		"//evil.example/":          "/",
		"/\\evil.example":          "/",
		"javascript:alert(1)":      "/",
		"":                         "/",
		"/?thread=x\r\nSet-Cookie": "/",
	} {
		if got := pushPayload(Notification{URL: in})["url"]; got != want {
			t.Errorf("url %q: got %q, want %q", in, got, want)
		}
	}
	p := pushPayload(Notification{Title: strings.Repeat("t", 500), Body: strings.Repeat("é", 5000), Tag: strings.Repeat("g", 500)})
	raw, _ := json.Marshal(p)
	if len(raw) > webpush.MaxPayload {
		t.Fatalf("payload of %d bytes is over %d", len(raw), webpush.MaxPayload)
	}
	if !strings.HasSuffix(p["body"], "…") {
		t.Fatal("a cut body has no ellipsis")
	}
	if pushPayload(Notification{})["title"] != "Papaya" {
		t.Fatal("an empty title is not Papaya")
	}
}

func TestPushLabel(t *testing.T) {
	if got := pushLabel("Safari\x00 on\n iPhone"); got != "Safari on iPhone" {
		t.Fatalf("got %q", got)
	}
	if pushLabel("") != "a browser" {
		t.Fatal("empty label")
	}
	if n := len([]rune(pushLabel(strings.Repeat("x", 300)))); n > maxPushLabel {
		t.Fatalf("label of %d runes", n)
	}
}
