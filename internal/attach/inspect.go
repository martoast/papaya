package attach

import (
	"bytes"
	"fmt"
	"image"
	_ "image/jpeg" // registers the JPEG decoder
	_ "image/png"  // registers the PNG decoder
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/martoast/papaya/internal/agent"
)

// What the person asked an upload to be (the upload's optional "kind"
// field). Auto treats a valid image as an image and anything else as a
// file.
const (
	WantAuto  = ""
	WantImage = agent.AttachImage
	WantFile  = agent.AttachFile
)

// Refusal codes of an upload (Refusal.Code). The page decides on the code,
// never on the words.
const (
	CodeTooLarge    = "too_large"     // over the size limit for its kind
	CodeEmpty       = "empty"         // no bytes
	CodeNotImage    = "not_an_image"  // said to be an image, and its bytes are not one of ImageTypes
	CodeTypeClaim   = "type_mismatch" // said to be one image type, and its bytes are another
	CodeBadImage    = "bad_image"     // the bytes start like an image and do not decode as one
	CodeImageSize   = "image_size"    // the image is larger than MaxImageEdge
	CodeSVG         = "svg_not_image" // SVG can run script: it is accepted only as a file
	CodeHEIC        = "heic"          // HEIC/HEIF must be converted by the page before upload
	CodeWebP        = "webp"          // WebP cannot be fully decoded by the hub yet: the page converts it first
	CodeGIF         = "gif"           // GIF is not accepted for now: only the first frame would be checked
	CodeFilesOff    = "files_off"     // only images are accepted: files are not carried to the machine yet
	CodeQuota       = "quota"         // over the thread's or the hub's total
	CodeBadRequest  = "bad_request"   // not a well-formed upload
	CodeUnavailable = "unavailable"   // attachments are off, or the hub is busy
)

// Refusal is why an upload is not accepted, in words for a person and a
// code for the page.
type Refusal struct {
	Code string
	Msg  string
}

func (r *Refusal) Error() string { return r.Msg }

func refuse(code, format string, a ...any) *Refusal {
	return &Refusal{Code: code, Msg: fmt.Sprintf(format, a...)}
}

// Verdict is what an upload is.
type Verdict struct {
	Kind string // agent.AttachImage or agent.AttachFile
	Mime string // sniffed from the bytes
}

// decodeSlots bounds the images decoded at once, hub-wide: a decode holds
// up to MaxImageEdge² pixels of 8 bytes in memory.
var decodeSlots = make(chan struct{}, 1)

// Inspect decides what an upload is from its bytes. declared is the media
// type the browser sent with the file; want is what the person asked for
// (WantAuto, WantImage, WantFile).
//
// An image is accepted only when its bytes sniff as one of
// agent.ImageTypes, agree with any image type it was declared as, are at
// most agent.MaxImageBytes, and decode fully as that type within
// MaxImageEdge. SVG and HEIC/HEIF are never images, and WebP is refused
// (the standard library cannot decode it, and a header check does not
// prove the rest of the file; the page converts it first). GIF is refused
// too, for now (review chat-attach-5ebe9a9): image.Decode reads only its
// first frame, so the rest of the file would go unchecked; initial
// activation takes static PNG and JPEG only. A file is anything not empty,
// typed by sniffing.
func Inspect(u *Upload, declared, want string) (Verdict, *Refusal) {
	sniffed := http.DetectContentType(u.Head)
	base, _, _ := strings.Cut(sniffed, ";")
	decl := mediaType(declared)
	svg := decl == "image/svg+xml" || looksSVG(u.Head)
	heic := strings.HasPrefix(decl, "image/hei") || looksHEIC(u.Head)
	asImage := want == WantImage || (want == WantAuto && strings.HasPrefix(decl, "image/") && decl != "image/svg+xml")

	webp := base == "image/webp" || canonImage(decl) == "image/webp"
	gif := base == "image/gif" || canonImage(decl) == "image/gif"

	switch {
	case want == WantFile:
		return Verdict{Kind: agent.AttachFile, Mime: sniffed}, nil
	case webp:
		return Verdict{}, refuse(CodeWebP, "WebP images are not accepted yet: the hub cannot fully decode them; convert it to PNG or JPEG first")
	case gif:
		return Verdict{}, refuse(CodeGIF, "GIF images are not accepted for now; convert it to PNG or JPEG first")
	case asImage && heic:
		return Verdict{}, refuse(CodeHEIC, "HEIC and HEIF images must be converted by the page before upload; send it again from the page")
	case asImage && svg:
		return Verdict{}, refuse(CodeSVG, "an SVG can run script, so it is accepted only as a file, never as an image")
	case asImage:
		if !slices.Contains(agent.ImageTypes, base) {
			return Verdict{}, refuse(CodeNotImage, "this is not a PNG or JPEG image (its bytes are %s)", base)
		}
		if strings.HasPrefix(decl, "image/") && canonImage(decl) != base {
			return Verdict{}, refuse(CodeTypeClaim, "the file says it is %s, but its bytes are %s", decl, base)
		}
		if u.Size > agent.MaxImageBytes {
			return Verdict{}, refuse(CodeTooLarge, "the image is %d bytes; the limit is %d (the page shrinks images before upload)", u.Size, agent.MaxImageBytes)
		}
		if r := checkImage(u, base); r != nil {
			return Verdict{}, r
		}
		return Verdict{Kind: agent.AttachImage, Mime: base}, nil
	}
	// Auto, not declared as an image: an image only if it is a valid one
	// within the limits, else a file.
	if want == WantAuto && slices.Contains(agent.ImageTypes, base) && u.Size <= agent.MaxImageBytes && checkImage(u, base) == nil {
		return Verdict{Kind: agent.AttachImage, Mime: base}, nil
	}
	return Verdict{Kind: agent.AttachFile, Mime: sniffed}, nil
}

