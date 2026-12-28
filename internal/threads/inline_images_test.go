package threads

import (
	"crypto/sha256"
	"fmt"
	"io"
	"strings"
	"testing"
)

type inlineImageStore string

func (s inlineImageStore) Open(string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(string(s))), nil
}
func TestInlineImageFormats(t *testing.T) {
	for _, prefix := range []string{"", "data:image/jpeg;base64,"} {
		refs := []inlineRef{{prefix: prefix, placeholder: "stub", size: 4, sha256: fmt.Sprintf("%x", sha256.Sum256([]byte("data")))}}
		line := []byte(`{"value":"` + prefix + `stub"}`)
		got, err := inflate(line, refs, inlineImageStore("data"))
		if err != nil || string(got) != `{"value":"`+prefix+`ZGF0YQ=="}` {
			t.Fatalf("%s %v", got, err)
		}
		if _, err := inflate(line, refs, inlineImageStore("fake")); err == nil {
			t.Fatal("changed image accepted")
		}
	}
}
