package store_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads/memstore"
)

// Media records in every store: kept once per id (a replay records them
// again), every field round-trips, and they go with their thread. In
// SQLite they exist with attachments off (Alex's hub) as well as on.
func TestMediaRecords(t *testing.T) {
	sq, _ := openTestDB(t, "t1", "t2")
	dir := filepath.Join(t.TempDir(), "db")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	off, err := store.OpenSQLiteWithOptions(filepath.Join(dir, "papaya.db"), store.SQLiteOptions{TrustedRoot: filepath.Dir(dir)})
	require.NoError(t, err)
	t.Cleanup(func() { off.Close() })
	mem := memstore.New()
	for _, s := range []store.Store{off, mem} {
		for _, id := range []string{"t1", "t2"} {
			require.NoError(t, s.CreateThread(ctx, agent.Thread{ID: id, Owner: "alice", Machine: "m1", Status: agent.ThreadIdle}))
		}
	}
	for name, s := range map[string]store.Store{"sqlite": sq, "sqlite-attachments-off": off, "memstore": mem} {
		t.Run(name, func(t *testing.T) {
			m := func(id, thread string) agent.MediaFile {
				return agent.MediaFile{
					AttachmentRef: agent.AttachmentRef{ID: id, Kind: agent.AttachImage, Name: "image-1.png", Mime: "image/png", Size: 7},
					ThreadID:      thread, Owner: "alice", ItemID: "i1", Source: agent.MediaFromTool, SHA256: "ab", Path: id, CreatedAt: 5,
				}
			}
			require.NoError(t, s.CreateMedia(ctx, m("med1", "t1")))
			require.NoError(t, s.CreateMedia(ctx, m("med2", "t2")))
			changed := m("med1", "t1")
			changed.Size = 99
			require.NoError(t, s.CreateMedia(ctx, changed), "a second record of an id is no error")
			got, err := s.GetMedia(ctx, "med1")
			require.NoError(t, err)
			require.Equal(t, m("med1", "t1"), got, "the first record is kept, every field round-trips")
			_, err = s.GetMedia(ctx, "med9")
			require.ErrorIs(t, err, store.ErrNotFound)
			paths, err := s.ListMediaPaths(ctx)
			require.NoError(t, err)
			require.Equal(t, map[string]bool{"med1": true, "med2": true}, paths)

			require.NoError(t, s.DeleteThread(ctx, "t1"))
			_, err = s.GetMedia(ctx, "med1")
			require.ErrorIs(t, err, store.ErrNotFound, "media go with their thread")
			paths, err = s.ListMediaPaths(ctx)
			require.NoError(t, err)
			require.Equal(t, map[string]bool{"med2": true}, paths)
		})
	}
}
