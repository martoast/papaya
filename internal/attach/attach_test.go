package attach

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
)

func pngBytes(t testing.TB, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.NRGBA{R: 255, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func jpegBytes(t testing.TB) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 4, 4)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func gifBytes(t testing.TB) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := gif.Encode(&b, image.NewPaletted(image.Rect(0, 0, 3, 3), []color.Color{color.Black, color.White}), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// gifDamagedSecondFrame is a GIF whose first frame is valid and whose
// second frame's data is damaged: image.Decode, which reads the first frame
// only, accepts it.
func gifDamagedSecondFrame(t testing.TB) []byte {
	t.Helper()
	pal := []color.Color{color.Black, color.White}
	frame := func(c uint8) *image.Paletted {
		img := image.NewPaletted(image.Rect(0, 0, 16, 16), pal)
		for i := range img.Pix {
			img.Pix[i] = c
		}
		return img
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, &gif.GIF{Image: []*image.Paletted{frame(0), frame(1)}, Delay: []int{0, 0}}); err != nil {
		t.Fatal(err)
	}
	data := b.Bytes()
	// The trailer is the last byte; the bytes before it are the second
	// frame's LZW data and its block terminator.
	for i := len(data) - 6; i < len(data)-1; i++ {
		data[i] = 0xff
	}
	if _, err := gif.Decode(bytes.NewReader(data)); err != nil {
		t.Fatalf("the first frame must stay valid: %v", err)
	}
	if _, err := gif.DecodeAll(bytes.NewReader(data)); err == nil {
		t.Fatal("the second frame is not damaged")
	}
	return data
}

// webpLossless is a minimal VP8L WebP header of w x h (the payload after
// the header is not decoded by the hub).
func webpLossless(w, h int) []byte {
	var b bytes.Buffer
	payload := make([]byte, 5+8)
	payload[0] = 0x2f
	binary.LittleEndian.PutUint32(payload[1:5], uint32(w-1)|uint32(h-1)<<14)
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(4+8+len(payload)))
	b.WriteString("WEBPVP8L")
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(payload)))
	b.Write(payload)
	return b.Bytes()
}

func newDir(t *testing.T) *Dir {
	t.Helper()
	d, err := OpenDir(filepath.Join(t.TempDir(), "attachments"))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func receive(t *testing.T, d *Dir, data []byte) *Upload {
	t.Helper()
	u, err := d.Receive(bytes.NewReader(data), agent.MaxFileBytes)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(u.Discard)
	return u
}

func TestDirIsPrivateAndNamesAreIDs(t *testing.T) {
	d := newDir(t)
	for _, p := range []string{d.Root(), filepath.Join(d.Root(), ".part")} {
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", p, fi.Mode(), err)
		}
	}
	u := receive(t, d, []byte("hello"))
	id, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	if err := u.Commit(id); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(filepath.Join(d.Root(), id))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("stored file mode %v %v", fi.Mode(), err)
	}
	for _, bad := range []string{"../x", "/etc/passwd", "att", id + "/..", strings.ToUpper(id), ".part"} {
		if _, err := d.Open(bad); err == nil {
			t.Errorf("Open(%q) succeeded", bad)
		}
		if err := d.Remove(bad); err == nil {
			t.Errorf("Remove(%q) succeeded", bad)
		}
	}
	// A symlink where a stored file should be is refused.
	other, _ := NewID()
	if err := os.Symlink("/etc/hostname", filepath.Join(d.Root(), other)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Open(other); err == nil {
		t.Error("a symlink was opened as an attachment")
	}
}

