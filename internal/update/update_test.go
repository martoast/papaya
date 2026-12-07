package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNewer(t *testing.T) {
	cases := []struct {
		latest, current string
		want            bool
	}{
		{"0.4.2", "0.4.1", true},
		{"0.5.0", "0.4.9", true},
		{"1.0.0", "0.9.9", true},
		{"0.4.1", "0.4.1", false},
		{"0.4.0", "0.4.1", false},
		{"0.4.2", "v0.4.1", true},
		{"0.4.2", "0.4.0-chat-pilot.964da42", false}, // a pilot build is never behind
		{"0.4.2", "0.1.0", false},                    // unstamped dev build
		{"0.4.2", "", false},
		{"", "0.4.1", false},
		{"0.4.2-rc1", "0.4.1", false},
	}
	for _, c := range cases {
		if got := Newer(c.latest, c.current); got != c.want {
			t.Errorf("Newer(%q, %q) = %v, want %v", c.latest, c.current, got, c.want)
		}
	}
}

func TestCheckReadsTheLatestRelease(t *testing.T) {
	body := `{"tag_name":"v0.4.2","html_url":"https://github.com/martoast/papaya/releases/tag/v0.4.2","draft":false,"prerelease":false}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			t.Error("no User-Agent")
		}
		w.Write([]byte(body))
	}))
	defer srv.Close()
	c := &Checker{Current: "0.4.1", URL: srv.URL}
	if s := c.Status(); s.Available || s.Latest != "" {
		t.Fatalf("before a check: %+v", s)
	}
	if err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := c.Status()
	if !s.Available || s.Latest != "0.4.2" || s.Command != Command || s.URL == "" || s.CheckedAt == 0 {
		t.Fatalf("after a check: %+v", s)
	}
	c.Current = "0.4.2"
	if s := c.Status(); s.Available || s.Command != "" {
		t.Fatalf("up to date: %+v", s)
	}
}

func TestCheckKeepsTheLastAnswerOnFailure(t *testing.T) {
	ok := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ok {
			http.Error(w, "rate limited", http.StatusForbidden)
			return
		}
		w.Write([]byte(`{"tag_name":"v0.4.2","html_url":"u"}`))
	}))
	defer srv.Close()
	c := &Checker{Current: "0.4.1", URL: srv.URL}
	if err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	ok = false
	if err := c.Check(context.Background()); err == nil {
		t.Fatal("a 403 was not reported")
	}
	if s := c.Status(); !s.Available || s.Latest != "0.4.2" {
		t.Fatalf("the last answer was lost: %+v", s)
	}
}
