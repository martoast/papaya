// Package attach keeps the bytes of chat attachments on the hub: the
// private directory they live in, how an upload is received into it, what
// an upload is (sniffed from its bytes, never taken from what the browser
// says), and the names it may be shown or placed under
// (docs/chat/04-chat-ui.md section 4.5).
//
// Nothing a browser sends becomes a path. A stored file is named by the id
// the hub generates; the original name is kept, sanitised, for display, and
// a machine gets an ASCII-only form of it after that id.
package attach

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Limits the hub enforces beyond the per-message ones of internal/agent.
const (
	// MaxThreadBytes is what one thread may hold, sent and unsent.
	MaxThreadBytes = 256 << 20
	// MaxHubBytes is what the whole hub may hold.
	MaxHubBytes = 2 << 30
	// UnsentTTL is how long an upload no message refers to is kept.
	UnsentTTL = 24 * time.Hour
	// PartTTL is how long a partial upload left by a crash is kept.
	PartTTL = time.Hour
	// SniffLen is how much of an upload is read to decide what it is
	// (net/http.DetectContentType reads at most this much).
	SniffLen = 512
	// MaxDisplayName bounds a display name, in runes.
	MaxDisplayName = 120
	// maxMachineStem bounds the ASCII stem of a name placed on a machine.
	maxMachineStem = 64
)

// Errors of Receive.
var (
	// ErrTooLarge: the upload is over the limit it was received with.
	ErrTooLarge = errors.New("attach: upload too large")
	// ErrEmpty: the upload has no bytes.
	ErrEmpty = errors.New("attach: empty upload")
)

var idRe = regexp.MustCompile(`^att[0-9a-f]{32}$`)

// NewID returns a fresh attachment id: "att" and 128 random bits in hex.
func NewID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("attach: random id: %w", err)
	}
	return "att" + hex.EncodeToString(b[:]), nil
}

// ValidID reports whether id has the form NewID gives. Only such an id is
// ever used as a file name.
func ValidID(id string) bool { return idRe.MatchString(id) }

// Dir is the hub's attachments directory: one file per attachment, named by
// its id, mode 0600, in a directory of mode 0700; partial uploads in its
// ".part" subdirectory.
type Dir struct {
	root  string
	valid func(string) bool // the names a stored file may have
}

// OpenDir makes (or checks) the directory at root, which must be absolute.
// An existing directory must be a real directory, not a symlink; its mode is
// set to 0700.
func OpenDir(root string) (*Dir, error) { return OpenDirOf(root, ValidID) }

// OpenDirOf is OpenDir for files named by another kind of id: valid says
// which names are ids (the hub's media files are named by agent.MediaID).
func OpenDirOf(root string, valid func(string) bool) (*Dir, error) {
	if !filepath.IsAbs(root) {
		return nil, fmt.Errorf("attach: %q is not an absolute path", root)
	}
	for _, d := range []string{root, filepath.Join(root, ".part")} {
		if err := privateDir(d); err != nil {
			return nil, err
		}
	}
	return &Dir{root: root, valid: valid}, nil
}

