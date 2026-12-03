package setup

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The bootstrap of chat approvals (docs/chat/12-review-resolutions.md T1).
//
// The first person device cannot be enrolled by a device that may approve,
// because there is none yet. It is enrolled with a single-use proof instead:
// a random 256-bit code that only an operator with a shell on the hub host
// can obtain (`papaya chat-enrol-code`), the same trust the install's owner
// used to sign Papaya in to the tailnet from that host's console. The code is
// bound to one tailnet login, expires quickly, and only its SHA-256 is kept,
// in a file of its own beside the settings, so that the operator command can
// write it while the hub is running without touching the settings the hub
// holds in memory.
//
// Once any device has been enrolled the bootstrap is consumed for good
// (Bootstrap.Consumed, kept in the settings): removing the last device does
// not reopen it. The way back is the same operator command, which issues a
// new code; that is the recovery.

// Bootstrap is what the settings remember about the bootstrap.
type Bootstrap struct {
	// Owner is the tailnet login Papaya was signed in with in its setup
	// sign-in flow: the login a code is bound to unless the operator names
	// another.
	Owner string `json:"owner,omitempty"`
	// Consumed is set once a device has been enrolled; from then on team
	// and machine changes need an approving session, devices or not.
	Consumed   bool   `json:"consumed"`
	ConsumedBy string `json:"consumedBy,omitempty"`
	ConsumedAt int64  `json:"consumedAt,omitempty"` // unix milliseconds
}

// ProofTTL is how long an enrolment code lasts.
const ProofTTL = 15 * time.Minute

// Errors of the proof calls.
var (
	// ErrNoProof: no code is outstanding (none issued, already used, or
	// removed).
	ErrNoProof = errors.New("no enrolment code is outstanding")
	// ErrBadProof: the code given is not the outstanding one, is for another
	// login, or has expired.
	ErrBadProof = errors.New("the enrolment code is not valid")
)

// proofFile is the outstanding code as stored: its hash, never the code.
type proofFile struct {
	Hash      string `json:"hash"` // hex SHA-256 of the raw 32 bytes
	Login     string `json:"login"`
	IssuedAt  int64  `json:"issuedAt"`
	ExpiresAt int64  `json:"expiresAt"`
}

// ProofPath is where the outstanding enrolment code of this settings file is
// kept.
func (st *Store) ProofPath() string { return ProofPathFor(st.path) }

// ProofPathFor is the enrolment code file beside the settings at
// settingsPath.
func ProofPathFor(settingsPath string) string {
	return filepath.Join(filepath.Dir(settingsPath), "chat-enrol-code.json")
}

// IssueProof makes a new single-use enrolment code for login, valid for ttl
// from now, replacing any outstanding one. It returns the code, which is
// shown once to the operator and stored nowhere.
func IssueProof(path, login string, ttl time.Duration, now time.Time) (string, error) {
	login = strings.TrimSpace(login)
	if login == "" || strings.ContainsAny(login, " \t\r\n") || len(login) > 200 {
		return "", fmt.Errorf("an enrolment code needs a tailnet login, not %q", login)
	}
	if ttl <= 0 {
		ttl = ProofTTL
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	pf := proofFile{Hash: hex.EncodeToString(sum[:]), Login: login, IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(ttl).UnixMilli()}
	data, err := json.Marshal(pf)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// CheckProof reports whether code is the outstanding enrolment code for
// login and has not expired, without using it up: a caller checks before it
// starts a change, and consumes inside it.
func CheckProof(path, code, login string, now time.Time) error {
	return checkProof(path, code, login, now, false)
}

// ConsumeProof checks code against the outstanding enrolment code for login
// and, if it matches and has not expired, removes it so it can never be used
// again. The hash is compared in constant time. A code that does not match
// leaves the outstanding one in place; an expired one is removed. The caller
// serialises consumers (the hub does it under its policy gate); removal is
// what makes a code single use, so a failed removal fails the call.
func ConsumeProof(path, code, login string, now time.Time) error {
	return checkProof(path, code, login, now, true)
}

// ProofLen is the length of an enrolment code: 32 random bytes as unpadded
// base64url.
const ProofLen = 43

// ValidProofFormat reports whether code, with surrounding whitespace
// trimmed, has the exact form IssueProof gives: 43 characters of unpadded
// base64url (strict: no padding, no other alphabet, no stray low bits) that
// decode to 32 bytes. It reads nothing stored, so a malformed code is refused
// before any lookup and in time independent of the outstanding code.
func ValidProofFormat(code string) bool {
	_, ok := proofBytes(code)
	return ok
}

func proofBytes(code string) ([]byte, bool) {
	code = strings.TrimSpace(code)
	if len(code) != ProofLen {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(code)
	if err != nil || len(raw) != 32 {
		return nil, false
	}
	return raw, true
}

func checkProof(path, code, login string, now time.Time, consume bool) error {
	raw, ok := proofBytes(code)
	if !ok {
		return ErrBadProof
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNoProof
	}
	if err != nil {
		return err
	}
	var pf proofFile
	if err := json.Unmarshal(data, &pf); err != nil {
		return fmt.Errorf("enrolment code file: %w", err)
	}
	want, err := hex.DecodeString(pf.Hash)
	if err != nil || len(want) != sha256.Size {
		return fmt.Errorf("enrolment code file: bad hash")
	}
	sum := sha256.Sum256(raw)
	if subtle.ConstantTimeCompare(sum[:], want) != 1 {
		return ErrBadProof
	}
	if now.UnixMilli() >= pf.ExpiresAt {
		os.Remove(path)
		return ErrBadProof
	}
	if pf.Login != login {
		return ErrBadProof
	}
	if !consume {
		return nil
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNoProof // another consumer won
		}
		return err
	}
	return nil
}

// markConsumed records that the bootstrap has been used.
func markConsumed(s *Settings, by string, at int64) {
	if s.Bootstrap == nil {
		s.Bootstrap = &Bootstrap{}
	}
	if s.Bootstrap.Consumed {
		return
	}
	s.Bootstrap.Consumed, s.Bootstrap.ConsumedBy, s.Bootstrap.ConsumedAt = true, by, at
}

// BootstrapConsumed reports whether a first device has ever been enrolled. A
// file from before version 3 that lists devices counts as consumed.
func (st *Store) BootstrapConsumed() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return (st.s.Bootstrap != nil && st.s.Bootstrap.Consumed) || len(st.s.Devices) > 0
}

// BootstrapOwner is the login enrolment codes are bound to by default; ""
// when it was never recorded.
func (st *Store) BootstrapOwner() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.s.Bootstrap == nil {
		return ""
	}
	return st.s.Bootstrap.Owner
}

// SetBootstrapOwner records the login Papaya was signed in with, the default
// binding of enrolment codes. It changes nothing when it is already that.
func (st *Store) SetBootstrapOwner(login string) error {
	if st.BootstrapOwner() == login {
		return nil
	}
	return st.Update(func(s *Settings) {
		if s.Bootstrap == nil {
			s.Bootstrap = &Bootstrap{}
		}
		s.Bootstrap.Owner = login
	})
}

// ReadBootstrapOwner reads the default binding of enrolment codes from the
// settings file at path without keeping it open, for the operator command.
func ReadBootstrapOwner(path string) (string, error) {
	st, err := Open(path)
	if err != nil {
		return "", err
	}
	return st.BootstrapOwner(), nil
}
