package threads

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// titleMax is the longest generated title, in characters, its ellipsis
// included.
const titleMax = 60

var (
	// mdLink is a Markdown link or image: its text is kept.
	mdLink = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	// mdLead is what Markdown puts before a line's text: a heading, a quote,
	// a list or task marker.
	mdLead = regexp.MustCompile(`^(?:#{1,6}\s+|>\s*|[-*+]\s+(?:\[[ xX]\]\s+)?|\d{1,3}[.)]\s+)+`)
	// mdEmphasis are the emphasis and code markers dropped from the text.
	mdEmphasis = strings.NewReplacer("`", "", "**", "", "__", "", "~~", "")
	// slashCommand is a leading command word, as in "/review"; a path such as
	// "/etc/hosts" has a second slash and is kept.
	slashCommand = regexp.MustCompile(`^/[A-Za-z][\w:-]*$`)
	// mention is a leading @-mention, with the comma or colon after it.
	mention = regexp.MustCompile(`^@[\w.-]+[,:]?$`)
)

// titleFrom is the generated title of a thread whose first message is text
// (agent.Thread.Title, 03-data-model): its first line with text, without
// Markdown or code-fence markers, control characters, or the slash-commands
// and @-mentions it starts with, whitespace collapsed, and cut at a word
// boundary to at most titleMax characters with an ellipsis when cut. It is ""
// when no letter, digit or other symbol (an emoji, say) remains: the thread
// then has no title.
func titleFrom(text string) string {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			continue // a fence line: the code inside it may still say something
		}
		if t := titleLine(line); t != "" {
			return t
		}
	}
	return ""
}

// titleLine is titleFrom for one line.
func titleLine(line string) string {
	line = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			return ' '
		}
		return r
	}, line)
	line = strings.Join(strings.Fields(line), " ")
	line = mdLead.ReplaceAllString(line, "")
	line = mdLink.ReplaceAllString(line, "$1")
	line = strings.Join(strings.Fields(mdEmphasis.Replace(line)), " ")
	if !printable(line) {
		return ""
	}
	words := strings.Fields(line)
	i := 0
	for i < len(words) && (slashCommand.MatchString(words[i]) || mention.MatchString(words[i])) {
		i++
	}
	// A message that is only a command keeps it: "/review" says more than
	// nothing.
	if rest := strings.Join(words[i:], " "); printable(rest) {
		line = rest
	}
	return cutTitle(line)
}

// printable reports whether s has a letter, a digit or an other symbol.
func printable(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.So, r)
	})
}

// cutTitle cuts s to at most titleMax characters, at the last space that
// leaves room for the ellipsis, or inside a word only when there is none
// past the first third (a long word, or a script written without spaces).
func cutTitle(s string) string {
	r := []rune(s)
	if len(r) <= titleMax {
		return s
	}
	keep := r[:titleMax-1]
	if sp := lastSpace(keep); sp >= titleMax/3 {
		keep = keep[:sp]
	}
	cut := strings.TrimRightFunc(string(keep), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r)
	})
	if !printable(cut) {
		cut = strings.TrimRightFunc(string(keep), unicode.IsSpace)
	}
	return cut + "…"
}

func lastSpace(r []rune) int {
	for i := len(r) - 1; i >= 0; i-- {
		if r[i] == ' ' {
			return i
		}
	}
	return -1
}
