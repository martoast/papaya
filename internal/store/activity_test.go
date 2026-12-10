package store_test

import (
	"database/sql"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads/memstore"
)

// The Conductor's activity feed in every store: newest first, per owner,
// paged by id, cut to the newest ConductorActivityKeep lines of each owner;
// the last brief per owner; a push subscription's time zone.
func TestConductorActivity(t *testing.T) {
	sq, _ := openTestDB(t)
	for name, s := range map[string]store.Store{"sqlite": sq, "memstore": memstore.New()} {
		t.Run(name, func(t *testing.T) {
			add := func(owner string, at int64, text string) int64 {
				id, err := s.AddConductorActivity(ctx, store.ConductorActivity{Owner: owner, At: at, Kind: "acted", ChatID: "th-1", ChatName: "builder", Text: text})
				require.NoError(t, err)
				return id
			}
			list := func(f store.ActivityFilter) []string {
				got, err := s.ListConductorActivity(ctx, f)
				require.NoError(t, err)
				var out []string
				for _, a := range got {
					out = append(out, a.Owner+":"+a.Text)
				}
				return out
			}
			require.Empty(t, list(store.ActivityFilter{Owner: "alice"}))
			a1 := add("alice", 10, "one")
			add("bob", 11, "bob's")
			a2 := add("alice", 12, "two")
			a3 := add("alice", 13, "three")
			require.Less(t, a1, a2)
			require.Equal(t, []string{"alice:three", "alice:two", "alice:one"}, list(store.ActivityFilter{Owner: "alice"}))
			require.Equal(t, []string{"alice:two"}, list(store.ActivityFilter{Owner: "alice", Before: a3, Limit: 1}))
			require.Equal(t, []string{"alice:three", "alice:two"}, list(store.ActivityFilter{Owner: "alice", SinceAt: 10}))
			require.Equal(t, []string{"bob:bob's"}, list(store.ActivityFilter{Owner: "bob"}))

			got, err := s.ListConductorActivity(ctx, store.ActivityFilter{Owner: "alice", Limit: 1})
			require.NoError(t, err)
			require.Equal(t, store.ConductorActivity{ID: a3, Owner: "alice", At: 13, Kind: "acted", ChatID: "th-1", ChatName: "builder", Text: "three"}, got[0])

			// Past the cap the oldest go; Bob's line is untouched.
			for i := range store.ConductorActivityKeep {
				add("alice", int64(100+i), fmt.Sprint(i))
			}
			all := list(store.ActivityFilter{Owner: "alice"})
			require.Len(t, all, store.ConductorActivityKeep)
			require.Equal(t, "alice:0", all[len(all)-1])
			require.Equal(t, []string{"bob:bob's"}, list(store.ActivityFilter{Owner: "bob"}))
			// A new id is never one pruned.
			require.Greater(t, add("alice", 9999, "last"), a3)

			at, err := s.GetBriefAt(ctx, "alice")
			require.NoError(t, err)
			require.Zero(t, at)
			require.NoError(t, s.PutBriefAt(ctx, "alice", 5))
			require.NoError(t, s.PutBriefAt(ctx, "alice", 7))
			at, err = s.GetBriefAt(ctx, "alice")
			require.NoError(t, err)
			require.EqualValues(t, 7, at)

			sub := store.PushSubscription{Login: "alice", Endpoint: "https://p/tz", P256dh: "k", Auth: "a", Label: "x", CreatedAt: 1, TZ: "Europe/Madrid"}
			require.NoError(t, s.PutPushSubscription(ctx, sub))
			sub.TZ = "America/Mexico_City"
			require.NoError(t, s.PutPushSubscription(ctx, sub))
			subs, err := s.ListPushSubscriptions(ctx, "alice")
			require.NoError(t, err)
			require.Equal(t, "America/Mexico_City", subs[0].TZ)
		})
	}
}

