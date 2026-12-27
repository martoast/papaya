package providers

import "testing"

func TestClaudeModels56GatedAndDefault(t *testing.T) {
	ids := func(ms []Model) (out []string, def string) {
		for _, m := range ms {
			out = append(out, m.ID)
			if m.IsDefault {
				if def != "" {
					t.Fatalf("two defaults: %s and %s", def, m.ID)
				}
				def = m.ID
			}
		}
		return
	}
	got, def := ids(ClaudeModels("2.1.354"))
	if len(got) != 6 || got[0] != "claude-opus-5-6" || got[1] != "claude-sonnet-5-6" || got[2] != "claude-fable-5-2" || def != "claude-opus-5-6" {
		t.Errorf("2.1.354: %v default %s", got, def)
	}
	for _, v := range []string{"2.1.339", ""} {
		got, def = ids(ClaudeModels(v))
		if len(got) != 3 || got[0] != "opus" || def != "opus" {
			t.Errorf("%q: %v default %s", v, got, def)
		}
	}
}
