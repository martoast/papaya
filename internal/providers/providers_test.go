package providers

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/martoast/papaya/internal/runner"
)

func TestMaskEmail(t *testing.T) {
	for in, want := range map[string]string{
		"alexander@example.com":     "a…@example.com",
		"a@example.com":             "a…@example.com",
		"Zoë.B@mail.example.org":    "Z…@mail.example.org",
		"émile@example.com":         "é…@example.com",
		"  alex@example.com \n":     "a…@example.com",
		"":                          "",
		"alexander":                 "",
		"@example.com":              "",
		"alexander@":                "",
		"a@b@example.com":           "",
		"alex ander@example.com":    "",
		"alexander@exa mple.com":    "",
		"alexander@example.com\x00": "",
		"@":                         "",
	} {
		if got := MaskEmail(in); got != want {
			t.Errorf("MaskEmail(%q) = %q, want %q", in, got, want)
		}
	}
}

func codexProbe() runner.ProbeResult {
	return runner.ProbeResult{
		Driver: "codex", State: runner.ProbeReady, Exe: "/home/alexander/.local/bin/codex", Version: "0.174.0",
		Who: &runner.ProbeWho{Kind: "chatgpt", Email: "alexander@example.com", Plan: "plus"},
		Models: []runner.ProbeModel{
			{ID: "gpt-x", Label: "GPT-X", IsDefault: true, Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium"},
			{ID: "gpt-secret", Label: "Secret", Hidden: true},
			{ID: "gpt-bare"},
		},
		Limits: &runner.ProbeLimits{Primary: &runner.ProbeWindow{UsedPercent: 12, WindowMins: 300, ResetsAt: 1799091359}},
	}
}

func TestFromProbe(t *testing.T) {
	r := codexProbe()
	p := FromProbe("node:workstation", r, 1796499357830)
	want := Provider{
		Machine: "node:workstation", Driver: "codex", Account: "codex", Label: "Codex",
		State: "ready", Version: "0.174.0",
		Who: &Who{Kind: "chatgpt", Email: "a…@example.com", Plan: "plus"},
		Models: []Model{
			{ID: "gpt-x", Label: "GPT-X", IsDefault: true, Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium"},
			{ID: "gpt-bare", Label: "gpt-bare"},
		},
		Limits:    &Limits{Primary: &Window{UsedPercent: 12, WindowMins: 300, ResetsAt: 1799091359}},
		CheckedAt: 1796499357830,
	}
	if !reflect.DeepEqual(p, want) {
		t.Fatalf("got  %+v\nwant %+v", p, want)
	}

	// What the page gets: the names of 19.6, and neither the full address
	// nor where the executable is.
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON := `{"machine":"node:workstation","driver":"codex","account":"codex","label":"Codex","state":"ready","version":"0.174.0",` +
		`"who":{"kind":"chatgpt","email":"a…@example.com","plan":"plus"},` +
		`"models":[{"id":"gpt-x","label":"GPT-X","isDefault":true,"efforts":["low","medium","high"],"defaultEffort":"medium"},` +
		`{"id":"gpt-bare","label":"gpt-bare","isDefault":false}],` +
		`"limits":{"primary":{"usedPercent":12,"windowMins":300,"resetsAt":1799091359}},"checkedAt":1796499357830}`
	if string(raw) != wantJSON {
		t.Fatalf("got  %s\nwant %s", raw, wantJSON)
	}
	for _, secret := range []string{"alexander", "/home", ".local/bin", "exe", "gpt-secret", "hidden"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("the page would be told %q: %s", secret, raw)
		}
	}

	// The provider shares nothing with the probe's answer.
	r.Models[0].Efforts[0] = "changed"
	r.Who.Plan = "changed"
	r.Limits.Primary.UsedPercent = 99
	if p.Models[0].Efforts[0] != "low" || p.Who.Plan != "plus" || p.Limits.Primary.UsedPercent != 12 {
		t.Fatalf("the provider changed with the probe's answer: %+v", p)
	}
}

func TestFromProbeOtherStates(t *testing.T) {
	p := FromProbe("m", runner.ProbeResult{Driver: "antigravity", State: runner.ProbeUnknown, Exe: "/usr/local/bin/agy", Version: "1.5.22",
		Message: "Sign-in is checked when a chat starts"}, 5)
	want := Provider{Machine: "m", Driver: "antigravity", Account: "antigravity", Label: "Antigravity", State: "unknown",
		Version: "1.5.22", Message: "Sign-in is checked when a chat starts", Models: []Model{}, CheckedAt: 5}
	if !reflect.DeepEqual(p, want) {
		t.Fatalf("got %+v", p)
	}
	// No models is an empty list for the page, not null.
	raw, _ := json.Marshal(p)
	if !strings.Contains(string(raw), `"models":[]`) || strings.Contains(string(raw), "who") || strings.Contains(string(raw), "limits") || strings.Contains(string(raw), "stale") {
		t.Fatalf("got %s", raw)
	}

	p = FromProbe("m", runner.ProbeResult{Driver: "claude", State: runner.ProbeNotInstalled, Message: "claude was not found on this machine"}, 6)
	if p.Label != "Claude" || p.Account != "claude" || p.State != "not_installed" || p.Message == "" {
		t.Fatalf("got %+v", p)
	}

	// A custom provider has no address; one that is not an address is not
	// passed on in any form.
	p = FromProbe("m", runner.ProbeResult{Driver: "codex", State: runner.ProbeReady, Who: &runner.ProbeWho{Kind: "custom"}}, 7)
	if *p.Who != (Who{Kind: "custom"}) {
		t.Fatalf("who = %+v", p.Who)
	}
	p = FromProbe("m", runner.ProbeResult{Driver: "codex", State: runner.ProbeReady, Who: &runner.ProbeWho{Kind: "chatgpt", Email: "alexander"}}, 7)
	if *p.Who != (Who{Kind: "chatgpt"}) {
		t.Fatalf("who = %+v", p.Who)
	}

	// Limits that name no window are left out.
	p = FromProbe("m", runner.ProbeResult{Driver: "codex", State: runner.ProbeReady, Limits: &runner.ProbeLimits{}}, 7)
	if p.Limits != nil {
		t.Fatalf("limits = %+v", p.Limits)
	}
	if Label("gemini") != "gemini" {
		t.Fatal("an unknown driver is shown by its own name")
	}
}

func TestCachePutAndGet(t *testing.T) {
	c := NewCache()
	if _, ok := c.Get("m1", "codex"); ok {
		t.Fatal("an empty cache knows something")
	}
	if got := c.List("m1"); got == nil || len(got) != 0 {
		t.Fatalf("List = %#v, want an empty list", got)
	}
	if got := c.All(); got == nil || len(got) != 0 {
		t.Fatalf("All = %#v, want an empty list", got)
	}

	p := FromProbe("m1", codexProbe(), 1000)
	c.Put(p)
	got, ok := c.Get("m1", "codex")
	if !ok || !reflect.DeepEqual(got, p) {
		t.Fatalf("got %+v", got)
	}
	if _, ok := c.Get("m2", "codex"); ok {
		t.Fatal("another machine has m1's answer")
	}
	if _, ok := c.Get("m1", "claude"); ok {
		t.Fatal("another driver has codex's answer")
	}

	// What goes in and what comes out are copies.
	p.Models[0].ID = "changed"
	p.Models[0].Efforts[0] = "changed"
	p.Who.Email = "changed"
	p.Limits.Primary.UsedPercent = 99
	got.Models[1].ID = "changed"
	got.Who.Plan = "changed"
	again, _ := c.Get("m1", "codex")
	if !reflect.DeepEqual(again, FromProbe("m1", codexProbe(), 1000)) {
		t.Fatalf("the cache's entry changed from outside: %+v", again)
	}
	for _, l := range [][]Provider{c.List("m1"), c.All()} {
		l[0].Models[0].Efforts[0] = "changed"
		l[0].Limits.Primary.ResetsAt = 1
	}
	again, _ = c.Get("m1", "codex")
	if !reflect.DeepEqual(again, FromProbe("m1", codexProbe(), 1000)) {
		t.Fatalf("the cache's entry changed through a list: %+v", again)
	}

	// A newer answer replaces the whole entry.
	c.Put(FromProbe("m1", runner.ProbeResult{Driver: "codex", State: runner.ProbeSignIn, Message: "sign in"}, 2000))
	got, _ = c.Get("m1", "codex")
	if got.State != "sign_in" || got.Who != nil || len(got.Models) != 0 || got.Limits != nil || got.CheckedAt != 2000 {
		t.Fatalf("got %+v", got)
	}

	// The zero value works too.
	var zero Cache
	if zero.Fresh("m", "codex", 1, 1) || len(zero.All()) != 0 {
		t.Fatal("a zero cache knows something")
	}
	zero.Fail("m", "codex", 1, "x")
	zero.Put(FromProbe("m", codexProbe(), 2))
	if len(zero.All()) != 1 {
		t.Fatal("a zero cache keeps nothing")
	}
}

func TestCacheListAndAllAreOrdered(t *testing.T) {
	c := NewCache()
	for _, md := range [][2]string{{"m2", "codex"}, {"m1", "codex"}, {"m2", "antigravity"}, {"m1", "claude"}, {"m10", "claude"}} {
		c.Put(FromProbe(md[0], runner.ProbeResult{Driver: md[1], State: runner.ProbeReady}, 1))
	}
	names := func(ps []Provider) string {
		var s []string
		for _, p := range ps {
			s = append(s, p.Machine+"/"+p.Driver)
		}
		return strings.Join(s, " ")
	}
	if got := names(c.All()); got != "m1/claude m1/codex m10/claude m2/antigravity m2/codex" {
		t.Fatalf("All = %s", got)
	}
	if got := names(c.List("m2")); got != "m2/antigravity m2/codex" {
		t.Fatalf("List(m2) = %s", got)
	}
	if got := names(c.List("m")); got != "" {
		t.Fatalf("List(m) = %s", got)
	}
}

func TestCacheFailKeepsTheLastGoodAnswer(t *testing.T) {
	c := NewCache()
	good := FromProbe("m1", codexProbe(), 1000)
	c.Put(good)

	c.Fail("m1", "codex", 5000, "the machine did not answer")
	got, _ := c.Get("m1", "codex")
	want := good
	want.Stale = true
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after a failure:\ngot  %+v\nwant %+v", got, want)
	}
	if got.State != "ready" || got.CheckedAt != 1000 || len(got.Models) != 2 || got.Who.Email != "a…@example.com" {
		t.Fatalf("got %+v", got)
	}
	raw, _ := json.Marshal(got)
	if !strings.Contains(string(raw), `"stale":true`) {
		t.Fatalf("the page is not told it is stale: %s", raw)
	}

	// A second failure changes nothing more.
	c.Fail("m1", "codex", 9000, "still nothing")
	got, _ = c.Get("m1", "codex")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after two failures: %+v", got)
	}

	// The next answer clears it, even one handed in marked stale.
	next := FromProbe("m1", codexProbe(), 12000)
	next.Stale = true
	c.Put(next)
	got, _ = c.Get("m1", "codex")
	if got.Stale || got.CheckedAt != 12000 || got.State != "ready" {
		t.Fatalf("after the next answer: %+v", got)
	}
}