// The Conductor's timers in every store: pending ones per owner soonest
// first, due ones across owners, fired once, cancelled only by their owner.
func TestConductorTimers(t *testing.T) {
	sq, _ := openTestDB(t)
	for name, s := range map[string]store.Store{"sqlite": sq, "memstore": memstore.New()} {
		t.Run(name, func(t *testing.T) {
			add := func(owner string, at int64, text string) int64 {
				id, err := s.AddConductorTimer(ctx, store.ConductorTimer{Owner: owner, At: at, Text: text, CreatedAt: 1})
				require.NoError(t, err)
				return id
			}
			late := add("alice", 300, "late")
			early := add("alice", 100, "early")
			bobs := add("bob", 150, "bob's")
			mine, err := s.ListConductorTimers(ctx, "alice")
			require.NoError(t, err)
			require.Len(t, mine, 2)
			require.Equal(t, "early", mine[0].Text)
			due, err := s.DueConductorTimers(ctx, 200, 200)
			require.NoError(t, err)
			require.Len(t, due, 2, "early and bob's")
			ok, err := s.ClaimConductorTimer(ctx, early, 200, 200)
			require.NoError(t, err)
			require.True(t, ok)
			ok, _ = s.ClaimConductorTimer(ctx, early, 201, 150)
			require.False(t, ok, "claimed twice while the claim holds")
			due, _ = s.DueConductorTimers(ctx, 250, 150)
			require.Len(t, due, 1, "a held claim is not due")
			// The claim went stale (no delivery recorded): due again.
			due, _ = s.DueConductorTimers(ctx, 299, 250)
			require.Len(t, due, 2, "a stale claim is due again")
			ok, _ = s.ClaimConductorTimer(ctx, early, 299, 250)
			require.True(t, ok, "a stale claim can be taken")
			ok, err = s.DeliveredConductorTimer(ctx, early, 200, 401)
			require.NoError(t, err)
			require.False(t, ok, "an old claim settles nothing after it was taken over")
			ok, err = s.DeliveredConductorTimer(ctx, early, 299, 401)
			require.NoError(t, err)
			require.True(t, ok)
			due, _ = s.DueConductorTimers(ctx, 1000, 1000)
			require.Len(t, due, 2, "delivered is not due (late and bob's are)")
			ok, _ = s.CancelConductorTimer(ctx, "alice", bobs)
			require.False(t, ok, "cancelled another owner's timer")
			ok, _ = s.CancelConductorTimer(ctx, "alice", late)
			require.True(t, ok)
			mine, _ = s.ListConductorTimers(ctx, "alice")
			require.Empty(t, mine, "fired and cancelled ones are not pending")
		})
	}
}

// A timer table made before deliveries were recorded gets delivered_at at
// open, and its timers work.
func TestTimersTableFromBeforeDeliveries(t *testing.T) {
	s, path := openTestDB(t)
	require.NoError(t, s.Close())
	db, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)
	_, err = db.Exec(`DROP INDEX IF EXISTS idx_conductor_timers_pending`)
	require.NoError(t, err)
	_, err = db.Exec(`ALTER TABLE conductor_timers DROP COLUMN delivered_at`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	db, err = sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO conductor_timers (owner, at, text, created_at, fired_at) VALUES ('alice', 5, 'old, fired', 1, 6)`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	s2, err := openTrusted(path)
	require.NoError(t, err)
	t.Cleanup(func() { s2.Close() })
	due, err := s2.DueConductorTimers(ctx, 1000, 1000)
	require.NoError(t, err)
	require.Empty(t, due, "a timer fired before deliveries were recorded is not due again")
	id, err := s2.AddConductorTimer(ctx, store.ConductorTimer{Owner: "alice", At: 10, Text: "x", CreatedAt: 1})
	require.NoError(t, err)
	ok, err := s2.ClaimConductorTimer(ctx, id, 20, 20)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = s2.DeliveredConductorTimer(ctx, id, 20, 21)
	require.NoError(t, err)
	require.True(t, ok)
	due, err = s2.DueConductorTimers(ctx, 1000, 1000)
	require.NoError(t, err)
	require.Empty(t, due)
}

// Score events count once per (kind, key), ever; a correction and its rule
// are kept together.
func TestScoresAndCorrections(t *testing.T) {
	sq, _ := openTestDB(t)
	for name, s := range map[string]store.Store{"sqlite": sq, "memstore": memstore.New()} {
		t.Run(name, func(t *testing.T) {
			ok, err := s.AddScore(ctx, "alice", "decided", "req-1", 100)
			require.NoError(t, err)
			require.True(t, ok)
			ok, _ = s.AddScore(ctx, "alice", "decided", "req-1", 900)
			require.False(t, ok, "counted twice")
			_, _ = s.AddScore(ctx, "alice", "goal-met", "t1#5", 200)
			_, _ = s.AddScore(ctx, "bob", "decided", "req-2", 150)
			n, err := s.CountScores(ctx, "alice", 0, 1000)
			require.NoError(t, err)
			require.Equal(t, map[string]int{"decided": 1, "goal-met": 1}, n)
			n, _ = s.CountScores(ctx, "alice", 150, 1000)
			require.Equal(t, map[string]int{"goal-met": 1}, n, "by time")

			fresh, err := s.RecordCorrection(ctx, "alice", "item-1", true, `{"intents":[],"standing":[],"aliases":{},"agents":{},"proposals":["x"]}`, 300)
			require.NoError(t, err)
			require.True(t, fresh)
			fresh, _ = s.RecordCorrection(ctx, "alice", "item-1", false, `{"other":true}`, 400)
			require.False(t, fresh, "the same source twice")
			body, _, err := s.GetLedger(ctx, "alice")
			require.NoError(t, err)
			require.Contains(t, body, "proposals", "the first one's ledger, not the refused second's")
			n, _ = s.CountScores(ctx, "alice", 250, 1000)
			require.Equal(t, map[string]int{"correction": 1, "repeat": 1}, n)
		})
	}
}
