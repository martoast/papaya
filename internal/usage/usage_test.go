package usage

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func byID(ws []Window) map[string]Window {
	m := map[string]Window{}
	for _, w := range ws {
		m[w.ID] = w
	}
	return m
}

func TestParseClaudeUsage(t *testing.T) {
	raw := []byte(`{
	  "five_hour": {"utilization": 38.0, "resets_at": "2026-12-07T03:00:00Z"},
	  "seven_day": {"utilization": 61.5, "resets_at": "2026-12-11T18:00:00.123Z"},
	  "limits": [
	    {"kind": "weekly_scoped", "percent": 80, "resets_at": "2026-12-11T18:00:00Z", "scope": {"model": {"display_name": "Opus 4.5"}}},
	    {"kind": "something_else", "percent": 5}
	  ],
	  "extra_usage": {"is_enabled": true, "monthly_limit": 5000, "used_credits": 1250, "utilization": null}
	}`)
	l, err := ParseClaudeUsage(raw, 42)
	if err != nil {
		t.Fatal(err)
	}
	ws := byID(l.Windows)
	if w := ws["five_hour"]; w.Kind != KindSession || w.UsedPercent != 38 || w.ResetsAt != time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("five_hour %+v", w)
	}
	if w := ws["seven_day"]; w.Kind != KindWeekly || w.UsedPercent != 61.5 {
		t.Fatalf("seven_day %+v", w)
	}
	if w := ws["seven_day_opus_4_5"]; w.Label != "Weekly · Opus 4.5" || w.UsedPercent != 80 {
		t.Fatalf("scoped %+v", w)
	}
	if w := ws["monthly_spend"]; w.Kind != KindMonthly || w.UsedPercent != 25 {
		t.Fatalf("extra usage %+v", w)
	}
	if len(l.Windows) != 4 || l.Windows[0].ID != "five_hour" || l.Windows[1].ID != "seven_day" {
		t.Fatalf("order %+v", l.Windows)
	}
	// A window without a utilization is left out, not shown as 0.
	l, _ = ParseClaudeUsage([]byte(`{"five_hour":{"utilization":null,"resets_at":null},"seven_day":{"utilization":3,"resets_at":null}}`), 1)
	if len(l.Windows) != 1 || l.Windows[0].ID != "seven_day" {
		t.Fatalf("null utilization: %+v", l.Windows)
	}
	if _, err := ParseClaudeUsage([]byte(`<html>`), 1); err == nil {
		t.Fatal("garbage accepted")
	}
}

// The rate_limit_info Claude Code sends in its stream (recorded,
// internal/agent/claude/testdata).
func TestClaudeEventWindows(t *testing.T) {
	raw := json.RawMessage(`{"status":"allowed","resetsAt":1796418000,"rateLimitType":"seven_day","overageStatus":"rejected","isUsingOverage":false,"unifiedWindows":{"seven_day":{"utilization":0.53,"resetsAt":1796418000,"status":"allowed"},"five_hour":{"utilization":0.2,"resetsAt":1796400000}}}`)
	ws := byID(ClaudeEventWindows(raw))
	if w := ws["seven_day"]; w.UsedPercent != 53 || w.ResetsAt != 1796418000*1000 || w.Kind != KindWeekly {
		t.Fatalf("seven_day %+v", w)
	}
	if w := ws["five_hour"]; w.UsedPercent != 20 {
		t.Fatalf("five_hour %+v", w)
	}
	// The top-level utilization (older Claude Code) and an unknown type.
	ws = byID(ClaudeEventWindows(json.RawMessage(`{"rateLimitType":"five_hour","utilization":0.9,"resetsAt":10}`)))
	if ws["five_hour"].UsedPercent != 90 {
		t.Fatalf("top level %+v", ws)
	}
	if got := ClaudeEventWindows(json.RawMessage(`{"rateLimitType":"seven_day_overage_included","utilization":0.4}`)); len(got) != 0 {
		t.Fatalf("an unnamed bucket was kept: %+v", got)
	}
}

