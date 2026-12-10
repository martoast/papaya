package store_test

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/store"
)

// A decision's pick is kept with its answer and claimed once: only once it
// is answered, for the chat it is about, within its window; a claim is
// returned as it is until settled, never released; releasing the
// reservation, or settling after the picking session ended, drops the
// pick. A database from before the columns existed gains them.
func TestDecisionGrantSQLite(t *testing.T) {
	s, path := openTestDB(t)
	// The table as it was before chosen/grant_*: reopened, it gains them.
	require.NoError(t, s.Close())
	raw, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	for _, c := range []string{"chosen", "grant_used_at", "grant_attempt", "chosen_at", "grant_sent_at", "grant_text", "chosen_until"} {
		_, err := raw.Exec(`ALTER TABLE conductor_decisions DROP COLUMN ` + c)
		require.NoError(t, err)
	}
	require.NoError(t, raw.Close())
	s, err = openTrusted(path)
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })

	id, err := s.AddDecision(ctx, store.Decision{Owner: "alice", Title: "Deploy?", Options: []string{"Deploy", "Wait"}, ChatID: "chat-1", CreatedAt: 1})
	require.NoError(t, err)
	_, ok, err := s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "c0", "t", 0, 5)
	require.NoError(t, err)
	require.False(t, ok, "claimed before it was answered")

	// Reserved then released: the pick goes with the reservation.
	ok, err = s.ReserveDecision(ctx, "alice", id, "Deploy", "Deploy", 1000, "cond", "{}", "r1", 10)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, s.ReleaseDecision(ctx, "alice", id, "r1"))
	d, err := s.GetDecision(ctx, id)
	require.NoError(t, err)
	require.Empty(t, d.Chosen)

	ok, _ = s.ReserveDecision(ctx, "alice", id, "Deploy", "Deploy", 1000, "cond", "{}", "r2", 20)
	require.True(t, ok)
	_, ok, _ = s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "c1", "t", 0, 25)
	require.False(t, ok, "claimed while its answer was still on its way")
	require.NoError(t, s.SettleDecision(ctx, "alice", id, "r2", 30))

	for name, try := range map[string]func() bool{
		"another chat":    func() bool { _, ok, _ := s.ClaimDecisionGrant(ctx, "alice", id, "chat-2", "x", "t", 0, 40); return ok },
		"another owner":   func() bool { _, ok, _ := s.ClaimDecisionGrant(ctx, "bob", id, "chat-1", "x", "t", 0, 40); return ok },
		"past its window": func() bool { _, ok, _ := s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "x", "t", 21, 40); return ok },
		"no attempt":      func() bool { _, ok, _ := s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "", "t", 0, 40); return ok },
	} {
		require.Falsef(t, try(), "claimed for %s", name)
	}
	d, ok, err = s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "c2", "first", 20, 40)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "Deploy", d.Chosen)
	require.Equal(t, int64(20), d.ChosenAt, "the pick's time is the click, not the settlement")
	require.Equal(t, "Deploy?", d.Title)
	d, ok, _ = s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "c3", "second", 0, 41)
	require.True(t, ok)
	require.Equal(t, "c2", d.GrantAttempt, "an unsettled claim is returned as it is")
	require.Equal(t, "first", d.GrantText)
	require.Equal(t, "r2", d.PendingAttempt, "the pick's receipt key stays")
	require.NoError(t, s.SettleDecisionGrant(ctx, "alice", id, "c9", 44))
	_, ok, _ = s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "c4", "", 0, 45)
	require.True(t, ok, "another attempt settled it")
	require.NoError(t, s.SettleDecisionGrant(ctx, "alice", id, "c2", 46))
	_, ok, _ = s.ClaimDecisionGrant(ctx, "alice", id, "chat-1", "c6", "", 0, 47)
	require.False(t, ok, "claimed after it settled")

	// A pick whose answer settles after the picking session ended is dropped.
	id3, _ := s.AddDecision(ctx, store.Decision{Owner: "alice", Title: "Late?", Options: []string{"Yes"}, ChatID: "chat-1", CreatedAt: 1})
	ok, _ = s.ReserveDecision(ctx, "alice", id3, "Yes", "Yes", 60, "cond", "{}", "r", 55)
	require.True(t, ok)
	require.NoError(t, s.SettleDecision(ctx, "alice", id3, "r", 61))
	d, _ = s.GetDecision(ctx, id3)
	require.Empty(t, d.Chosen, "a pick outlived its session")
	// At the session's last millisecond it has already ended (as MayApprove).
	id4, _ := s.AddDecision(ctx, store.Decision{Owner: "alice", Title: "Edge?", Options: []string{"Yes"}, ChatID: "chat-1", CreatedAt: 1})
	ok, _ = s.ReserveDecision(ctx, "alice", id4, "Yes", "Yes", 70, "cond", "{}", "r", 65)
	require.True(t, ok)
	require.NoError(t, s.SettleDecision(ctx, "alice", id4, "r", 70))
	d, _ = s.GetDecision(ctx, id4)
	require.Empty(t, d.Chosen, "kept at the exact end of its session")
	require.Equal(t, "Yes", d.Answer, "the answer itself is kept")

	// An answer with words added keeps no pick.
	id2, _ := s.AddDecision(ctx, store.Decision{Owner: "alice", Title: "Restart?", Options: []string{"Yes"}, ChatID: "chat-1", CreatedAt: 1})
	ok, _ = s.ReserveDecision(ctx, "alice", id2, "Yes. after 5pm", "", 1000, "cond", "{}", "r", 50)
	require.True(t, ok)
	require.NoError(t, s.SettleDecision(ctx, "alice", id2, "r", 51))
	_, ok, _ = s.ClaimDecisionGrant(ctx, "alice", id2, "chat-1", "c", "t", 0, 52)
	require.False(t, ok)
}
