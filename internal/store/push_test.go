package store_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads/memstore"
)

// Push subscriptions in every store: one row per endpoint, listed per
// login, a re-subscribe keeps its age, a browser handed to another login
// moves, and a login deletes only its own.
func TestPushSubscriptions(t *testing.T) {
	sq, _ := openTestDB(t)
	dir := filepath.Join(t.TempDir(), "db")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	off, err := store.OpenSQLiteWithOptions(filepath.Join(dir, "papaya.db"), store.SQLiteOptions{TrustedRoot: filepath.Dir(dir)})
	require.NoError(t, err)
	t.Cleanup(func() { off.Close() })
	for name, s := range map[string]store.Store{"sqlite": sq, "sqlite-attachments-off": off, "memstore": memstore.New()} {
		t.Run(name, func(t *testing.T) {
			sub := func(login, ep string, at int64) store.PushSubscription {
				return store.PushSubscription{Login: login, Endpoint: ep, P256dh: "k-" + ep, Auth: "a-" + ep, Label: "Safari on iPhone", CreatedAt: at}
			}
			list := func(login string) []store.PushSubscription {
				got, err := s.ListPushSubscriptions(ctx, login)
				require.NoError(t, err)
				return got
			}
			require.Empty(t, list("alice"))
			require.NoError(t, s.PutPushSubscription(ctx, sub("alice", "https://p/2", 20)))
			require.NoError(t, s.PutPushSubscription(ctx, sub("alice", "https://p/1", 10)))
			require.NoError(t, s.PutPushSubscription(ctx, sub("bob", "https://p/3", 5)))
			require.Equal(t, []store.PushSubscription{sub("alice", "https://p/1", 10), sub("alice", "https://p/2", 20)}, list("alice"))

			// The same browser again with new keys: the keys change, its age stays.
			again := sub("alice", "https://p/1", 99)
			again.Auth = "new"
			require.NoError(t, s.PutPushSubscription(ctx, again))
			got := list("alice")
			require.Len(t, got, 2)
			require.Equal(t, "new", got[0].Auth)
			require.EqualValues(t, 10, got[0].CreatedAt)

			// Another login subscribes the same browser: it is theirs now.
			require.NoError(t, s.PutPushSubscription(ctx, sub("bob", "https://p/2", 30)))
			require.Len(t, list("alice"), 1)
			require.Equal(t, []store.PushSubscription{sub("bob", "https://p/3", 5), sub("bob", "https://p/2", 30)}, list("bob"))

			// Alice cannot delete Bob's; deleting a missing one is fine.
			require.NoError(t, s.DeletePushSubscription(ctx, "alice", "https://p/2"))
			require.Len(t, list("bob"), 2)
			require.NoError(t, s.DeletePushSubscription(ctx, "alice", "https://p/none"))
			require.NoError(t, s.DeletePushSubscription(ctx, "bob", "https://p/2"))
			require.Equal(t, []store.PushSubscription{sub("bob", "https://p/3", 5)}, list("bob"))
		})
	}
}
