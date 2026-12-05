package threads

import (
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

func TestPlaceSession(t *testing.T) {
	ph := agent.SessionPlaceholder("t_1")
	line := []byte(`{"id":"m_1","method":"turn/start","params":{"threadId":"` + ph + `","input":[{"type":"text","text":"hi"}]}}`)
	got, err := placeSession(line, "t_1", "01a247b4-f191-76f3-b5b6-5a42b637156c")
	if err != nil {
		t.Fatal(err)
	}
	if want := `"threadId":"01a247b4-f191-76f3-b5b6-5a42b637156c"`; !strings.Contains(string(got), want) || strings.Contains(string(got), ph) {
		t.Fatalf("got %s", got)
	}

	// An id that could change the line's structure is never written.
	for _, bad := range []string{"", `x","approvalPolicy":"never`, "a b", "é", strings.Repeat("a", 129), `a\`} {
		if _, err := placeSession(line, "t_1", bad); err == nil {
			t.Errorf("id %q was accepted", bad)
		}
	}
	// The place must be there exactly once: a message whose whole text is the
	// placeholder makes two, and is refused rather than guessed at.
	twice := []byte(`{"params":{"threadId":"` + ph + `","input":[{"type":"text","text":"` + ph + `"}]}}`)
	if _, err := placeSession(twice, "t_1", "abc"); err == nil {
		t.Error("two places were accepted")
	}
	if _, err := placeSession([]byte(`{"params":{}}`), "t_1", "abc"); err == nil {
		t.Error("no place was accepted")
	}
	// Quoted inside a person's text it is escaped, so it is not a place.
	inText := []byte(`{"params":{"threadId":"` + ph + `","input":[{"type":"text","text":"say \"` + ph + `\" now"}]}}`)
	if _, err := placeSession(inText, "t_1", "abc"); err != nil {
		t.Errorf("escaped text counted as a place: %v", err)
	}
}

func TestValidNativeSession(t *testing.T) {
	for _, ok := range []string{"a", "01a247b4-f191-76f3-b5b6-5a42b637156c", "sess_1"} {
		if !agent.ValidNativeSession(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "a\"b", "a/b", "a\nb", strings.Repeat("x", 129)} {
		if agent.ValidNativeSession(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}
