package store_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads/memstore"
)

// A Conductor is a thread flag that round-trips; each person has at most
// one live (not archived) Conductor; the ledger is one row per person.
func TestConductorFlagAndLedger(t *testing.T) {
	sq, _ := openTestDB(t)
	for name, s := range map[string]store.Store{"sqlite": sq, "memstore": memstore.New()} {
		t.Run(name, func(t *testing.T) {
			th := func(id, owner string, conductor bool) agent.Thread {
				return agent.Thread{ID: id, Owner: owner, Machine: "m1", Status: agent.ThreadIdle, Conductor: conductor}
			}
			require.NoError(t, s.CreateThread(ctx, th("c1", "alice", true)))
			got, err := s.GetThread(ctx, "c1")
			require.NoError(t, err)
			require.True(t, got.Conductor)
			require.NoError(t, s.CreateThread(ctx, th("p1", "alice", false)))
			got, err = s.GetThread(ctx, "p1")
			require.NoError(t, err)
			require.False(t, got.Conductor)
			require.ErrorIs(t, s.CreateThread(ctx, th("c2", "alice", true)), store.ErrConflict, "a second live Conductor")
			require.NoError(t, s.CreateThread(ctx, th("c3", "bob", true)), "another person's")

			_, _, err = s.GetLedger(ctx, "alice")
			require.ErrorIs(t, err, store.ErrNotFound)
			require.NoError(t, s.PutLedger(ctx, "alice", `{"intents":["a"]}`, 5))
			require.NoError(t, s.PutLedger(ctx, "alice", `{"intents":["b"]}`, 7))
			body, at, err := s.GetLedger(ctx, "alice")
			require.NoError(t, err)
			require.Equal(t, `{"intents":["b"]}`, body)
			require.Equal(t, int64(7), at)
			_, _, err = s.GetLedger(ctx, "bob")
			require.ErrorIs(t, err, store.ErrNotFound)
		})
	}
}
