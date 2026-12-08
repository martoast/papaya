package store_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

func waitWake(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for store change wake signal")
	}
}

func assertNoWake(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal("unexpected store change wake signal")
	default:
	}
}

func TestSQLiteWatchChangesPostCommit(t *testing.T) {
	s, _ := openTestDB(t)
	ch, stop := s.WatchChanges()
	defer stop()

	// CreateThread signals after commit.
	th := agent.Thread{
		ID:       "th-watch-1",
		Owner:    "alice",
		Name:     "watch-1",
		Machine:  "box",
		SSHUser:  "dev",
		Cwd:      "/w",
		Agent:    agent.KindClaude,
		PermMode: agent.ModeAuto,
		Status:   agent.ThreadIdle,
	}
	require.NoError(t, s.CreateThread(ctx, th))
	waitWake(t, ch)

	// Failed/conflicting write does not signal.
	require.ErrorIs(t, s.CreateThread(ctx, th), store.ErrConflict)
	assertNoWake(t, ch)

	// CommitBatch signals after commit.
	title := "updated"
	_, err := s.CommitBatch(ctx, th.ID, store.Batch{
		ThreadPatch: &store.ThreadPatch{Title: &title},
		Events:      []agent.Event{{ThreadID: th.ID, Kind: agent.EventThread, Payload: []byte(`{}`)}},
	})
	require.NoError(t, err)
	waitWake(t, ch)

	// AppendEvent signals after commit.
	_, err = s.AppendEvent(ctx, agent.Event{ThreadID: th.ID, Kind: agent.EventThread, Payload: []byte(`{}`)})
	require.NoError(t, err)
	waitWake(t, ch)

	// BumpPolicyVersion signals after commit.
	_, err = s.BumpPolicyVersion(ctx)
	require.NoError(t, err)
	waitWake(t, ch)

	// DeleteThread signals after commit.
	require.NoError(t, s.DeleteThread(ctx, th.ID))
	waitWake(t, ch)

	// Coalescing: multiple commits without draining never block.
	for range 5 {
		_, err = s.BumpPolicyVersion(ctx)
		require.NoError(t, err)
	}
	waitWake(t, ch)
	assertNoWake(t, ch)

	// stop is idempotent and prevents further signals.
	stop()
	stop()
	_, err = s.BumpPolicyVersion(ctx)
	require.NoError(t, err)
	assertNoWake(t, ch)
}
