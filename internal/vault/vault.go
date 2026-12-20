// Package vault holds the sign-ins the hub keeps for agent CLIs, once, for
// every machine (docs/chat/19-providers.md, 19.13).
//
// Rules this package keeps, so its callers cannot break them by accident:
//
//   - One file, accounts.json, mode 0600 in a 0700 directory, written whole
//     (temp file, fsync, rename). Nothing else reads it.
//   - A secret leaves only through Issue and Refresh, for one (account,
//     machine, thread, process), and only when the account is granted to
//     that machine. An account with no machines is usable nowhere.
//   - A refresh token never leaves this package: only a Refresher is given
//     it. Credential does not marshal to JSON and prints as "[secret]": it
//     cannot land in a frame, a log line or an error by way of %v.
//   - One refresher per account at a time. The intent to rotate is on disk
//     before the provider is asked, and the new refresh token is on disk
//     before anyone is handed the new access token. A rotation whose outcome
//     is not known leaves the account needing a new sign-in: fail closed.
//   - Every question is audited with who asked, for what and the outcome,
//     never with secret material.
package vault

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
)

// Kinds of account.
const (
	KindSubscription = "subscription" // rotating tokens (ChatGPT sign-in)
	KindAPIKey       = "api_key"      // one static secret
)

// States of an account.
const (
	StateOK          = "ok"
	StateRotating    = "rotating"      // a refresh was started and not finished
	StateNeedsSignIn = "needs_sign_in" // the stored sign-in can no longer be used
)

var (
	ErrNotFound    = errors.New("vault: no such account")
	ErrNotGranted  = errors.New("vault: the account is not granted to that machine")
	ErrNeedsSignIn = errors.New("vault: the account needs a new sign-in")
	ErrNotIssued   = errors.New("vault: nothing was issued to that process for that account")
	ErrInvalid     = errors.New("vault: invalid")
	ErrInUse       = errors.New("vault: another process holds the vault")
	ErrUnsafeFile  = errors.New("vault: the accounts file or its directory is readable by others")
)

// Credential is secret material. It is handed to exactly one agent process.
type Credential struct {
	APIKey      string // KindAPIKey
	AccessToken string // KindSubscription: short-lived, the only part a machine sees
	AccountID   string // the provider's own account id, sent with the access token
	Plan        string
	ExpiresAt   int64 // unix ms of the access token; 0 when unknown
}

// MarshalJSON refuses: a credential never goes into a frame or a stored row.
func (Credential) MarshalJSON() ([]byte, error) {
	return nil, errors.New("vault: a credential is never marshalled")
}

func (Credential) String() string   { return "[secret]" }
func (Credential) GoString() string { return "[secret]" }

// Info is what may be shown about an account: no secret.
type Info struct {
	ID string `json:"id"`
	// Owner is the person who added it and pays for it (Alex, 2026-12-19:
	// teammates bring their own accounts); "" for the hub's own accounts,
	// which are its admins'.
	Owner    string `json:"owner,omitempty"`
	Driver   string `json:"driver"`
	Kind     string `json:"kind"`
	Label    string `json:"label"`
	Identity string `json:"identity,omitempty"` // already masked by the caller
	Plan     string `json:"plan,omitempty"`
	// Gateway names the Anthropic-compatible service a Claude account's key
	// is for ("openrouter"): its chats run Claude Code against that service
	// and its models. "" for an Anthropic account.
	Gateway string `json:"gateway,omitempty"`
	State   string `json:"state"`
	// AllMachines: every machine of the team may use it (the default, Alex
	// 2026-12-05: "all machines in the team have access to the accounts by
	// default"), except those in Excluded. Otherwise only Machines.
	AllMachines bool     `json:"allMachines"`
	Excluded    []string `json:"excluded"`
	Machines    []string `json:"machines"`
	AddedAt     int64    `json:"addedAt"`
	RotatedAt   int64    `json:"rotatedAt,omitempty"`
	UsedAt      int64    `json:"usedAt,omitempty"`
}