func TestReceiveLimits(t *testing.T) {
	d := newDir(t)
	if _, err := d.Receive(strings.NewReader(""), 10); !errors.Is(err, ErrEmpty) {
		t.Errorf("empty: %v", err)
	}
	if _, err := d.Receive(strings.NewReader("12345678901"), 10); !errors.Is(err, ErrTooLarge) {
		t.Errorf("too large: %v", err)
	}
	ents, _ := os.ReadDir(filepath.Join(d.Root(), ".part"))
	if len(ents) != 0 {
		t.Errorf("a refused upload left %d partial files", len(ents))
	}
	u, err := d.Receive(strings.NewReader(strings.Repeat("x", 600)), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer u.Discard()
	if u.Size != 600 || len(u.Head) != SniffLen {
		t.Errorf("size %d head %d", u.Size, len(u.Head))
	}
}

func TestInspect(t *testing.T) {
	d := newDir(t)
	big := pngBytes(t, agent.MaxImageEdge+1, 1)
	for _, c := range []struct {
		name, declared, want string
		data                 []byte
		kind, mime, code     string
	}{
		{"png", "image/png", WantAuto, pngBytes(t, 4, 3), agent.AttachImage, "image/png", ""},
		{"jpeg alias", "image/jpg", WantImage, jpegBytes(t), agent.AttachImage, "image/jpeg", ""},
		// GIF is refused for now (review chat-attach-5ebe9a9): declared,
		// undeclared, asked for as an image, and a valid first frame
		// followed by a damaged one.
		{"gif", "image/gif", WantAuto, gifBytes(t), "", "", CodeGIF},
		{"gif undeclared", "", WantAuto, gifBytes(t), "", "", CodeGIF},
		{"gif as image", "application/octet-stream", WantImage, gifBytes(t), "", "", CodeGIF},
		{"gif, damaged second frame", "image/gif", WantAuto, gifDamagedSecondFrame(t), "", "", CodeGIF},
		// WebP is refused until the hub can decode it fully (review of B12):
		// declared, sniffed, header-valid but truncated, or broken.
		{"webp", "image/webp", WantImage, webpLossless(100, 50), "", "", CodeWebP},
		{"webp undeclared", "", WantAuto, webpLossless(100, 50), "", "", CodeWebP},
		{"webp header-valid, truncated", "image/webp", WantAuto, webpLossless(100, 50)[:30], "", "", CodeWebP},
		{"png sent as octets", "application/octet-stream", WantAuto, pngBytes(t, 2, 2), agent.AttachImage, "image/png", ""},
		{"text file", "text/plain", WantAuto, []byte("notes\n"), agent.AttachFile, "text/plain; charset=utf-8", ""},
		{"png as a file", "image/png", WantFile, pngBytes(t, 2, 2), agent.AttachFile, "image/png", ""},
		{"svg file", "image/svg+xml", WantAuto, []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), agent.AttachFile, "", ""},
		{"svg as image", "image/svg+xml", WantImage, []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), "", "", CodeSVG},
		{"svg disguised as png", "image/png", WantAuto, []byte(`<svg onload="alert(1)"/>`), "", "", CodeSVG},
		{"html claiming png", "image/png", WantAuto, []byte("<html><script>alert(1)</script></html>"), "", "", CodeNotImage},
		{"exe claiming image", "", WantImage, append([]byte("MZ\x90\x00"), make([]byte, 64)...), "", "", CodeNotImage},
		{"jpeg claiming png", "image/png", WantAuto, jpegBytes(t), "", "", CodeTypeClaim},
		{"truncated png", "image/png", WantAuto, pngBytes(t, 4, 4)[:40], "", "", CodeBadImage},
		{"png too wide", "image/png", WantAuto, big, "", "", CodeImageSize},
		{"heic", "image/heic", WantAuto, []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic"), "", "", CodeHEIC},
		{"bmp as image", "image/bmp", WantAuto, append([]byte("BM"), make([]byte, 60)...), "", "", CodeNotImage},
		{"broken webp", "image/webp", WantImage, append(webpLossless(10, 10)[:12], "VP8Zxxxxxxxxxxxxxxxxxx"...), "", "", CodeWebP},
		{"webp too wide", "image/webp", WantImage, webpLossless(4000, 10), "", "", CodeWebP},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := receive(t, d, c.data)
			v, r := Inspect(u, c.declared, c.want)
			if c.code != "" {
				if r == nil || r.Code != c.code {
					t.Fatalf("got %+v %+v, want refusal %s", v, r, c.code)
				}
				return
			}
			if r != nil {
				t.Fatalf("refused: %v", r)
			}
			if v.Kind != c.kind || (c.mime != "" && v.Mime != c.mime) {
				t.Fatalf("got %+v, want %s %s", v, c.kind, c.mime)
			}
		})
	}
	// An image over the image limit is refused as an image, kept as a file.
	huge := append(pngBytes(t, 2, 2), make([]byte, agent.MaxImageBytes)...)
	u := receive(t, d, huge)
	if _, r := Inspect(u, "image/png", WantAuto); r == nil || r.Code != CodeTooLarge {
		t.Errorf("an oversized image: %v", r)
	}
	if v, r := Inspect(u, "application/octet-stream", WantAuto); r != nil || v.Kind != agent.AttachFile {
		t.Errorf("an oversized image sent without a type: %+v %v", v, r)
	}
}

