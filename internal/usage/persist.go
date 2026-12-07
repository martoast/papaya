package usage

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Persistence: the readings and the poller's own state (when each account
// was last read, its backoff, a refusal's 6-hour pause) are kept in one
// small private file, so a hub restart neither blanks the bars nor asks
// the providers again at once (Anthropic answers frequent readers 429).

// fileVersion is the file's format.
const fileVersion = 1

type pollState struct {
	Last         int64 `json:"last,omitempty"`         // unix ms of the last reading started
	BackoffUntil int64 `json:"backoffUntil,omitempty"` // unix ms
	BackoffStep  int64 `json:"backoffStep,omitempty"`  // ms
	RefusedAt    int64 `json:"refusedAt,omitempty"`    // unix ms (stream-only / unsupported client)
}

type fileState struct {
	Version int                  `json:"version"`
	Limits  map[string]Limits    `json:"limits"`
	Poll    map[string]pollState `json:"poll"`
}

// Restore fills the store with readings kept from before (no onChange).
func (s *Store) Restore(m map[string]Limits) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, l := range m {
		s.m[k] = l.clone()
	}
}

// pollSnapshot is the poller's state for the file.
func (p *Poller) pollSnapshot() map[string]pollState {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]pollState{}
	get := func(k string) pollState { return out[k] }
	for k, t := range p.last {
		st := get(k)
		st.Last = t.UnixMilli()
		out[k] = st
	}
	for k, b := range p.backoff {
		st := get(k)
		st.BackoffUntil, st.BackoffStep = b.until.UnixMilli(), b.step.Milliseconds()
		out[k] = st
	}
	for k, t := range p.streamOnly {
		st := get(k)
		st.RefusedAt = t.UnixMilli()
		out[k] = st
	}
	return out
}

// restorePoll takes the poller's state from before a restart. An account
// read less than one interval ago is not read again until that interval
// has passed.
func (p *Poller) restorePoll(m map[string]pollState) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil {
		p.last, p.busy = map[string]time.Time{}, map[string]bool{}
	}
	if p.backoff == nil {
		p.backoff = map[string]backoffState{}
	}
	if p.streamOnly == nil {
		p.streamOnly = map[string]time.Time{}
	}
	if p.skipUntil == nil {
		p.skipUntil = map[string]time.Time{}
	}
	for k, st := range m {
		if st.Last > 0 {
			last := time.UnixMilli(st.Last)
			p.last[k] = last
			p.skipUntil[k] = last.Add(p.every())
		}
		if st.BackoffUntil > 0 {
			p.backoff[k] = backoffState{until: time.UnixMilli(st.BackoffUntil), step: time.Duration(st.BackoffStep) * time.Millisecond}
		}
		if st.RefusedAt > 0 {
			p.streamOnly[k] = time.UnixMilli(st.RefusedAt)
		}
	}
}

// Persist keeps a Store and its Poller in a file.
type Persist struct {
	Path   string
	Store  *Store
	Poller *Poller // may be nil

	mu      sync.Mutex
	pending bool
}

// Load restores what the file holds (a missing or unreadable file is an
// empty start).
func (pp *Persist) Load() error {
	raw, err := os.ReadFile(pp.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var f fileState
	if json.Unmarshal(raw, &f) != nil || f.Version != fileVersion {
		return nil
	}
	pp.Store.Restore(f.Limits)
	if pp.Poller != nil {
		pp.Poller.restorePoll(f.Poll)
	}
	return nil
}

// Changed schedules a save (gathering a burst of changes into one write).
func (pp *Persist) Changed() {
	pp.mu.Lock()
	if pp.pending {
		pp.mu.Unlock()
		return
	}
	pp.pending = true
	pp.mu.Unlock()
	time.AfterFunc(2*time.Second, func() {
		pp.mu.Lock()
		pp.pending = false
		pp.mu.Unlock()
		_ = pp.Save()
	})
}

// Save writes the file now: private, replaced whole (written aside, then
// renamed).
func (pp *Persist) Save() error {
	f := fileState{Version: fileVersion, Limits: pp.Store.All()}
	if pp.Poller != nil {
		f.Poll = pp.Poller.pollSnapshot()
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	dir := filepath.Dir(pp.Path)
	tmp, err := os.CreateTemp(dir, ".usage-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), pp.Path)
}
