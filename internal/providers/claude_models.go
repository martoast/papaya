package providers

import (
	"strconv"
	"strings"
)

type claudeCatalogEntry struct {
	ID            string
	Label         string
	IsDefault     bool
	Efforts       []string
	DefaultEffort string
	MinVersion    string
}

// claudeCatalog is the curated Claude Code model list gated by installed CLI
// version (Claude Code does not expose a model-list RPC). Aliases are kept.
var claudeCatalog = []claudeCatalogEntry{
	{
		ID: "opus", Label: "Opus", IsDefault: true,
		Efforts: []string{"low", "medium", "high", "max"}, DefaultEffort: "medium",
	},
	{
		ID: "sonnet", Label: "Sonnet",
		Efforts: []string{"low", "medium", "high", "max"}, DefaultEffort: "medium",
	},
	{
		ID: "haiku", Label: "Haiku",
		Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium",
	},
}

// ClaudeModels returns the curated Claude models supported by cliVersion
// (empty cliVersion includes all baseline aliases).
func ClaudeModels(cliVersion string) []Model {
	out := make([]Model, 0, len(claudeCatalog))
	for _, c := range claudeCatalog {
		if c.MinVersion != "" && cliVersion != "" && compareSemver(cliVersion, c.MinVersion) < 0 {
			continue
		}
		out = append(out, Model{
			ID:            c.ID,
			Label:         c.Label,
			IsDefault:     c.IsDefault,
			Efforts:       append([]string(nil), c.Efforts...),
			DefaultEffort: c.DefaultEffort,
		})
	}
	return out
}

func compareSemver(a, b string) int {
	pa := parseSemverParts(a)
	pb := parseSemverParts(b)
	for i := 0; i < 3; i++ {
		if pa[i] < pb[i] {
			return -1
		}
		if pa[i] > pb[i] {
			return 1
		}
	}
	return 0
}

func parseSemverParts(v string) [3]int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	var out [3]int
	for i := 0; i < len(parts) && i < 3; i++ {
		out[i], _ = strconv.Atoi(parts[i])
	}
	return out
}
