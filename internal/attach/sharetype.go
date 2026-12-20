package attach

import (
	"bytes"
	"net/http"
	"path"
	"strings"
)

// ShareTypes are what a file shared into a chat (papaya-share, share_file)
// may be: pictures, an MP4 video, and audio (Alex, 2026-12-13: voice notes
// and samples to listen to in the chat).
var ShareTypes = []string{"image/png", "image/jpeg", "image/gif", "video/mp4", "audio/ogg", "audio/mpeg", "audio/wav", "audio/mp4"}

// ShareType is a file's type from its first bytes (512 are enough): an audio
// file by its own signature (http.DetectContentType names Ogg
// application/ogg and does not know M4A), anything else as the standard
// library says. The runner's quick check and the hub's use the same rule.
func ShareType(data []byte) string {
	head := data[:min(len(data), 512)]
	switch {
	case len(head) >= 36 && string(head[:4]) == "OggS" && (bytes.Contains(head, []byte("OpusHead")) || bytes.Contains(head, []byte("\x01vorbis"))):
		return "audio/ogg" // Opus (a WhatsApp voice note) or Vorbis; not Ogg video
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WAVE":
		return "audio/wav"
	case len(head) >= 12 && string(head[4:8]) == "ftyp" && (string(head[8:12]) == "M4A " || string(head[8:12]) == "M4B "):
		return "audio/mp4"
	case len(head) >= 3 && (string(head[:3]) == "ID3" || (head[0] == 0xFF && head[1]&0xE0 == 0xE0 && head[1]&0x06 != 0)):
		return "audio/mpeg" // an ID3 tag, or an MPEG audio frame (its layer set)
	}
	return http.DetectContentType(data)
}

// DocTypes are the documents a file shared into a chat may be (Alex,
// 2026-12-19: "get me that PDF" — the agent downloads it and hands it over
// in the chat): offered as a download, never shown or run in the page.
// Anything else is shared as application/octet-stream, a plain download.
var DocTypes = []string{
	"application/pdf", "application/zip", "text/plain", "text/csv", "text/markdown", "application/json",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation",
	"application/octet-stream",
}

// ShareMime is the type a shared file is kept as: a picture, video or audio
// file by its bytes (ShareTypes); otherwise a document by its bytes and,
// for the formats that are zip or plain text inside, its name's extension;
// anything else application/octet-stream. Never text/html or SVG: what is
// not media is only ever downloaded.
func ShareMime(data []byte, name string) string {
	t := ShareType(data)
	for _, m := range ShareTypes {
		if t == m {
			return t
		}
	}
	ext := strings.ToLower(path.Ext(name))
	switch {
	case t == "application/pdf":
		return t
	case t == "application/zip":
		switch ext {
		case ".docx":
			return DocTypes[6]
		case ".xlsx":
			return DocTypes[7]
		case ".pptx":
			return DocTypes[8]
		}
		return t
	case strings.HasPrefix(t, "text/plain"):
		switch ext {
		case ".csv":
			return "text/csv"
		case ".md", ".markdown":
			return "text/markdown"
		case ".json":
			return "application/json"
		case ".txt", ".log", "":
			return "text/plain"
		}
	}
	return "application/octet-stream"
}