// NewAccount is an enrollment.
type NewAccount struct {
	// Owner: the person it is theirs (Info.Owner); "" for the hub's own.
	Owner                               string
	Driver, Kind, Label, Identity, Plan string
	Gateway                             string // Info.Gateway
	// For KindAPIKey: APIKey. For KindSubscription: RefreshToken, and the
	// access token it came with (AccessToken, AccountID, ExpiresAt).
	APIKey, RefreshToken, AccessToken, AccountID string
	ExpiresAt                                    int64
	// ClientID is the provider's registration this sign-in belongs to: a
	// refresh must name it. Not a secret.
	ClientID string
	// OnlyGranted keeps the account to the machines granted it (none at
	// first), instead of every machine of the team.
	OnlyGranted bool
}

// Holder names the one process a credential is for.
type Holder struct {
	Account, Machine, Thread, Proc string
}

// Event is one audited question. It never carries secret material.
type Event struct {
	At      int64
	Action  string // enroll, remove, grant, revoke, issue, refresh, release
	Account string
	Machine string
	Thread  string
	Proc    string
	By      string // who asked: a login, or "hub"
	OK      bool
	Why     string
}

// Outcome of asking the provider to rotate.
type Outcome int

const (
	// NotRotated: the provider was certainly not given the refresh token, or
	// answered that it did nothing with it (for instance no connection).
	// The stored sign-in is still good.
	NotRotated Outcome = iota
	// Rotated: the provider answered with new tokens.
	Rotated
	// Rejected: the provider refused the refresh token. A new sign-in is
	// needed.
	Rejected
	// Unknown: the request may have reached the provider and its answer was
	// not read. The old refresh token may be spent: a new sign-in is needed.
	Unknown
)

// Rotation is what a Refresher returns.
type Rotation struct {
	Outcome      Outcome
	RefreshToken string // Rotated: the new one ("" keeps the old: not rotated by this provider)
	AccessToken  string
	AccountID    string
	Plan         string
	ExpiresAt    int64
}

// Stored is what a Refresher is given: the only way a refresh token leaves
// this package.
type Stored struct {
	ClientID     string
	RefreshToken string
}

func (Stored) String() string   { return "[secret]" }
func (Stored) GoString() string { return "[secret]" }

// Refresher asks the provider for new tokens with the stored refresh token.
// It is called with the account's lock held and must not call the vault.
type Refresher func(ctx context.Context, st Stored) (Rotation, error)

type record struct {
	ID           string   `json:"id"`
	Owner        string   `json:"owner,omitempty"`
	Driver       string   `json:"driver"`
	Kind         string   `json:"kind"`
	Label        string   `json:"label"`
	Identity     string   `json:"identity,omitempty"`
	Plan         string   `json:"plan,omitempty"`
	Gateway      string   `json:"gateway,omitempty"`
	State        string   `json:"state"`
	AllMachines  bool     `json:"allMachines,omitempty"`
	Excluded     []string `json:"excluded,omitempty"`
	Machines     []string `json:"machines"`
	AddedAt      int64    `json:"addedAt"`
	RotatedAt    int64    `json:"rotatedAt,omitempty"`
	UsedAt       int64    `json:"usedAt,omitempty"`
	APIKey       string   `json:"apiKey,omitempty"`
	RefreshToken string   `json:"refreshToken,omitempty"`
	AccessToken  string   `json:"accessToken,omitempty"`
	AccountID    string   `json:"accountId,omitempty"`
	ExpiresAt    int64    `json:"expiresAt,omitempty"`
	ClientID     string   `json:"clientId,omitempty"`
}

type file struct {
	Version  int      `json:"version"`
	Accounts []record `json:"accounts"`
}

// Vault is the hub's store of sign-ins.
type Vault struct {
	path  string
	lock  *os.File
	now   func() int64
	audit func(Event)

	mu     sync.Mutex
	recs   map[string]*record
	issued map[Holder]bool
	locks  map[string]*sync.Mutex // one refresher per account
}

