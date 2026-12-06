package conductor

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Ledger is the Conductor's own small, structured memory, kept by the hub
// (store: conductor_ledger), so it survives compaction and a fresh session
// (rotation): what it promised to do, what the person told it to always do,
// and the names the person uses for agents.
type Ledger struct {
	// Intents are open promises: "when Neon finishes the page, tell Henry".
	Intents []string `json:"intents"`
	// Standing are the person's standing instructions.
	Standing []string `json:"standing"`
	// Aliases map a spoken or short name to an agent's exact name
	// ("henry two" -> "Henry2").
	Aliases map[string]string `json:"aliases"`
}

// MaxLedgerBytes caps the stored ledger (its JSON).
const MaxLedgerBytes = 8 << 10

// ParseLedger reads a stored ledger; empty is an empty ledger.
func ParseLedger(body string) (Ledger, error) {
	var l Ledger
	if strings.TrimSpace(body) == "" {
		return l.norm(), nil
	}
	if err := json.Unmarshal([]byte(body), &l); err != nil {
		return Ledger{}, err
	}
	return l.norm(), nil
}

func (l Ledger) norm() Ledger {
	if l.Intents == nil {
		l.Intents = []string{}
	}
	if l.Standing == nil {
		l.Standing = []string{}
	}
	if l.Aliases == nil {
		l.Aliases = map[string]string{}
	}
	return l
}

// Encode checks l and returns what is stored: entries trimmed, empty ones
// dropped, at most MaxLedgerBytes.
func (l Ledger) Encode() (string, error) {
	clean := func(in []string) []string {
		out := []string{}
		for _, s := range in {
			if s = strings.TrimSpace(clip(s, 1000)); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	l.Intents, l.Standing = clean(l.Intents), clean(l.Standing)
	al := map[string]string{}
	for k, v := range l.Aliases {
		k, v = strings.TrimSpace(clip(k, 100)), strings.TrimSpace(clip(v, 100))
		if k == "" || v == "" {
			return "", errors.New("an alias needs both a name and the agent it means")
		}
		al[k] = v
	}
	l.Aliases = al
	b, err := json.Marshal(l.norm())
	if err != nil {
		return "", err
	}
	if len(b) > MaxLedgerBytes {
		return "", fmt.Errorf("the ledger is %d bytes; at most %d: drop finished intents first", len(b), MaxLedgerBytes)
	}
	return string(b), nil
}

// Text is the ledger as the Conductor reads it in a seed.
func (l Ledger) Text() string {
	l = l.norm()
	var sb strings.Builder
	list := func(title string, xs []string) {
		sb.WriteString(title + ":\n")
		if len(xs) == 0 {
			sb.WriteString("  (none)\n")
		}
		for _, x := range xs {
			sb.WriteString("  - " + x + "\n")
		}
	}
	list("Open intents", l.Intents)
	list("Standing instructions", l.Standing)
	sb.WriteString("Aliases:\n")
	if len(l.Aliases) == 0 {
		sb.WriteString("  (none)\n")
	}
	keys := make([]string, 0, len(l.Aliases))
	for k := range l.Aliases {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&sb, "  - %q means %q\n", k, l.Aliases[k])
	}
	return strings.TrimRight(sb.String(), "\n")
}