// Any answer from the machine is a good answer, "not installed" included:
// a failure after it does not turn it into "unreachable".
func TestCacheFailAfterAnAnswerThatIsNotReady(t *testing.T) {
	c := NewCache()
	c.Put(FromProbe("m1", runner.ProbeResult{Driver: "codex", State: runner.ProbeNotInstalled, Message: "codex was not found"}, 1000))
	c.Fail("m1", "codex", 2000, "the machine did not answer")
	got, _ := c.Get("m1", "codex")
	if got.State != "not_installed" || got.Message != "codex was not found" || !got.Stale || got.CheckedAt != 1000 {
		t.Fatalf("got %+v", got)
	}
}

func TestCacheFailWithNoAnswerEver(t *testing.T) {
	c := NewCache()
	c.Fail("m1", "codex", 5000, "the machine did not answer")
	got, ok := c.Get("m1", "codex")
	want := Provider{Machine: "m1", Driver: "codex", Account: "codex", Label: "Codex", State: StateUnreachable,
		Message: "the machine did not answer", Models: []Model{}, CheckedAt: 5000, Stale: true}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}

	// Still no answer: the newer reason and time.
	c.Fail("m1", "codex", 7000, "the connection was refused")
	got, _ = c.Get("m1", "codex")
	if got.State != StateUnreachable || got.Message != "the connection was refused" || got.CheckedAt != 7000 || !got.Stale {
		t.Fatalf("got %+v", got)
	}

	// The first answer replaces it, and from then on a failure keeps it.
	c.Put(FromProbe("m1", codexProbe(), 8000))
	c.Fail("m1", "codex", 9000, "gone again")
	got, _ = c.Get("m1", "codex")
	if got.State != "ready" || !got.Stale || got.Message != "" || len(got.Models) != 2 {
		t.Fatalf("got %+v", got)
	}

	// One driver's failure says nothing of another's.
	if _, ok := c.Get("m1", "claude"); ok {
		t.Fatal("a failure for codex made an entry for claude")
	}
}