// Options of Open.
type Options struct {
	Now   func() int64 // unix ms
	Audit func(Event)  // may be nil
}

// Open reads dir/accounts.json, creating dir (0700) when it is missing. It
// refuses a directory or file that anyone but its owner can read. An account
// found mid-rotation (the hub stopped between asking the provider and
// storing the answer) comes back needing a new sign-in.
func Open(dir string, o Options) (*Vault, error) {
	if o.Now == nil {
		return nil, fmt.Errorf("%w: no clock", ErrInvalid)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := ownerOnly(dir); err != nil {
		return nil, err
	}
	// One broker: the whole read, refresh and write sequence belongs to the
	// process that holds this lock, for as long as it lives. A second hub on
	// the same vault is refused rather than left to spend a refresh token
	// the first one is using.
	lock, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("%w: %v", ErrInUse, err)
	}
	v := &Vault{
		lock: lock,
		path: filepath.Join(dir, "accounts.json"), now: o.Now, audit: o.Audit,
		recs: map[string]*record{}, issued: map[Holder]bool{}, locks: map[string]*sync.Mutex{},
	}
	if err := v.load(); err != nil {
		v.Close()
		return nil, err
	}
	return v, nil
}

// Close gives the vault up, so another process may open it.
func (v *Vault) Close() error { return v.lock.Close() }

func (v *Vault) load() error {
	if err := ownerOnly(v.path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	data, err := os.ReadFile(v.path)
	if err != nil {
		return err
	}
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		return fmt.Errorf("vault: accounts.json is not readable: %w", err)
	}
	if f.Version != 1 {
		return fmt.Errorf("vault: accounts.json has version %d, this hub reads 1", f.Version)
	}
	interrupted := false
	for i := range f.Accounts {
		r := f.Accounts[i]
		if r.ID == "" || v.recs[r.ID] != nil {
			return fmt.Errorf("vault: accounts.json has an empty or repeated id")
		}
		if r.State == StateRotating {
			r.State, r.AccessToken, r.ExpiresAt = StateNeedsSignIn, "", 0
			interrupted = true
		}
		v.recs[r.ID] = &r
	}
	if interrupted {
		if err := v.saveLocked(); err != nil {
			return err
		}
	}
	return nil
}

// ownerOnly refuses a path that is a symlink, that another user owns, or
// that anyone but its owner can reach.
func ownerOnly(p string) error {
	st, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a symlink", ErrUnsafeFile, p)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: %s has mode %04o", ErrUnsafeFile, p, st.Mode().Perm())
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("%w: %s belongs to uid %d, not to this hub", ErrUnsafeFile, p, sys.Uid)
	}
	return nil
}

