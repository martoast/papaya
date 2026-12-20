package agent

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Media is a picture or video the agent produced, kept by the hub apart from
// the person's uploads (attachments): an image cut out of a tool's result
// (Tool.Images), or a file the agent shared (ItemMedia). Its bytes are never
// in an item's payload, an event or a log line of the hub's: the item names
// it by an AttachmentRef whose id starts with "med", and the page fetches it
// from GET /api/media/{id}.

// Blob is the bytes of one Media an adapter cut out of a line, carried in an
// Update next to the item that names it. The thread manager stores it before
// the item (Config.StoreMedia); the same line always gives the same id, so a
// replay stores nothing twice.
type Blob struct {
	ID     string
	ItemID string
	Name   string
	Mime   string
	Data   []byte
}

const (
	// MaxToolImageBytes bounds one image cut out of a tool result.
	MaxToolImageBytes = 10 << 20
	// MaxToolImages bounds the images kept from one tool result.
	MaxToolImages = 8
)

// ToolImageTypes are the image types kept from a tool result, sniffed from
// the bytes (never the type the result declares).
var ToolImageTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

var imageExt = map[string]string{"image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp"}

// MediaID is the id of the n-th media of an item: "med" and 128 bits of a
// hash of the thread, the item and n. The same three give the same id.
func MediaID(threadID, itemID string, n int) string {
	h := sha256.Sum256([]byte(threadID + "\x00" + itemID + "\x00" + strconv.Itoa(n)))
	return "med" + hex.EncodeToString(h[:16])
}

// ValidMediaID reports whether id has the form MediaID gives.
func ValidMediaID(id string) bool {
	if len(id) != 35 || !strings.HasPrefix(id, "med") {
		return false
	}
	for _, c := range id[3:] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// ToolImages turns the base64 images of one tool result into refs for
// Tool.Images and the blobs that carry their bytes. An image that does not
// decode, is over MaxToolImageBytes or is not one of ToolImageTypes is left
// out and counted in omitted, as is any past MaxToolImages.
func ToolImages(threadID, itemID string, images []string) (refs []AttachmentRef, blobs []Blob, omitted int) {
	for i, b64 := range images {
		if len(refs) == MaxToolImages || base64.StdEncoding.DecodedLen(len(b64)) > MaxToolImageBytes+3 {
			omitted++
			continue
		}
		data, err := base64.StdEncoding.DecodeString(strings.Map(dropSpace, b64))
		if err != nil || len(data) == 0 || len(data) > MaxToolImageBytes {
			omitted++
			continue
		}
		mime := http.DetectContentType(data)
		if !slices.Contains(ToolImageTypes, mime) {
			omitted++
			continue
		}
		id := MediaID(threadID, itemID, i)
		name := "image-" + strconv.Itoa(len(refs)+1) + "." + imageExt[mime]
		refs = append(refs, AttachmentRef{ID: id, Name: name, Mime: mime, Size: int64(len(data)), Kind: AttachImage})
		blobs = append(blobs, Blob{ID: id, ItemID: itemID, Name: name, Mime: mime, Data: data})
	}
	return refs, blobs, omitted
}

func dropSpace(r rune) rune {
	if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
		return -1
	}
	return r
}

// MediaFile is the hub's record of one Media.
type MediaFile struct {
	AttachmentRef
	ThreadID  string `json:"threadId"`
	Owner     string `json:"-"`
	ItemID    string `json:"itemId,omitempty"`
	Source    string `json:"source"` // MediaFromTool | MediaShared
	SHA256    string `json:"sha256,omitempty"`
	Path      string `json:"-"` // the file's name in the hub's media directory
	CreatedAt int64  `json:"createdAt"`
}

// Media sources.
const (
	MediaFromTool = "tool"   // cut out of a tool result
	MediaShared   = "shared" // a file the agent shared (papaya-share)
)

// MediaKind is the AttachmentRef kind of a media type: video or image.
func MediaKind(mime string) string {
	switch {
	case strings.HasPrefix(mime, "video/"):
		return "video"
	case strings.HasPrefix(mime, "audio/"):
		return "audio" // a voice note, a sample (Alex, 2026-12-13)
	case strings.HasPrefix(mime, "image/"):
		return AttachImage
	}
	if mime != "" {
		return "file" // a document to download (Alex, 2026-12-19)
	}
	return AttachImage
}

// Media is the payload of a media item: a picture or video the agent shared
// with the person (papaya-share), shown in the thread. File names the media
// (GET /api/media/{id}); Kind is "image", "video" or "audio".
type Media struct {
	File    AttachmentRef `json:"file"`
	Caption string        `json:"caption,omitempty"`
}

// MaxCaptionRunes caps a shared file's caption.
const MaxCaptionRunes = 500
