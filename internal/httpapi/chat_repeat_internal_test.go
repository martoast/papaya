package httpapi

import "testing"

// A command that only reads is not "repeated work"; anything that may write,
// or that is not recognised, still counts.
func TestReadOnlyCommand(t *testing.T) {
	for in, want := range map[string]bool{
		"git show 63e0513":                                 true,
		"git diff ed28b3a..63e0513 -- web/src":             true,
		"git -C /src --no-pager log --oneline -5":          true,
		"bash -lc 'git status --short && git diff --stat'": true,
		`bash -lc "rg -n homeShows web/src | head -20"`:    true,
		"sed -n 1,80p internal/httpapi/chat_home.go":       true,
		"cd /src && grep -rn foo . | wc -l":                true,
		"LC_ALL=C sort file.txt | uniq -c":                 true,
		"find . -name '*.go' -newer go.mod":                true,
		"git commit -am x":                                 false,
		"git checkout main":                                false,
		"sed -i s/a/b/ f.go":                               false,
		"cat a > b":                                        false,
		"find . -name '*.tmp' -delete":                     false,
		"find . -exec rm {} ;":                             false,
		"go test ./...":                                    false,
		"node run.mjs --task 89":                           false,
		"grep x f && rm f":                                 false,
		"echo $(rm -rf /tmp/x)":                            false,
		"":                                                 false,
	} {
		if got := readOnlyCommand(in); got != want {
			t.Errorf("readOnlyCommand(%q) = %v, want %v", in, got, want)
		}
	}
}