// saveLocked writes the file whole. v.mu is held.
func (v *Vault) saveLocked() error {
	f := file{Version: 1}
	for _, r := range v.recs {
		f.Accounts = append(f.Accounts, *r)
	}
	sort.Slice(f.Accounts, func(i, j int) bool { return f.Accounts[i].ID < f.Accounts[j].ID })
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(v.path), ".accounts-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), v.path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(v.path)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

func (v *Vault) note(e Event) {
	if v.audit != nil {
		e.At = v.now()
		v.audit(e)
	}
}

func info(r *record) Info {
	return Info{
		ID: r.ID, Owner: r.Owner, Driver: r.Driver, Kind: r.Kind, Label: r.Label, Identity: r.Identity, Plan: r.Plan, Gateway: r.Gateway,
		State: r.State, AllMachines: r.AllMachines, Excluded: append([]string{}, r.Excluded...),
		Machines: append([]string{}, r.Machines...), AddedAt: r.AddedAt, RotatedAt: r.RotatedAt, UsedAt: r.UsedAt,
	}
}

// allowed reports whether the account may be used on the machine.
func (r *record) allowed(machine string) bool {
	if r.AllMachines {
		return !slices.Contains(r.Excluded, machine)
	}
	return slices.Contains(r.Machines, machine)
}

// Allowed reports whether the account may be used on the machine.
func (in Info) Allowed(machine string) bool {
	if in.AllMachines {
		return !slices.Contains(in.Excluded, machine)
	}
	return slices.Contains(in.Machines, machine)
}

// List returns every account, without secrets, by id.
func (v *Vault) List() []Info {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := make([]Info, 0, len(v.recs))
	for _, r := range v.recs {
		out = append(out, info(r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// For returns the accounts of a driver that may be used on a machine.
func (v *Vault) For(driver, machine string) []Info {
	var out []Info
	for _, in := range v.List() {
		if in.Driver == driver && in.Allowed(machine) {
			out = append(out, in)
		}
	}
	// A stable order, by label: the picker lists them so, and the first
	// usable one is the default account of its agent ("Claude 1" before
	// "Claude 2").
	sort.SliceStable(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i].Label), strings.ToLower(out[j].Label)
		if li != lj {
			return li < lj
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Enroll stores a new account, usable on every machine of the team until one
// is excluded (SetGrant).
func (v *Vault) Enroll(by string, a NewAccount) (Info, error) {
	ok := a.Driver != "" && a.Label != "" &&
		((a.Kind == KindAPIKey && a.APIKey != "" && a.RefreshToken == "") ||
			(a.Kind == KindSubscription && a.RefreshToken != "" && a.APIKey == ""))
	if !ok {
		v.note(Event{Action: "enroll", By: by, Why: "invalid"})
		return Info{}, fmt.Errorf("%w: an account needs a driver, a label and the secret of its kind", ErrInvalid)
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return Info{}, err
	}
	r := &record{
		ID: "acct_" + hex.EncodeToString(b[:]), Owner: a.Owner, Driver: a.Driver, Kind: a.Kind, Label: a.Label, Identity: a.Identity,
		Plan: a.Plan, Gateway: a.Gateway, State: StateOK, AllMachines: !a.OnlyGranted, Machines: []string{}, AddedAt: v.now(),
		APIKey: a.APIKey, RefreshToken: a.RefreshToken, AccessToken: a.AccessToken, AccountID: a.AccountID, ExpiresAt: a.ExpiresAt, ClientID: a.ClientID,
	}
	v.mu.Lock()
	v.recs[r.ID] = r
	err := v.saveLocked()
	if err != nil {
		delete(v.recs, r.ID)
	}
	out := info(r)
	v.mu.Unlock()
	v.note(Event{Action: "enroll", Account: r.ID, By: by, OK: err == nil, Why: errText(err)})
	if err != nil {
		return Info{}, err
	}
	return out, nil
}

// Remove deletes an account and returns the holders it was issued to, so the
// caller can stop their processes. Nothing more is issued or refreshed for
// it from the moment Remove returns.
func (v *Vault) Remove(by, id string) ([]Holder, error) {
	v.mu.Lock()
	r := v.recs[id]
	if r == nil {
		v.mu.Unlock()
		v.note(Event{Action: "remove", Account: id, By: by, Why: "not found"})
		return nil, ErrNotFound
	}
	delete(v.recs, id)
	err := v.saveLocked()
	if err != nil {
		v.recs[id] = r
		v.mu.Unlock()
		v.note(Event{Action: "remove", Account: id, By: by, Why: err.Error()})
		return nil, err
	}
	held := v.dropLocked(func(h Holder) bool { return h.Account == id })
	v.mu.Unlock()
	v.note(Event{Action: "remove", Account: id, By: by, OK: true})
	return held, nil
}

// Rename changes an enrolled account's display label.
func (v *Vault) Rename(by, id, label string) (Info, error) {
	if label == "" {
		return Info{}, fmt.Errorf("%w: label is required", ErrInvalid)
	}
	v.mu.Lock()
	r := v.recs[id]
	if r == nil {
		v.mu.Unlock()
		v.note(Event{Action: "rename", Account: id, By: by, Why: "not found"})
		return Info{}, ErrNotFound
	}
	before := r.Label
	r.Label = label
	err := v.saveLocked()
	if err != nil {
		r.Label = before
		v.mu.Unlock()
		v.note(Event{Action: "rename", Account: id, By: by, Why: err.Error()})
		return Info{}, err
	}
	out := info(r)
	v.mu.Unlock()
	v.note(Event{Action: "rename", Account: id, By: by, OK: true})
	return out, nil
}

// SetGrant grants an account to a machine, or takes the grant away. Taking
// it away returns the holders on that machine.
func (v *Vault) SetGrant(by, id, machine string, granted bool) ([]Holder, error) {
	action := map[bool]string{true: "grant", false: "revoke"}[granted]
	if machine == "" {
		return nil, fmt.Errorf("%w: no machine", ErrInvalid)
	}
	v.mu.Lock()
	r := v.recs[id]
	if r == nil {
		v.mu.Unlock()
		v.note(Event{Action: action, Account: id, Machine: machine, By: by, Why: "not found"})
		return nil, ErrNotFound
	}
	before, beforeEx := append([]string{}, r.Machines...), append([]string{}, r.Excluded...)
	set := func(list []string, on bool) []string {
		has := slices.Contains(list, machine)
		switch {
		case on && !has:
			list = append(list, machine)
			sort.Strings(list)
		case !on && has:
			list = slices.DeleteFunc(list, func(m string) bool { return m == machine })
		}
		return list
	}
	if r.AllMachines {
		r.Excluded = set(r.Excluded, !granted)
	} else {
		r.Machines = set(r.Machines, granted)
	}
	err := v.saveLocked()
	var held []Holder
	if err != nil {
		r.Machines, r.Excluded = before, beforeEx
	} else if !granted {
		held = v.dropLocked(func(h Holder) bool { return h.Account == id && h.Machine == machine })
	}
	v.mu.Unlock()
	v.note(Event{Action: action, Account: id, Machine: machine, By: by, OK: err == nil, Why: errText(err)})
	return held, err
}

func (v *Vault) dropLocked(match func(Holder) bool) []Holder {
	var out []Holder
	for h := range v.issued {
		if match(h) {
			out = append(out, h)
			delete(v.issued, h)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Proc < out[j].Proc })
	return out
}

func (v *Vault) usableLocked(h Holder) (*record, error) {
	r := v.recs[h.Account]
	switch {
	case h.Account == "" || h.Machine == "" || h.Thread == "" || h.Proc == "":
		return nil, fmt.Errorf("%w: a holder names an account, a machine, a thread and a process", ErrInvalid)
	case r == nil:
		return nil, ErrNotFound
	case !r.allowed(h.Machine):
		return nil, ErrNotGranted
	case r.State == StateNeedsSignIn:
		return nil, ErrNeedsSignIn
	}
	return r, nil
}

func credential(r *record) Credential {
	return Credential{APIKey: r.APIKey, AccessToken: r.AccessToken, AccountID: r.AccountID, Plan: r.Plan, ExpiresAt: r.ExpiresAt}
}

// Issue hands the account's credential to one process, and remembers that
// it did: only that process may ask for a refresh. For a subscription whose
// access token is missing or expires within margin ms, it is refreshed
// first (see Refresh).
func (v *Vault) Issue(ctx context.Context, h Holder, marginMs int64, refresh Refresher) (Credential, error) {
	v.mu.Lock()
	_, err := v.usableLocked(h)
	if err == nil {
		v.issued[h] = true
	}
	v.mu.Unlock()
	if err != nil {
		v.note(Event{Action: "issue", Account: h.Account, Machine: h.Machine, Thread: h.Thread, Proc: h.Proc, By: "hub", Why: err.Error()})
		return Credential{}, err
	}
	c, err := v.current(ctx, h, marginMs, refresh, "issue")
	if err != nil {
		v.Release(h)
	}
	return c, err
}

// Refresh answers a process's request for a current access token. It is
// answered only for a holder Issue was called for, whose account is still
// granted to its machine. A token good for more than margin ms is returned
// as it is: a process cannot make the hub rotate at will.
func (v *Vault) Refresh(ctx context.Context, h Holder, marginMs int64, refresh Refresher) (Credential, error) {
	v.mu.Lock()
	ok := v.issued[h]
	v.mu.Unlock()
	if !ok {
		v.note(Event{Action: "refresh", Account: h.Account, Machine: h.Machine, Thread: h.Thread, Proc: h.Proc, By: "hub", Why: ErrNotIssued.Error()})
		return Credential{}, ErrNotIssued
	}
	return v.current(ctx, h, marginMs, refresh, "refresh")
}

// ErrStale: a subscription's access token is stale; only a running agent's
// hand-over rotates it (UsageCredential never does).
var ErrStale = errors.New("vault: the access token is stale until an agent next uses the account")

// UsageCredential is an account's current token for the hub's own reading of
// the account's usage limits (internal/usage). It is never handed to a
// machine and never rotates a sign-in: a subscription whose access token is
// stale gives ErrStale, so a poll can never spend a refresh token.
func (v *Vault) UsageCredential(id string) (Credential, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	r := v.recs[id]
	switch {
	case r == nil:
		return Credential{}, ErrNotFound
	case r.State != StateOK:
		return Credential{}, ErrNeedsSignIn
	case r.Kind == KindSubscription && (r.AccessToken == "" || (r.ExpiresAt != 0 && r.ExpiresAt-v.now() < 60_000)):
		return Credential{}, ErrStale
	}
	return credential(r), nil
}

// Release forgets that a process holds a credential (it exited).
func (v *Vault) Release(h Holder) {
	v.mu.Lock()
	had := v.issued[h]
	delete(v.issued, h)
	v.mu.Unlock()
	if had {
		v.note(Event{Action: "release", Account: h.Account, Machine: h.Machine, Thread: h.Thread, Proc: h.Proc, By: "hub", OK: true})
	}
}

func (v *Vault) current(ctx context.Context, h Holder, marginMs int64, refresh Refresher, action string) (c Credential, err error) {
	return v.currentFor(ctx, h, marginMs, refresh, action, false)
}

// UsageCredentialRefreshed is UsageCredential for a sign-in whose refresh
// does not spend its refresh token (Google's: it is not rotated): a stale
// access token is refreshed, through the same path and lock as a process's,
// so the hub can read the account's usage between agent runs. Use it only
// for such providers; a rotating one (ChatGPT) must use UsageCredential.
func (v *Vault) UsageCredentialRefreshed(ctx context.Context, id string, marginMs int64, refresh Refresher) (Credential, error) {
	return v.currentFor(ctx, Holder{Account: id}, marginMs, refresh, "usage", true)
}

func (v *Vault) currentFor(ctx context.Context, h Holder, marginMs int64, refresh Refresher, action string, usage bool) (c Credential, err error) {
	// A usage read is the hub's own: the account must exist and be signed
	// in; there is no machine, thread or process to check.
	usable := func() (*record, error) {
		if !usage {
			return v.usableLocked(h)
		}
		r := v.recs[h.Account]
		switch {
		case r == nil:
			return nil, ErrNotFound
		case r.State != StateOK:
			return nil, ErrNeedsSignIn
		}
		return r, nil
	}
	defer func() {
		v.note(Event{Action: action, Account: h.Account, Machine: h.Machine, Thread: h.Thread, Proc: h.Proc, By: "hub", OK: err == nil, Why: errText(err)})
	}()
	v.mu.Lock()
	lock := v.locks[h.Account]
	if lock == nil {
		lock = &sync.Mutex{}
		v.locks[h.Account] = lock
	}
	v.mu.Unlock()

	// One refresher per account: whoever waits here finds the fresh token.
	lock.Lock()
	defer lock.Unlock()

	v.mu.Lock()
	r, err := usable()
	if err != nil {
		v.mu.Unlock()
		return Credential{}, err
	}
	fresh := r.Kind != KindSubscription || (r.AccessToken != "" && (r.ExpiresAt == 0 || r.ExpiresAt-v.now() > marginMs))
	if fresh {
		if !usage {
			r.UsedAt = v.now()
		}
		c = credential(r)
		v.mu.Unlock()
		return c, nil
	}
	if refresh == nil {
		v.mu.Unlock()
		return Credential{}, fmt.Errorf("%w: the access token is stale and there is no way to refresh it", ErrInvalid)
	}
	// The intent goes to disk before the provider is asked: a hub that
	// stops in between finds it at Open and fails closed.
	old := Stored{ClientID: r.ClientID, RefreshToken: r.RefreshToken}
	r.State = StateRotating
	if err := v.saveLocked(); err != nil {
		r.State = StateOK
		v.mu.Unlock()
		return Credential{}, err
	}
	v.mu.Unlock()

	rot, rerr := refresh(ctx, old)

	v.mu.Lock()
	defer v.mu.Unlock()
	r = v.recs[h.Account] // it may have been removed meanwhile
	if r == nil {
		return Credential{}, ErrNotFound
	}
	switch {
	case rerr == nil && rot.Outcome == Rotated && rot.AccessToken != "":
		r.State, r.AccessToken, r.ExpiresAt, r.RotatedAt = StateOK, rot.AccessToken, rot.ExpiresAt, v.now()
		if rot.RefreshToken != "" {
			r.RefreshToken = rot.RefreshToken
		}
		if rot.AccountID != "" {
			r.AccountID = rot.AccountID
		}
		if rot.Plan != "" {
			r.Plan = rot.Plan
		}
	case rot.Outcome == NotRotated:
		r.State = StateOK
	default: // Rejected, Unknown, or an answer without a token
		r.State, r.AccessToken, r.ExpiresAt = StateNeedsSignIn, "", 0
	}
	// The new refresh token is on disk before the access token is returned.
	if err := v.saveLocked(); err != nil {
		// The provider may hold a rotation this hub could not store.
		r.State, r.AccessToken, r.ExpiresAt = StateNeedsSignIn, "", 0
		return Credential{}, fmt.Errorf("vault: the refreshed sign-in could not be stored: %w", err)
	}
	if r.State == StateNeedsSignIn {
		return Credential{}, ErrNeedsSignIn
	}
	if rot.Outcome == NotRotated {
		return Credential{}, fmt.Errorf("vault: the provider could not be asked for a new token: %w", cmpErr(rerr))
	}
	// The grant may have been taken away while the provider was asked.
	if !usage {
		if _, err := v.usableLocked(h); err != nil {
			return Credential{}, err
		}
		if !v.issued[h] {
			return Credential{}, ErrNotIssued
		}
	}
	if !usage {
		r.UsedAt = v.now()
	}
	return credential(r), nil
}

func cmpErr(err error) error {
	if err == nil {
		return errors.New("no answer")
	}
	return err
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// Gateway is the gateway of account id ("" for none, or no such account).
func (v *Vault) Gateway(id string) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if r, ok := v.recs[id]; ok {
		return r.Gateway
	}
	return ""
}

// GatewayOpenRouter is OpenRouter: an account whose key is OpenRouter's.
const GatewayOpenRouter = "openrouter"

// GatewayURL is the base URL Claude Code is pointed at for gateway g ("" for
// none or an unknown one).
func GatewayURL(g string) string {
	if g == GatewayOpenRouter {
		return "https://openrouter.ai/api"
	}
	return ""
}

// Get is one account, without secrets.
func (v *Vault) Get(id string) (Info, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	r, ok := v.recs[id]
	if !ok {
		return Info{}, false
	}
	return info(r), true
}
