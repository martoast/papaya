package store_test

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/store"
)

// A decision's pick is kept with its answer and claimed once: only once it
// is answered, for the chat it is about, within its window; a release frees
// only its own claim; releasing the reservation drops the pick. A database
// from before the columns existed gains them.
func TestDecisionGrantSQLite(t *testing.T) {
	s, path := openTestDB(t)
	// The table as it was before chosen/grant_*: reopened, it gains them.
	require.NoError(t, s.Close())
	raw, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	for _, c := range []string{"chosen", "grant_used_at", "grant_attempt"} {
		_, err := raw.Exec(`ALTER TABLE conductor_decisions DROP COLUMN ` + c)
		require.NoError(t, err)
	}
	require.NoError(t, raw.Close())
	s, err = openTrusted(path)
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })

	id, err := s.AddDecision(ctx, store.Decision{Owner: "alice", Title: "Deploy?", Options: []string{"Deploy", "Wait"}, ChatID: "chat-1", CreatedAt: 1})
	require.NoError(t, err)
	_, ok, err := s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "c0", 0, 5)
	require.NoError(t, err)
	require.False(t, ok, "claimed before it was answered")

	// Reserved then released: the pick goes with the reservation.
	ok, err = s.ReserveDecision(ctx, "alice", id, "Deploy", "Deploy", "cond", "{}", "r1", 10)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, s.ReleaseDecision(ctx, "alice", id, "r1"))
	d, err := s.GetDecision(ctx, id)
	require.NoError(t, err)
	require.Empty(t, d.Chosen)

	ok, _ = s.ReserveDecision(ctx, "alice", id, "Deploy", "Deploy", "cond", "{}", "r2", 20)
	require.True(t, ok)
	_, ok, _ = s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "c1", 0, 25)
	require.False(t, ok, "claimed while its answer was still on its way")
	require.NoError(t, s.SettleDecision(ctx, "alice", id, "r2", 30))

	for name, try := range map[string]func() bool{
		"another chat":    func() bool { _, ok, _ := s.ClaimDecisionGrant(ctx, "alice", id, "chat-2", "x", 0, 40); return ok },
		"another owner":   func() bool { _, ok, _ := s.ClaimDecisionGrant(ctx, "bob", id, "chat-1", "x", 0, 40); return ok },
		"past its window": func() bool { _, ok, _ := s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "x", 31, 40); return ok },
		"no attempt":      func() bool { _, ok, _ := s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "", 0, 40); return ok },
	} {
		require.Falsef(t, try(), "claimed for %s", name)
	}
	d, ok, err = s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "c2", 30, 40)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "Deploy", d.Chosen)
	require.Equal(t, "Deploy?", d.Title)
	_, ok, _ = s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "c3", 0, 41)
	require.False(t, ok, "claimed twice")
	require.NoError(t, s.ReleaseDecisionGrant(ctx, "alice", id, "c3"))
	_, ok, _ = s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "c4", 0, 42)
	require.False(t, ok, "another claim's release freed it")
	require.NoError(t, s.ReleaseDecisionGrant(ctx, "alice", id, "c2"))
	_, ok, _ = s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "c5", 0, 43)
	require.True(t, ok, "its own release did not free it")

	// An answer with words added keeps no pick.
	id2, _ := s.AddDecision(ctx, store.Decision{Owner: "alice", Title: "Restart?", Options: []string{"Yes"}, ChatID: "chat-1", CreatedAt: 1})
	ok, _ = s.ReserveDecision(ctx, "alice", id2, "Yes. after 5pm", "", "cond", "{}", "r", 50)
	require.True(t, ok)
	require.NoError(t, s.SettleDecision(ctx, "alice", id2, "r", 51))
	_, ok, _ = s.ClaimDecisionGrant(ctx, "alice", id2, "chat-1", "c", 0, 52)
	require.False(t, ok)
}
