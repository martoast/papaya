package providers

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

func TestClaudeModelsCuratedOnProbe(t *testing.T) {
	p := FromProbe("hp", runner.ProbeResult{
		Driver:  runner.DriverClaude,
		State:   runner.ProbeReady,
		Version: "2.1.334",
	}, 1000)
	if len(p.Models) < 3 {
		t.Fatalf("expected curated Claude models, got %+v", p.Models)
	}
	if p.Models[0].ID != "opus" || len(p.Models[0].Efforts) == 0 {
		t.Fatalf("unexpected first Claude model: %+v", p.Models[0])
	}
}

func TestDiscovererCacheRetainAndPersist(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "providers.json")
	failNext := false
	var changes [][]Provider

	d := NewDiscoverer(DiscovererConfig{
		CachePath: cachePath,
		Machines:  func() []string { return []string{"hp"} },
		Drivers:   func() []string { return []string{runner.DriverCodex, runner.DriverGemini} },
		Probe: func(_ context.Context, m, drv string) (runner.ProbeResult, error) {
			if failNext {
				return runner.ProbeResult{}, errors.New("ssh offline")
			}
			return runner.ProbeResult{
				Driver: drv,
				State:  runner.ProbeReady,
				Models: []runner.ProbeModel{{ID: drv + "-m1", Label: drv + " M1", Efforts: []string{"low", "high"}, DefaultEffort: "low"}},
			}, nil
		},
		Now:      func() time.Time { return time.Unix(1700000000, 0) },
		OnChange: func(all []Provider) { changes = append(changes, all) },
	})

	d.ProbeOnce(context.Background(), false)
	if len(changes) != 1 || len(changes[0]) != 2 {
		t.Fatalf("expected 1 change with 2 providers, got %+v", changes)
	}

	// Failure keeps the last good models and marks stale.
	failNext = true
	d.ProbeOnce(context.Background(), false)
	got, ok := d.Cache().Get("hp", runner.DriverGemini)
	if !ok || !got.Stale || len(got.Models) != 1 || got.Models[0].ID != "gemini-m1" {
		t.Fatalf("expected stale retained gemini models, got %+v", got)
	}

	// New cache loads persisted snapshot from disk.
	c2 := NewCache()
	if err := c2.LoadFile(cachePath); err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if len(c2.All()) != 2 {
		t.Fatalf("expected 2 persisted providers, got %+v", c2.All())
	}
}
