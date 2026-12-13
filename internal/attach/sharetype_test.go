package attach

import (
	"strings"
	"testing"
)

func TestShareType(t *testing.T) {
	pad := func(s string) []byte { return []byte(s + strings.Repeat("\x00", 64)) }
	cases := map[string]string{
		"OggS\x00\x02" + strings.Repeat("\x00", 22) + "\x01\x13OpusHead\x01": "audio/ogg",
		"OggS\x00\x02" + strings.Repeat("\x00", 22) + "\x01\x1e\x01vorbis":   "audio/ogg",
		"OggS\x00\x02" + strings.Repeat("\x00", 22) + "\x01\x2a\x80theora":   "application/ogg",
		"RIFF\x24\x08\x00\x00WAVEfmt ":                                       "audio/wav",
		"\x00\x00\x00\x20ftypM4A \x00\x00\x00\x00":                           "audio/mp4",
		"\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom":                   "video/mp4",
		"ID3\x04\x00\x00\x00\x00\x00\x00":                                    "audio/mpeg",
		"\xff\xfb\x90\x64":                                                   "audio/mpeg",
		"\x89PNG\r\n\x1a\n":                                                  "image/png",
	}
	for in, want := range cases {
		if got := ShareType(pad(in)); got != want {
			t.Errorf("%q: %s, want %s", in[:min(len(in), 16)], got, want)
		}
	}
	for _, m := range []string{"audio/ogg", "audio/mpeg", "audio/wav", "audio/mp4", "image/png", "video/mp4"} {
		ok := false
		for _, s := range ShareTypes {
			ok = ok || s == m
		}
		if !ok {
			t.Errorf("%s is not shareable", m)
		}
	}
}
