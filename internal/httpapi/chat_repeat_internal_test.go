package httpapi

import (
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

// A command that only reads is not "repeated work"; anything that may write,
// that the small shell subset does not cover, or that is not recognised,
// still counts. String-only cases: nothing here is run.
func TestReadOnlyCommand(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		// Readers.
		{"git show 63e0513", true},
		{"git diff ed28b3a..63e0513 -- web/src", true},
		{"git -C /src --no-pager log --oneline -5", true},
		{"git show HEAD~1 --stat", true},
		{"bash -lc 'git status --short && git diff --stat'", true},
		{`bash -lc "rg -n homeShows web/src | head -20"`, true},
		{"sed -n 1,80p internal/httpapi/chat_home.go", true},
		{"sed -n '1,40p' a.go b.go", true},
		{`sed -n "10,20p" f`, true},
		{"cd /src && grep -rn foo . | wc -l", true},
		{"LC_ALL=C sort file.txt | uniq -c", true},
		{"FOO=1 rg -n x", true},
		{"sort -u names.txt", true},
		{"uniq -c names.txt", true},
		{"find . -name '*.go' -newer go.mod", true},
		{`grep -n "a > b" f`, true},
		{`grep -rn 'needle|other' src`, true},
		{`grep -n '$x' f`, true},
		{`echo \$HOME`, true},
		{"git log \\\n  --oneline", true},
		// Writers and helpers.
		{"git commit -am x", false},
		{"git checkout main", false},
		{"go test ./...", false},
		{"node run.mjs --task 89", false},
		{"awk '{print $1}' f", false},
		{"less f", false},
		{"sed -e p f", false},
		{"sed -i s/a/b/ f.go", false},
		{"sed -n -i 1p f", false},
		{"sed -ni 1p f", false},
		{"sed -n 1p -i f", false},
		{"sort -o out in", false},
		{"sort -uo out in", false},
		{"sort --output=out in", false},
		{"sort --compress-program=gzip in", false},
		{"tree -o out .", false},
		{"git diff --output=x", false},
		{"git diff --ext-diff", false},
		{"rg --pre ./run.sh x", false},
		{"rg -z x", false},
		{"find . -name '*.tmp' -delete", false},
		{"find . -exec rm {} ;", false},
		{"find . -okdir rm {} +", false},
		{"find . -fprint out", false},
		{"uniq in out", false},
		// Quoted, escaped or continued options: checked unquoted.
		{`sort "-o" out in`, false},
		{`sort '-o' out in`, false},
		{`sort \-o out in`, false},
		{`sort -"o" out in`, false},
		{`git diff "--output=x"`, false},
		{`git diff --out'put'=x`, false},
		{`find . "-delete"`, false},
		{`find . -ex\ec rm {} ;`, false},
		{`rg "--pre" ./run.sh x`, false},
		{"sort -\\\no out in", false},
		{"sort \"-\\\no\" out in", false},
		{"git diff --out\\\nput=x", false},
		// Expansion, globs, substitution, redirection, the shell's own syntax.
		{"sort $OPT in", false},
		{"sort ${OPT} in", false},
		{`sort "$OPT" in`, false},
		{"ls *.go", false},
		{"sort -? in", false},
		{"cat [ab].txt", false},
		{"cat a > b", false},
		{"cat a >> b", false},
		{"echo $(rm -rf /tmp/x)", false},
		{`echo "$(rm x)"`, false},
		{"echo \"`rm x`\"", false},
		{"cat <(rm x)", false},
		{"(cd x && ls)", false},
		{"{ ls; }", false},
		{"grep x f & rm f", false},
		{"cat f &", false},
		{"grep x f && rm f", false},
		{`echo 'unclosed`, false},
		{"bash -lc 'ls' extra", false},
		{"x=1", false},
		{"a=b=c", false},
		{";", false},
		{" && ", false},
		{"ls ;; ls", false},
		{"", false},
	}
	for _, c := range cases {
		if got := readOnlyCommand(c.in); got != c.want {
			t.Errorf("readOnlyCommand(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

// Waiting is not repeated work: a sleep, gh's watchers, a loop sleeping
// until a reading command says so. A loop running anything else counts.
func TestWaitCommand(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"sleep 30", true},
		{"sleep 1.5", true},
		{"sleep 2m", true},
		{"gh run watch 123 --repo a/b --exit-status", true},
		{"gh pr checks 3 --repo a/b --watch --interval 60", true},
		{"until grep -q DONE /tmp/run.txt; do sleep 60; done", true},
		{"while ! grep -q DONE f; do sleep 5; done", true},
		{"bash -lc 'until grep -q DONE f; do sleep 60; done'", true},
		{"gh pr checks 3", false},
		{"gh pr checks 3 --repo a/--watch", false},
		{"gh pr checks 3 -- --watch", false},
		{"gh pr checks 3 --watch=true", true},
		{"/bin/bash -lc 'until grep -q DONE f; do sleep 60; done'", true},
		{"/usr/bin/bash -c 'sleep 30'", true},
		{"/bin/zsh -lc 'gh run watch 9'", true},
		{"gh run watch 1 && rm -rf x", false},
		{"until make test; do sleep 5; done", false},
		{"until go test ./...; do sleep 1; done", false},
		{"until grep -q x f; do rm f; sleep 1; done", false},
		{"sleep 5; rm f", false},
		{"sleep $T", false},
		{"", false},
	}
	for _, c := range cases {
		if got := waitCommand(c.in); got != c.want {
			t.Errorf("waitCommand(%q) = %v, want %v", c.in, got, c.want)
		}
	}
	for _, c := range []struct {
		tool agent.Tool
		want bool
	}{
		{agent.Tool{Name: "mcp__papaya__wait_for_agent"}, true},
		{agent.Tool{Name: "mcp__papaya__read_agent", Server: "papaya"}, true},
		{agent.Tool{Name: "wait_for_agent", Server: "papaya"}, true},
		{agent.Tool{Name: "wait_for_agent"}, false},
		{agent.Tool{Name: "wait_for_agent", Server: "other"}, false},
		{agent.Tool{Name: "mcp__other__wait_for_agent"}, false},
		{agent.Tool{Name: "mcp__papaya__wait_for_agent", Server: "other"}, false},
		{agent.Tool{Name: "mcp__papaya__send_message"}, false},
	} {
		if got := papayaWaitTool(c.tool); got != c.want {
			t.Errorf("papayaWaitTool(%+v) = %v, want %v", c.tool, got, c.want)
		}
	}
}
