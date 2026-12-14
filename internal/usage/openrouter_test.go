package usage

import "testing"

func TestParseOpenRouterCredits(t *testing.T) {
	l, err := ParseOpenRouterCredits([]byte(`{"data":{"total_credits":20,"total_usage":5}}`), 1000)
	if err != nil || len(l.Windows) != 1 || l.Windows[0].UsedPercent != 25 || l.Windows[0].Label != "Credit ($15.00 of $20.00 left)" || l.External == nil {
		t.Fatalf("%+v %v", l, err)
	}
	l, err = ParseOpenRouterCredits([]byte(`{"data":{"total_credits":0,"total_usage":0}}`), 1000)
	if err != nil || len(l.Windows) != 0 || l.Unavailable == nil || l.Unavailable.Message != openRouterNoCredit {
		t.Fatalf("no credit: %+v %v", l, err)
	}
	if _, err := ParseOpenRouterCredits([]byte(`{"error":"x"}`), 1000); err == nil {
		t.Fatal("an answer without credits was read")
	}
}