// Codex's snapshot (recorded account/rateLimits/updated, Go plan: one
// monthly window) and the 5-hour/weekly pair of paid plans.
func TestCodexWindows(t *testing.T) {
	var snap CodexSnapshot
	if err := json.Unmarshal([]byte(`{"limitId":"codex","primary":{"usedPercent":2,"windowDurationMins":43200,"resetsAt":1799091373},"secondary":null,"individualLimit":null,"planType":"go"}`), &snap); err != nil {
		t.Fatal(err)
	}
	ws := CodexWindows(snap)
	if len(ws) != 1 || ws[0].Kind != KindMonthly || ws[0].UsedPercent != 2 || ws[0].ResetsAt != 1799091373000 {
		t.Fatalf("go plan %+v", ws)
	}
	snap = CodexSnapshot{}
	json.Unmarshal([]byte(`{"planType":"pro","primary":{"usedPercent":12},"secondary":{"usedPercent":40,"resetsAt":5}}`), &snap)
	ws = CodexWindows(snap)
	if len(ws) != 2 || ws[0].Kind != KindSession || ws[1].Kind != KindWeekly || ws[1].ResetsAt != 5000 {
		t.Fatalf("pro %+v", ws)
	}
	snap.LimitID = "gpt-5-codex-mini"
	if CodexWindows(snap) != nil {
		t.Fatal("a model's own limit was kept")
	}
}

func TestParseCodexUsage(t *testing.T) {
	l, err := ParseCodexUsage([]byte(`{"plan_type":"plus","rate_limit":{"primary_window":{"used_percent":33,"reset_at":1800000000,"limit_window_seconds":18000},"secondary_window":{"used_percent":70,"reset_at":1800500000,"limit_window_seconds":604800}}}`), 7)
	if err != nil {
		t.Fatal(err)
	}
	ws := byID(l.Windows)
	if l.Plan != "ChatGPT Plus" || ws["primary"].Kind != KindSession || ws["primary"].UsedPercent != 33 || ws["secondary"].Kind != KindWeekly || ws["secondary"].ResetsAt != 1800500000000 {
		t.Fatalf("%+v", l)
	}
}

func TestStoreMergesAndKeepsLastGood(t *testing.T) {
	var changes atomic.Int32
	s := NewStore(func() { changes.Add(1) })
	s.Update("hub:a", []Window{{ID: "seven_day", Kind: KindWeekly, UsedPercent: 50}}, 10)
	s.Update("hub:a", []Window{{ID: "five_hour", Kind: KindSession, UsedPercent: 140}}, 11)
	l, _ := s.Get("hub:a")
	if len(l.Windows) != 2 || l.Windows[0].ID != "five_hour" || l.Windows[0].UsedPercent != 100 || l.CheckedAt != 11 {
		t.Fatalf("merge %+v", l)
	}
	// A failed reading keeps the windows and says why.
	s.Set("hub:a", Limits{CheckedAt: 20, Unavailable: &Unavailable{Reason: ReasonFailed, Message: "x"}})
	l, _ = s.Get("hub:a")
	if len(l.Windows) != 2 || l.CheckedAt != 11 || l.Unavailable == nil {
		t.Fatalf("last good %+v", l)
	}
	// A full reading replaces.
	s.Set("hub:a", Limits{CheckedAt: 30, Windows: []Window{{ID: "seven_day", Kind: KindWeekly, UsedPercent: 60}}})
	l, _ = s.Get("hub:a")
	if len(l.Windows) != 1 || l.Unavailable != nil {
		t.Fatalf("replace %+v", l)
	}
	if changes.Load() != 4 {
		t.Fatalf("changes %d", changes.Load())
	}
}

const secret = "sk-ant-oat01-SYNTHETIC-usage-0123456789"