func TestCacheFresh(t *testing.T) {
	const maxAge = 5 * 60 * 1000
	c := NewCache()
	if c.Fresh("m1", "codex", 1000, maxAge) {
		t.Fatal("nothing known is fresh")
	}
	c.Put(FromProbe("m1", codexProbe(), 1000))
	for now, want := range map[int64]bool{
		1000:              true,
		1000 + maxAge - 1: true,
		1000 + maxAge:     false,
		1000 + 10*maxAge:  false,
		999:               false, // dated after now: ask again
	} {
		if got := c.Fresh("m1", "codex", now, maxAge); got != want {
			t.Errorf("Fresh at %d = %v, want %v", now, got, want)
		}
	}
	if c.Fresh("m1", "claude", 1000, maxAge) || c.Fresh("m2", "codex", 1000, maxAge) {
		t.Fatal("another entry's freshness was used")
	}
	if c.Fresh("m1", "codex", 1000, 0) {
		t.Fatal("nothing is fresh for a maximum age of zero")
	}

	// A failed try counts as a try: a machine that is down is asked again
	// once per maxAge, while the entry keeps the time of its last answer.
	later := int64(1000 + 2*maxAge)
	c.Fail("m1", "codex", later, "down")
	if !c.Fresh("m1", "codex", later+1, maxAge) {
		t.Fatal("asked again right after a failed try")
	}
	if c.Fresh("m1", "codex", later+maxAge, maxAge) {
		t.Fatal("never asked again after a failed try")
	}
	if got, _ := c.Get("m1", "codex"); got.CheckedAt != 1000 || !got.Stale {
		t.Fatalf("got %+v", got)
	}

	// The same for a machine that never answered.
	c.Fail("m3", "codex", 50, "down")
	if !c.Fresh("m3", "codex", 51, maxAge) || c.Fresh("m3", "codex", 50+maxAge, maxAge) {
		t.Fatal("a machine that never answered is not retried once per maxAge")
	}
}

func TestCacheConcurrentUse(t *testing.T) {
	c := NewCache()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			machine := fmt.Sprintf("m%d", i%3)
			for n := int64(0); n < 200; n++ {
				switch n % 4 {
				case 0:
					c.Put(FromProbe(machine, codexProbe(), n))
				case 1:
					c.Fail(machine, "codex", n, "down")
				case 2:
					if p, ok := c.Get(machine, "codex"); ok {
						p.Models[0].Efforts[0] = "mine"
					}
					c.Fresh(machine, "codex", n, 100)
				default:
					for _, p := range c.All() {
						if p.Who != nil {
							p.Who.Email = "mine"
						}
					}
					c.List(machine)
				}
			}
		}(i)
	}
	wg.Wait()
	if got := len(c.All()); got != 3 {
		t.Fatalf("%d entries", got)
	}
}
