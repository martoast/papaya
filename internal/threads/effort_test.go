package threads

import "testing"

func TestValidEffortToken(t *testing.T) {
	for _, ok := range []string{"", "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra_high", "tier-2"} {
		if !validEffortToken(ok) {
			t.Errorf("validEffortToken(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"HIGH", "low high", "low\n", "-low", "1low", "a;rm -rf /", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"} {
		if validEffortToken(bad) {
			t.Errorf("validEffortToken(%q) = true, want false", bad)
		}
	}
}