func TestPollerReadsEachAccountWithItsToken(t *testing.T) {
	var claudeHits, codexHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/claude":
			claudeHits.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+secret || r.Header.Get("anthropic-beta") != "oauth-2025-04-20" || !strings.HasPrefix(r.Header.Get("User-Agent"), "claude-code/") {
				// What a setup token (scope user:inference) gets.
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"bad token ` + secret + `"}`))
				return
			}
			_, _ = w.Write([]byte(`{"five_hour":{"utilization":10,"resets_at":null},"seven_day":{"utilization":20,"resets_at":null}}`))
		default:
			codexHits.Add(1)
		}
	}))
	defer srv.Close()
	now := time.Unix(1_800_000_000, 0)
	s := NewStore(nil)
	s.Update("hub:gone", []Window{{ID: "x"}}, 1)
	s.Update("hub:c2", []Window{{ID: "seven_day", Kind: KindWeekly, UsedPercent: 44}}, 1)
	s.Set("hub:x1", Limits{CheckedAt: 1, Windows: []Window{{ID: "primary", Kind: KindSession, UsedPercent: 5}}}) // from the probe
	p := &Poller{Store: s, ClaudeURL: srv.URL + "/claude", CodexURL: srv.URL + "/codex", Now: func() time.Time { return now },
		Accounts: func() []Account {
			return []Account{
				{Key: "hub:c1", Driver: DriverClaude, Token: func() (string, string, error) { return secret, "", nil }},
				{Key: "hub:c2", Driver: DriverClaude, Token: func() (string, string, error) { return "setup-token", "", nil }},
				{Key: "hub:c3", Driver: DriverClaude, Token: func() (string, string, error) { return "", "", ErrNoToken }},
				{Key: "hub:x1", Driver: DriverCodex, Token: func() (string, string, error) { t.Error("codex asked for a token"); return "", "", nil }},
				{Key: "hub:x2", Driver: DriverCodex, Token: func() (string, string, error) { t.Error("codex asked for a token"); return "", "", nil }},
				{Key: "hub:g1", Driver: "antigravity", Token: func() (string, string, error) { t.Error("an unsupported driver asked for a token"); return "", "", nil }},
			}
		}}
	p.Poll(context.Background(), false)
	all := s.All()
	if _, ok := all["hub:gone"]; ok {
		t.Fatal("a removed account was kept")
	}
	if l := all["hub:c1"]; len(l.Windows) != 2 || l.Unavailable != nil {
		t.Fatalf("c1 %+v", l)
	}
	l := all["hub:c2"]
	if l.Unavailable == nil || l.Unavailable.Reason != ReasonStreamOnly || len(l.Windows) != 1 || l.Windows[0].UsedPercent != 44 {
		t.Fatalf("a sign-in that may not read its usage keeps the stream's windows, marked stream-only: %+v", l)
	}
	if strings.Contains(l.Unavailable.Message, secret) || !strings.Contains(l.Unavailable.Message, "after each turn") {
		t.Fatalf("message %q", l.Unavailable.Message)
	}
	if l := all["hub:c3"]; l.Unavailable == nil || l.Unavailable.Reason != ReasonFailed {
		t.Fatalf("c3 %+v", l)
	}
	if l := all["hub:x1"]; len(l.Windows) != 1 || l.Unavailable != nil {
		t.Fatalf("the probe's codex reading must stay as it is: %+v", l)
	}
	if l := all["hub:x2"]; l.Unavailable == nil || l.Unavailable.Reason != ReasonUnsupported || l.External == nil || l.External.URL != ChatGPTUsage.URL {
		t.Fatalf("a ChatGPT account without numbers links to ChatGPT's page: %+v", l)
	}
	if codexHits.Load() != 0 {
		t.Fatal("ChatGPT's usage page was asked with an API sign-in")
	}
	if l := all["hub:g1"]; l.Unavailable == nil || l.Unavailable.Reason != ReasonUnsupported {
		t.Fatalf("g1 %+v", l)
	}
	if claudeHits.Load() != 2 {
		t.Fatalf("claude reads %d", claudeHits.Load())
	}
	// The next poll does not ask the refusing sign-in again for 6 hours; an
	// on-demand refresh right after is throttled per account.
	now = now.Add(DefaultEvery)
	p.Poll(context.Background(), false)
	if claudeHits.Load() != 3 {
		t.Fatalf("after 5 min: %d reads (c1 only)", claudeHits.Load())
	}
	p.Poll(context.Background(), true)
	if claudeHits.Load() != 3 {
		t.Fatalf("forced refresh was not throttled: %d", claudeHits.Load())
	}
	now = now.Add(streamOnlyFor)
	p.Poll(context.Background(), false)
	if claudeHits.Load() != 5 {
		t.Fatalf("after 6 h the refusing sign-in is asked again: %d", claudeHits.Load())
	}
}

// A 429 makes the poller wait per account: what Retry-After says, else 10
// minutes doubling up to 2 hours; on-demand refreshes wait too. What is
// known stays as it was (the bars do not turn into a failure); an account
// with nothing known says why.
func TestPollerBacksOffOn429(t *testing.T) {
	var hits atomic.Int32
	var retryAfter atomic.Value
	retryAfter.Store("")
	var ok atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if ok.Load() {
			_, _ = w.Write([]byte(`{"five_hour":{"utilization":5,"resets_at":null}}`))
			return
		}
		if ra := retryAfter.Load().(string); ra != "" {
			w.Header().Set("Retry-After", ra)
		}
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	now := time.Unix(1_800_000_000, 0)
	s := NewStore(nil)
	s.Update("hub:known", []Window{{ID: "seven_day", Kind: KindWeekly, UsedPercent: 10}}, 1)
	tok := func() (string, string, error) { return "t", "", nil }
	p := &Poller{Store: s, ClaudeURL: srv.URL, Now: func() time.Time { return now },
		Accounts: func() []Account {
			return []Account{{Key: "hub:known", Driver: DriverClaude, Token: tok}, {Key: "hub:new", Driver: DriverClaude, Token: tok}}
		}}
	poll := func(forced bool) { p.Poll(context.Background(), forced) }

	poll(false)
	if hits.Load() != 2 {
		t.Fatalf("hits %d", hits.Load())
	}
	known, _ := s.Get("hub:known")
	if len(known.Windows) != 1 || known.Unavailable != nil || known.CheckedAt != 1 {
		t.Fatalf("a 429 must leave what is known as it was: %+v", known)
	}
	if l, _ := s.Get("hub:new"); l.Unavailable == nil || !strings.Contains(l.Unavailable.Message, "asked Papaya to wait") {
		t.Fatalf("an account with nothing known says why: %+v", l)
	}
	// Within the first 10 minutes nothing is asked, forced or not.
	now = now.Add(9 * time.Minute)
	poll(false)
	poll(true)
	if hits.Load() != 2 {
		t.Fatalf("asked during the backoff: %d", hits.Load())
	}
	// After 10: asked again; refused again, the wait doubles to 20.
	now = now.Add(2 * time.Minute)
	poll(false)
	if hits.Load() != 4 {
		t.Fatalf("hits %d", hits.Load())
	}
	now = now.Add(15 * time.Minute)
	poll(true)
	if hits.Load() != 4 {
		t.Fatal("the doubled wait was not kept")
	}
	// Retry-After decides when it is given.
	now = now.Add(6 * time.Minute)
	retryAfter.Store("3600")
	poll(false)
	if hits.Load() != 6 {
		t.Fatalf("hits %d", hits.Load())
	}
	now = now.Add(50 * time.Minute)
	poll(false)
	if hits.Load() != 6 {
		t.Fatal("Retry-After was not honoured")
	}
	// An answer ends the backoff.
	now = now.Add(11 * time.Minute)
	ok.Store(true)
	poll(false)
	if l, _ := s.Get("hub:known"); l.Unavailable != nil || len(l.Windows) != 1 || l.Windows[0].ID != "five_hour" {
		t.Fatalf("after the answer: %+v", l)
	}
	now = now.Add(DefaultEvery)
	poll(false)
	if hits.Load() != 10 {
		t.Fatalf("not asked again normally: %d", hits.Load())
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	if retryAfter("120", now) != 2*time.Minute || retryAfter("", now) != 0 || retryAfter("soon", now) != 0 {
		t.Fatal("seconds")
	}
	if d := retryAfter(now.Add(time.Hour).UTC().Format(http.TimeFormat), now); d != time.Hour {
		t.Fatalf("date: %v", d)
	}
}
