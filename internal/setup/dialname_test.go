package setup

import (
	"path/filepath"
	"testing"
)

func TestDialName(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Update(func(s *Settings) {
		s.Machines = []Machine{
			{Name: "alexs-mac-mini", FQDN: "alexs-mac-mini.tail61505e.ts.net", User: "alex"},
			{Name: "ariosto.tailf67c81.ts.net", FQDN: "ariosto.tailf67c81.ts.net", User: "ariosto"},
			{Name: "twin.a.ts.net"},
			{Name: "twin.b.ts.net"},
		}
	}); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		"ariosto":                   "ariosto.tailf67c81.ts.net", // shared in: its full name
		"ARIOSTO":                   "ariosto.tailf67c81.ts.net",
		"alexs-mac-mini":            "alexs-mac-mini",            // configured by this name: as given
		"ariosto.tailf67c81.ts.net": "ariosto.tailf67c81.ts.net", // a full name: as given
		"twin":                      "twin",                      // two machines: ambiguous, as given
		"elsewhere":                 "elsewhere",
		"":                          "",
	} {
		if got := st.DialName(in); got != want {
			t.Errorf("DialName(%q) = %q, want %q", in, got, want)
		}
	}
}
