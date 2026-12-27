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
	// Opus and Sonnet 5.6 (2026-12-21): the aliases still name 5.5 in Claude
	// Code 2.1.354, so the new models are listed by their ids; Opus 5.6 is
	// the default where the CLI knows it (Alex: "now there is 5.6").
	{
		ID: "claude-opus-5-6", Label: "Opus 5.6", IsDefault: true, MinVersion: "2.1.354",
		Efforts: []string{"low", "medium", "high", "max"}, DefaultEffort: "medium",
	},
	{
		ID: "claude-sonnet-5-6", Label: "Sonnet 5.6", MinVersion: "2.1.354",
		Efforts: []string{"low", "medium", "high", "max"}, DefaultEffort: "medium",
	},
	// Fable 5.2 (2026-12-27): never the default; the person picks it.
	{
		ID: "claude-fable-5-2", Label: "Fable 5.2", MinVersion: "2.1.354",
		Efforts: []string{"low", "medium", "high", "max"}, DefaultEffort: "medium",
	},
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
	haveDefault := false
	for _, c := range claudeCatalog {
		// A model newer than the CLI is left out; so is one gated by a
		// version when the version is not known.
		if c.MinVersion != "" && (cliVersion == "" || compareSemver(cliVersion, c.MinVersion) < 0) {
			continue
		}
		def := c.IsDefault && !haveDefault
		haveDefault = haveDefault || def
		out = append(out, Model{
			ID:            c.ID,
			Label:         c.Label,
			IsDefault:     def,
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
