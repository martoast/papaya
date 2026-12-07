package usage

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Gemini's quota, read the way the Gemini CLI does: loadCodeAssist names
// the project, retrieveUserQuota gives the buckets per model.
func TestFetchGemini(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer ya29.synthetic" || r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("User-Agent"), "GeminiCLI/0.21.0/") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case strings.HasSuffix(r.URL.Path, ":loadCodeAssist"):
			if md, _ := body["metadata"].(map[string]any); md["pluginType"] != "GEMINI" {
				t.Errorf("metadata %v", body)
			}
			_, _ = w.Write([]byte(`{"currentTier":{"id":"standard-tier","name":"Gemini Code Assist"},"cloudaicompanionProject":"proj-123"}`))
		case strings.HasSuffix(r.URL.Path, ":retrieveUserQuota"):
			if body["project"] != "proj-123" {
				t.Errorf("project %v", body)
			}
			_, _ = w.Write([]byte(`{"buckets":[
			  {"remainingAmount":"80","remainingFraction":0.8,"resetTime":"2026-12-08T00:00:00Z","tokenType":"REQUESTS","modelId":"gemini-2.5-pro"},
			  {"remainingFraction":0.05,"resetTime":"2026-12-08T00:00:00Z","tokenType":"REQUESTS","modelId":"gemini-2.5-flash"},
			  {"remainingAmount":"5","tokenType":"REQUESTS","modelId":"no-fraction"}
			]}`))
		}
	}))
	defer srv.Close()
	l, err := FetchGemini(context.Background(), nil, srv.URL+"/v1internal", "ya29.synthetic", GeminiUserAgent("0.21.0"), 9)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || !strings.HasSuffix(calls[0], "/v1internal:loadCodeAssist") || !strings.HasSuffix(calls[1], "/v1internal:retrieveUserQuota") {
		t.Fatalf("calls %v", calls)
	}
	if l.Plan != "Gemini Code Assist" || len(l.Windows) != 2 {
		t.Fatalf("%+v", l)
	}
	// The tightest first.
	if w := l.Windows[0]; w.ID != "gemini_gemini_2_5_flash" || w.Label != "gemini-2.5-flash" || int(w.UsedPercent+0.5) != 95 || w.ResetsAt == 0 || w.Kind != KindOther {
		t.Fatalf("flash %+v", w)
	}
	if w := l.Windows[1]; int(w.UsedPercent+0.5) != 20 {
		t.Fatalf("pro %+v", w)
	}
	// A refused token says so by status, never by body.
	_, err = FetchGemini(context.Background(), nil, srv.URL+"/v1internal", "wrong", GeminiUserAgent("0.21.0"), 9)
	if he, ok := err.(*HTTPError); !ok || he.Status != http.StatusUnauthorized {
		t.Fatalf("err %v", err)
	}
}

func TestPollerReadsGemini(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ":loadCodeAssist") {
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":"p"}`))
			return
		}
		_, _ = w.Write([]byte(`{"buckets":[{"remainingFraction":0.5,"modelId":"gemini-2.5-pro"}]}`))
	}))
	defer srv.Close()
	s := NewStore(nil)
	p := &Poller{Store: s, GeminiURL: srv.URL + "/v1internal", Accounts: func() []Account {
		return []Account{{Key: "hub:g", Driver: DriverGemini, Token: func() (string, string, error) { return "tok", "", nil }}}
	}}
	p.Poll(context.Background(), false)
	if l, _ := s.Get("hub:g"); len(l.Windows) != 1 || l.Windows[0].UsedPercent != 50 || l.Unavailable != nil {
		t.Fatalf("%+v", l)
	}
}

// No project named: the read says why (not a failure) and never onboards
// the account (no call but loadCodeAssist).
func TestGeminiWithoutAProject(t *testing.T) {
	for _, tc := range []struct {
		load, want string
	}{
		{`{"allowedTiers":[{"id":"free-tier","isDefault":true}]}`, "once Gemini has run"},
		{`{"currentTier":{"id":"standard-tier","name":"Standard"}}`, "Google Cloud project"},
	} {
		var calls []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls = append(calls, r.URL.Path)
			_, _ = w.Write([]byte(tc.load))
		}))
		s := NewStore(nil)
		p := &Poller{Store: s, GeminiURL: srv.URL + "/v1internal", Accounts: func() []Account {
			return []Account{{Key: "hub:g", Driver: DriverGemini, Token: func() (string, string, error) { return "tok", "", nil }}}
		}}
		p.Poll(context.Background(), false)
		srv.Close()
		l, _ := s.Get("hub:g")
		if l.Unavailable == nil || l.Unavailable.Reason != ReasonUnsupported || !strings.Contains(l.Unavailable.Message, tc.want) {
			t.Fatalf("%s: %+v", tc.load, l)
		}
		if len(calls) != 1 || !strings.HasSuffix(calls[0], ":loadCodeAssist") {
			t.Fatalf("calls %v (never onboardUser)", calls)
		}
	}
}

func TestLoadShapeHasNoValues(t *testing.T) {
	got := loadShape([]byte(`{"allowedTiers":[{"id":"free-tier","isDefault":true,"name":"secret-name"}],"ineligibleTiers":[{"reasonCode":"UNSUPPORTED_LOCATION","reasonMessage":"a@b.example is not allowed","tierId":"standard-tier"}],"gcpManaged":false,"manageSubscriptionUri":"https://x.example/a@b.example"}`))
	want := "fields=allowedTiers,gcpManaged,ineligibleTiers,manageSubscriptionUri allowed=free-tier(default) ineligible=standard-tier:UNSUPPORTED_LOCATION"
	if got != want {
		t.Fatalf("%q", got)
	}
	if strings.Contains(got, "a@b") || strings.Contains(got, "secret") {
		t.Fatal("a value leaked")
	}
}

// Google refusing the client (UNSUPPORTED_CLIENT) is not asked again for 6
// hours, and the account says Google does not report its quota.
func TestGeminiUnsupportedClientPauses(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if !strings.HasPrefix(r.Header.Get("User-Agent"), "GeminiCLI/") {
			t.Errorf("user agent %q", r.Header.Get("User-Agent"))
		}
		_, _ = w.Write([]byte(`{"allowedTiers":[{"id":"standard-tier","isDefault":true}],"ineligibleTiers":[{"tierId":"free-tier","reasonCode":"UNSUPPORTED_CLIENT"}],"isWorkspaceUser":false}`))
	}))
	defer srv.Close()
	now := time.Unix(1_800_000_000, 0)
	s := NewStore(nil)
	p := &Poller{Store: s, GeminiURL: srv.URL + "/v1internal", Now: func() time.Time { return now }, Accounts: func() []Account {
		return []Account{{Key: "hub:g", Driver: DriverGemini, Token: func() (string, string, error) { return "tok", "", nil }}}
	}}
	p.Poll(context.Background(), false)
	if l, _ := s.Get("hub:g"); l.Unavailable == nil || l.Unavailable.Message != "Google does not report this sign-in's quota." {
		t.Fatalf("%+v", l)
	}
	now = now.Add(DefaultEvery)
	p.Poll(context.Background(), true)
	if calls != 1 {
		t.Fatalf("asked again within 6 h: %d", calls)
	}
	now = now.Add(streamOnlyFor)
	p.Poll(context.Background(), false)
	if calls != 2 {
		t.Fatalf("not asked again after 6 h: %d", calls)
	}
}