func TestNames(t *testing.T) {
	const id = "att0123456789abcdef0123456789abcdef"
	for raw, want := range map[string]string{
		"shot.png":                     "shot.png",
		"../../etc/passwd":             "passwd",
		`C:\Users\x\report.pdf`:        "report.pdf",
		"a\x00b\nc\u202Egnp.exe":       "abcgnp.exe",
		"   ":                          "file",
		"..":                           "file",
		strings.Repeat("é", 200):       strings.Repeat("é", MaxDisplayName),
		"résumé \"final\" <v2>.txt":    "résumé \"final\" <v2>.txt",
		"\xff\xfebad-utf8.txt":         "bad-utf8.txt",
		".hidden":                      "hidden",
		"zero\u200bwidth\u2066.md":     "zerowidth.md",
		"spaces in name .tar.gz":       "spaces in name .tar.gz",
		"name-with-trailing-dot.txt..": "name-with-trailing-dot.txt",
	} {
		if got := DisplayName(raw); got != want {
			t.Errorf("DisplayName(%q) = %q, want %q", raw, got, want)
		}
	}
	for display, want := range map[string]string{
		"shot.png":                       id + "-shot.png",
		"résumé final.txt":               id + "-r_sum_final.txt",
		"..":                             id,
		"$(rm -rf ~); `x`.sh":            id + "-rm_-rf_x_.sh",
		"-n":                             id + "-n",
		".bashrc":                        id + "-bashrc",
		"a..b":                           id + "-a_b",
		strings.Repeat("a", 100):         id + "-" + strings.Repeat("a", maxMachineStem),
		strings.Repeat("b", 90) + ".tar": id + "-" + strings.Repeat("b", maxMachineStem-4) + ".tar",
	} {
		got := MachineName(id, display)
		if got != want {
			t.Errorf("MachineName(%q) = %q, want %q", display, got, want)
		}
		for _, r := range got {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
				t.Errorf("MachineName(%q) = %q holds %q", display, got, r)
			}
		}
	}
}

func TestSweepParts(t *testing.T) {
	d := newDir(t)
	f, err := os.CreateTemp(filepath.Join(d.Root(), ".part"), "up-*")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	old := time.Now().Add(-2 * PartTTL)
	if err := os.Chtimes(f.Name(), old, old); err != nil {
		t.Fatal(err)
	}
	g, _ := os.CreateTemp(filepath.Join(d.Root(), ".part"), "up-*")
	g.Close()
	n, err := d.SweepParts(time.Now().Add(-PartTTL))
	if err != nil || n != 1 {
		t.Fatalf("swept %d, %v", n, err)
	}
	if _, err := os.Stat(g.Name()); err != nil {
		t.Error("a fresh partial file was swept")
	}
}
