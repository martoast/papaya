package providers

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

const (
	DefaultRefreshInterval = 5 * time.Minute
	DefaultFailureRetry    = 30 * time.Second
	DefaultPickerCooldown  = 10 * time.Second
)

// LoadFile restores cached provider snapshots from path (best-effort: a missing
// or corrupt file leaves the cache empty). Loaded entries are marked answered
// so the picker is populated immediately at boot.
func (c *Cache) LoadFile(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var list []Provider
	if err := json.Unmarshal(raw, &list); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[key]entry{}
	}
	for _, p := range list {
		if p.Machine == "" || p.Driver == "" {
			continue
		}
		k := key{p.Machine, p.Driver}
		c.m[k] = entry{
			p:        p.clone(),
			answered: p.State != StateUnreachable,
			triedAt:  p.CheckedAt,
		}
	}
	return nil
}

// SaveFile atomically persists the current cache to path (mode 0600).
func (c *Cache) SaveFile(path string) error {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(c.All())
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".providers-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// HasStale reports whether any cached entry is currently stale/failed.
func (c *Cache) HasStale() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.m {
		if e.p.Stale {
			return true
		}
	}
	return false
}

// DiscovererConfig configures the hub's background provider discovery loop.
type DiscovererConfig struct {
	Cache           *Cache
	CachePath       string
	Machines        func() []string
	Drivers         func() []string
	Probe           func(ctx context.Context, machine, driver string) (runner.ProbeResult, error)
	Now             func() time.Time
	RefreshInterval time.Duration
	FailureRetry    time.Duration
	PickerCooldown  time.Duration
	OnChange        func([]Provider)
}

// Discoverer periodically probes configured machines for their installed CLIs
// and models, retains the last good snapshot across failures, persists to disk,
// and notifies listeners on change.
type Discoverer struct {
	cfg      DiscovererConfig
	cache    *Cache
	kickCh   chan struct{}
	mu       sync.Mutex
	lastPick time.Time
	lastSnap []Provider
	cancel   context.CancelFunc
	done     chan struct{}
}

// NewDiscoverer constructs a Discoverer and loads any existing disk cache.
func NewDiscoverer(cfg DiscovererConfig) *Discoverer {
	if cfg.Cache == nil {
		cfg.Cache = NewCache()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.RefreshInterval <= 0 {
		cfg.RefreshInterval = DefaultRefreshInterval
	}
	if cfg.FailureRetry <= 0 {
		cfg.FailureRetry = DefaultFailureRetry
	}
	if cfg.PickerCooldown <= 0 {
		cfg.PickerCooldown = DefaultPickerCooldown
	}
	if cfg.CachePath != "" {
		_ = cfg.Cache.LoadFile(cfg.CachePath)
	}
	return &Discoverer{
		cfg:    cfg,
		cache:  cfg.Cache,
		kickCh: make(chan struct{}, 1),
	}
}

// Cache returns the underlying provider cache.
func (d *Discoverer) Cache() *Cache { return d.cache }

// Snapshot returns the current list of all known machine/driver providers.
func (d *Discoverer) Snapshot() []Provider { return d.cache.All() }

// Start runs the background discovery loop until ctx is cancelled or Stop is called.
func (d *Discoverer) Start(ctx context.Context) {
	runCtx, cancel := context.WithCancel(ctx)
	d.mu.Lock()
	d.cancel = cancel
	d.done = make(chan struct{})
	d.lastSnap = d.cache.All()
	d.mu.Unlock()

	go func() {
		defer close(d.done)
		d.ProbeOnce(runCtx, false)

		refreshTick := time.NewTicker(d.cfg.RefreshInterval)
		retryTick := time.NewTicker(d.cfg.FailureRetry)
		defer refreshTick.Stop()
		defer retryTick.Stop()

		for {
			select {
			case <-runCtx.Done():
				return
			case <-refreshTick.C:
				d.ProbeOnce(runCtx, false)
			case <-retryTick.C:
				if d.cache.HasStale() {
					d.ProbeOnce(runCtx, true)
				}
			case <-d.kickCh:
				d.ProbeOnce(runCtx, false)
			}
		}
	}()
}

// Stop ends the background discovery loop and waits for it to exit.
func (d *Discoverer) Stop() {
	d.mu.Lock()
	cancel, done := d.cancel, d.done
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// Kick triggers an immediate non-blocking probe pass (e.g. on machine connect).
func (d *Discoverer) Kick() {
	select {
	case d.kickCh <- struct{}{}:
	default:
	}
}

// RequestRefresh is called when the user opens the model picker; debounced by
// PickerCooldown so repeated opens do not flood SSH.
func (d *Discoverer) RequestRefresh() {
	now := d.cfg.Now()
	d.mu.Lock()
	if !d.lastPick.IsZero() && now.Sub(d.lastPick) < d.cfg.PickerCooldown {
		d.mu.Unlock()
		return
	}
	d.lastPick = now
	d.mu.Unlock()
	d.Kick()
}

// ProbeOnce probes all configured machines and drivers (or only stale entries
// when staleOnly is true), updates the cache, persists to disk, and calls
// OnChange if the snapshot changed.
func (d *Discoverer) ProbeOnce(ctx context.Context, staleOnly bool) {
	if d.cfg.Probe == nil || d.cfg.Machines == nil || d.cfg.Drivers == nil {
		return
	}
	machines := d.cfg.Machines()
	drivers := d.cfg.Drivers()
	for _, m := range machines {
		for _, drv := range drivers {
			if ctx.Err() != nil {
				return
			}
			if staleOnly {
				if p, ok := d.cache.Get(m, drv); ok && !p.Stale {
					continue
				}
			}
			now := d.cfg.Now().UnixMilli()
			res, err := d.cfg.Probe(ctx, m, drv)
			if err != nil {
				d.cache.Fail(m, drv, now, err.Error())
			} else {
				d.cache.Put(FromProbe(m, res, now))
			}
		}
	}
	snap := d.cache.All()
	d.mu.Lock()
	changed := !reflect.DeepEqual(d.lastSnap, snap)
	if changed {
		d.lastSnap = snap
	}
	d.mu.Unlock()
	if changed {
		if d.cfg.CachePath != "" {
			_ = d.cache.SaveFile(d.cfg.CachePath)
		}
		if d.cfg.OnChange != nil {
			d.cfg.OnChange(snap)
		}
	}
}