func privateDir(d string) error {
	if err := os.MkdirAll(d, 0o700); err != nil {
		return fmt.Errorf("attach: make %s: %w", d, err)
	}
	fi, err := os.Lstat(d)
	if err != nil {
		return fmt.Errorf("attach: check %s: %w", d, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("attach: %s is not a directory", d)
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(d, 0o700); err != nil {
			return fmt.Errorf("attach: make %s private: %w", d, err)
		}
	}
	return nil
}

// Root is the directory's path.
func (d *Dir) Root() string { return d.root }

// path is the file of attachment id; ok is false for anything that is not
// an id NewID could have made.
func (d *Dir) path(id string) (string, bool) {
	if !d.valid(id) {
		return "", false
	}
	return filepath.Join(d.root, id), true
}

// Upload is an upload received into a partial file, not yet an attachment.
type Upload struct {
	d      *Dir
	tmp    string
	Size   int64
	SHA256 string // hex
	// Head is the first SniffLen bytes (fewer for a smaller upload).
	Head []byte
}

// Receive streams r into a new partial file, at most max bytes, hashing as
// it goes: the upload is never held in memory beyond the sniff window. More
// than max bytes is ErrTooLarge, none is ErrEmpty; either way nothing is
// left behind.
func (d *Dir) Receive(r io.Reader, max int64) (*Upload, error) {
	f, err := os.CreateTemp(filepath.Join(d.root, ".part"), "up-*")
	if err != nil {
		return nil, fmt.Errorf("attach: create partial file: %w", err)
	}
	u := &Upload{d: d, tmp: f.Name()}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(u.tmp)
		}
	}()
	// CreateTemp makes the file 0600 already; say so, whatever the umask.
	if err := f.Chmod(0o600); err != nil {
		return nil, fmt.Errorf("attach: partial file mode: %w", err)
	}
	h := sha256.New()
	head := &headWriter{max: SniffLen}
	n, err := io.Copy(io.MultiWriter(f, h, head), io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if n > max {
		return nil, ErrTooLarge
	}
	if n == 0 {
		return nil, ErrEmpty
	}
	if err := f.Sync(); err != nil {
		return nil, fmt.Errorf("attach: sync partial file: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("attach: close partial file: %w", err)
	}
	ok = true
	u.Size, u.SHA256, u.Head = n, hex.EncodeToString(h.Sum(nil)), head.b
	return u, nil
}

// headWriter keeps the first max bytes written to it.
type headWriter struct {
	b   []byte
	max int
}

func (w *headWriter) Write(p []byte) (int, error) {
	if room := w.max - len(w.b); room > 0 {
		w.b = append(w.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// File opens the partial file for inspection.
func (u *Upload) File() (*os.File, error) { return os.Open(u.tmp) }

// Commit makes the upload the stored file of attachment id.
func (u *Upload) Commit(id string) error {
	p, ok := u.d.path(id)
	if !ok {
		return fmt.Errorf("attach: %q is not an attachment id", id)
	}
	// The id is fresh and random: an existing file under it would be a
	// bug, and is never replaced.
	if _, err := os.Lstat(p); err == nil {
		return fmt.Errorf("attach: %s exists", id)
	}
	if err := os.Rename(u.tmp, p); err != nil {
		return fmt.Errorf("attach: store %s: %w", id, err)
	}
	return nil
}

// Discard removes the partial file. Safe after Commit.
func (u *Upload) Discard() { _ = os.Remove(u.tmp) }

// Open opens the stored file of attachment id for reading. It refuses a
// name that is not an id, and anything there that is not a regular file.
func (d *Dir) Open(id string) (*os.File, error) {
	p, ok := d.path(id)
	if !ok {
		return nil, fmt.Errorf("attach: %q is not an attachment id", id)
	}
	before, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("attach: %s is not a regular file", id)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) {
		f.Close()
		return nil, fmt.Errorf("attach: %s changed while it was opened", id)
	}
	return f, nil
}

// Remove removes the stored file of attachment id. A missing file is not
// an error.
func (d *Dir) Remove(id string) error {
	p, ok := d.path(id)
	if !ok {
		return fmt.Errorf("attach: %q is not an attachment id", id)
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Stored lists the attachment files in the directory with their
// modification times; entries that are not attachment files are ignored.
func (d *Dir) Stored() (map[string]time.Time, error) {
	ents, err := os.ReadDir(d.root)
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for _, e := range ents {
		if !d.valid(e.Name()) || !e.Type().IsRegular() {
			continue
		}
		if fi, err := e.Info(); err == nil {
			out[e.Name()] = fi.ModTime()
		}
	}
	return out, nil
}

// SweepParts removes partial uploads last written before cutoff (a crash
// mid-upload leaves them), and returns how many it removed.
func (d *Dir) SweepParts(cutoff time.Time) (int, error) {
	dir := filepath.Join(d.root, ".part")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), "up-") || !e.Type().IsRegular() {
			continue
		}
		fi, err := e.Info()
		if err != nil || !fi.ModTime().Before(cutoff) {
			continue
		}
		if os.Remove(filepath.Join(dir, e.Name())) == nil {
			n++
		}
	}
	return n, nil
}

// DisplayName is the name an upload is shown under: the last element of
// what the browser sent, valid UTF-8, without control or format characters
// (bidirectional overrides, zero-width marks), trimmed, at most
// MaxDisplayName runes. It is only ever displayed or quoted, never a path.
func DisplayName(raw string) string {
	raw = strings.ToValidUTF8(raw, "�")
	if i := strings.LastIndexAny(raw, `/\`); i >= 0 {
		raw = raw[i+1:]
	}
	var b strings.Builder
	n := 0
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar {
			continue
		}
		if n == MaxDisplayName {
			break
		}
		b.WriteRune(r)
		n++
	}
	name := strings.Trim(strings.TrimSpace(b.String()), ".")
	if strings.TrimSpace(name) == "" {
		return "file"
	}
	return name
}

// MachineName is the file name an attachment gets on a machine: its id, a
// dash and an ASCII-only stem of the display name (letters, digits, dot,
// dash and underscore; no leading dot), so the agent sees a recognisable
// name and nothing in it can be read as a path or by a shell.
func MachineName(id, display string) string {
	var b strings.Builder
	under := false
	for _, r := range display {
		ok := r < 0x80 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' || r == '_')
		if !ok {
			if !under {
				b.WriteByte('_')
				under = true
			}
			continue
		}
		b.WriteRune(r)
		under = false
	}
	stem := strings.Trim(b.String(), "._-")
	stem = strings.ReplaceAll(stem, "..", "_")
	if len(stem) > maxMachineStem {
		// Keep the extension, which tells the agent what the file is.
		ext := filepath.Ext(stem)
		if len(ext) > 16 {
			ext = ""
		}
		stem = strings.TrimRight(stem[:maxMachineStem-len(ext)], "._-") + ext
	}
	if stem == "" {
		return id
	}
	return id + "-" + stem
}