// mediaType is the lower-case type/subtype of a Content-Type, or "".
func mediaType(v string) string {
	t, _, err := mime.ParseMediaType(v)
	if err != nil {
		return ""
	}
	return strings.ToLower(t)
}

// canonImage maps the aliases browsers use to the sniffed names.
func canonImage(t string) string {
	switch t {
	case "image/jpg", "image/pjpeg":
		return "image/jpeg"
	}
	return t
}

// looksSVG reports whether the head of an upload looks like SVG markup.
func looksSVG(head []byte) bool {
	h := bytes.ToLower(head)
	return bytes.Contains(h, []byte("<svg")) || bytes.Contains(h, []byte("image/svg+xml"))
}

// looksHEIC reports an ISO base media file with an HEIC/HEIF brand.
func looksHEIC(head []byte) bool {
	if len(head) < 12 || string(head[4:8]) != "ftyp" {
		return false
	}
	switch string(head[8:12]) {
	case "heic", "heix", "hevc", "hevx", "heim", "heis", "mif1", "msf1", "heif":
		return true
	}
	return false
}

// checkImage proves the upload is an image of type base within the limits.
func checkImage(u *Upload, base string) *Refusal {
	f, err := u.File()
	if err != nil {
		return refuse(CodeBadImage, "the image could not be read back")
	}
	defer f.Close()
	want := strings.TrimPrefix(base, "image/")
	cfg, format, err := image.DecodeConfig(f)
	if err != nil || format != want {
		return refuse(CodeBadImage, "the file starts like %s but does not decode as one", base)
	}
	if r := checkEdges(cfg.Width, cfg.Height); r != nil {
		return r
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return refuse(CodeBadImage, "the image could not be read back")
	}
	// A full decode, one at a time: the header alone does not prove the
	// rest of the file is an image. The edges were checked first, so the
	// memory it takes is bounded.
	decodeSlots <- struct{}{}
	_, format, err = image.Decode(f)
	<-decodeSlots
	if err != nil || format != want {
		return refuse(CodeBadImage, "the file starts like %s but does not decode as one", base)
	}
	return nil
}

func checkEdges(w, h int) *Refusal {
	if w <= 0 || h <= 0 {
		return refuse(CodeBadImage, "the image has no pixels")
	}
	if w > agent.MaxImageEdge || h > agent.MaxImageEdge {
		return refuse(CodeImageSize, "the image is %d×%d; the longest edge may be %d px (the page resizes before upload)", w, h, agent.MaxImageEdge)
	}
	return nil
}
