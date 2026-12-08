package conductor

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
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
	// Projects map a project or area to the agent that owns it
	// ("papaya" -> "Papaya", "infra" -> "Henry"). Optional.
	Projects map[string]string `json:"projects,omitempty"`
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

// Entry limits, in characters. Too long is refused, never cut: the
// Conductor would not know what it lost.
const (
	maxEntryRunes = 1000
	maxAliasRunes = 100
)

// Encode checks l and returns what is stored: entries trimmed, empty ones
// dropped, at most MaxLedgerBytes.
func (l Ledger) Encode() (string, error) {
	clean := func(what string, in []string) ([]string, error) {
		out := []string{}
		for _, s := range in {
			s = strings.TrimSpace(s)
			if utf8.RuneCountInString(s) > maxEntryRunes {
				return nil, fmt.Errorf("one of the %s is over %d characters: shorten it", what, maxEntryRunes)
			}
			if s != "" {
				out = append(out, s)
			}
		}
		return out, nil
	}
	var err error
	if l.Intents, err = clean("intents", l.Intents); err != nil {
		return "", err
	}
	if l.Standing, err = clean("standing instructions", l.Standing); err != nil {
		return "", err
	}
	al := map[string]string{}
	for k, v := range l.Aliases {
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k == "" || v == "" {
			return "", errors.New("an alias needs both a name and the agent it means")
		}
		if utf8.RuneCountInString(k) > maxAliasRunes || utf8.RuneCountInString(v) > maxAliasRunes {
			return "", fmt.Errorf("an alias is over %d characters", maxAliasRunes)
		}
		al[k] = v
	}
	l.Aliases = al
	if len(l.Projects) > 0 {
		pr := map[string]string{}
		for k, v := range l.Projects {
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if k == "" || v == "" {
				return "", errors.New("a project entry needs both a project name and the agent that owns it")
			}
			if utf8.RuneCountInString(k) > maxAliasRunes || utf8.RuneCountInString(v) > maxAliasRunes {
				return "", fmt.Errorf("a project entry is over %d characters", maxAliasRunes)
			}
			pr[k] = v
		}
		l.Projects = pr
	} else {
		l.Projects = nil
	}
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
	if len(l.Projects) > 0 {
		sb.WriteString("Projects:\n")
		pkeys := make([]string, 0, len(l.Projects))
		for k := range l.Projects {
			pkeys = append(pkeys, k)
		}
		sort.Strings(pkeys)
		for _, k := range pkeys {
			fmt.Fprintf(&sb, "  - %q -> %q\n", k, l.Projects[k])
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}
