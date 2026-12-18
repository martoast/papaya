package httpapi

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A long reply's tail starts at a paragraph, never mid-row of a table.
func TestTailBlocks(t *testing.T) {
	long := strings.Repeat("intro words ", 50) + "\n\n| a | b |\n|---|---|\n| supplementary trader discovery | x |\n\nThe end?"
	got := tailBlocks(long, 60)
	require.True(t, strings.HasPrefix(got, "…\n\n"), got)
	require.NotContains(t, got, "ementary")
	require.Contains(t, got, "The end?")
	require.Equal(t, "short", tailBlocks("short", 60))
	one := strings.Repeat("x", 200)
	require.Equal(t, tail(one, 60), tailBlocks(one, 60), "no paragraph to cut at")
}
