package setup

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func linkStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "settings.json"))
	require.NoError(t, err)
	return st
}

func TestLinkURLsAreTailnetHTTPSOnly(t *testing.T) {
	for in, want := range map[string]string{
		"papaya.tail1234.ts.net":              "https://papaya.tail1234.ts.net",
		"https://Papaya.Tail1234.ts.net/":     "https://papaya.tail1234.ts.net",
		"https://papaya.tail1234.ts.net:443":  "https://papaya.tail1234.ts.net",
		"https://papaya.tail1234.ts.net:8443": "https://papaya.tail1234.ts.net:8443",
	} {
		got, err := NormalizeLinkURL(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got, in)
	}
	for _, bad := range []string{
		"http://papaya.tail1234.ts.net", "https://example.com", "https://ts.net", "https://papaya.ts.net",
		"https://papaya.tail1234.ts.net/api", "https://u@papaya.tail1234.ts.net", "https://papaya.tail1234.ts.net?x=1",
		"https://pa_paya.tail1234.ts.net", "",
	} {
		_, err := NormalizeLinkURL(bad)
		require.Error(t, err, bad)
		require.True(t, errors.Is(err, ErrInvalidLink), bad)
	}
}

func TestLinksAreValidatedPinnedAndKept(t *testing.T) {
	st := linkStore(t)
	l, err := st.AddLink(Link{ID: "l1", URL: "papaya.tail1234.ts.net", Owner: "vel@example.com"})
	require.NoError(t, err)
	require.Equal(t, "papaya", l.Label, "the host's first label by default")
	require.Equal(t, "https://papaya.tail1234.ts.net", l.URL)

	_, err = st.AddLink(Link{ID: "l2", URL: "other.tail1234.ts.net", Owner: "x@example.com", Label: "papaya"})
	require.ErrorIs(t, err, ErrInvalidLink, "labels are unique")
	_, err = st.AddLink(Link{ID: "l3", URL: "https://papaya.tail1234.ts.net/", Owner: "x@example.com", Label: "again"})
	require.ErrorIs(t, err, ErrInvalidLink, "one link per hub")
	_, err = st.AddLink(Link{ID: "l4", URL: "x.tail1234.ts.net", Owner: "tag:server"})
	require.ErrorIs(t, err, ErrInvalidLink, "a tag is no person")
	_, err = st.AddLink(Link{ID: "l5", URL: "x.tail1234.ts.net", Owner: "a b@example.com"})
	require.ErrorIs(t, err, ErrInvalidLink)
	_, err = st.AddLink(Link{ID: "l6", URL: "x.tail1234.ts.net", Owner: "x@example.com", Label: "Has Space"})
	require.ErrorIs(t, err, ErrInvalidLink)

	// A pin is taken once; the same node again is fine, another refused.
	require.NoError(t, st.PinLink("l1", "nA", 1))
	require.NoError(t, st.PinLink("l1", "nA", 2))
	require.ErrorIs(t, st.PinLink("l1", "nB", 3), ErrLinkPinned)
	require.NoError(t, st.SetLinkConfirmed("l1", 5))

	again, err := Open(st.path)
	require.NoError(t, err)
	got, ok := again.Link("l1")
	require.True(t, ok)
	require.Equal(t, "nA", got.NodeID)
	require.Equal(t, int64(1), got.PinnedAt)
	require.Equal(t, int64(5), got.ConfirmedAt)

	gone, ok, err := again.RemoveLink("l1")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "papaya", gone.Label)
	require.Empty(t, again.Links())
}

// A hello that finds what was known already rewrites nothing.
func TestLinkConfirmedWritesOnlyChanges(t *testing.T) {
	st := linkStore(t)
	_, err := st.AddLink(Link{ID: "l1", URL: "https://x.tail1234.ts.net", Owner: "x@example.com"})
	require.NoError(t, err)
	require.NoError(t, st.SetLinkConfirmed("l1", 5))
	require.NoError(t, st.PinLink("l1", "nA", 1))
	old := time.Unix(1, 0)
	require.NoError(t, os.Chtimes(st.path, old, old))
	require.NoError(t, st.SetLinkConfirmed("l1", 9))
	require.NoError(t, st.PinLink("l1", "nA", 3))
	fi, err := os.Stat(st.path)
	require.NoError(t, err)
	require.True(t, fi.ModTime().Equal(old), "nothing changed, nothing written")
	l, _ := st.Link("l1")
	require.Equal(t, int64(5), l.ConfirmedAt)
	require.NoError(t, st.SetLinkConfirmed("l1", 0))
	fi, err = os.Stat(st.path)
	require.NoError(t, err)
	require.False(t, fi.ModTime().Equal(old), "a change is written")
}
