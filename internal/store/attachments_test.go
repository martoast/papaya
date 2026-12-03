package store_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads/memstore"
)

// The attachment rules every store keeps: a claim is made in the batch of
// its message, only for an attachment of that thread and owner that no
// other command claimed; a refused claim refuses the whole batch; the
// sweeper's delete never removes a claimed attachment.
func TestAttachmentClaimsAndSweepRules(t *testing.T) {
	sq, _ := openTestDB(t, "t1", "t2")
	mem := memstore.New()
	for _, id := range []string{"t1", "t2"} {
		require.NoError(t, mem.CreateThread(ctx, agent.Thread{ID: id, Owner: "alice", Machine: "m1", Status: agent.ThreadIdle}))
	}
	for name, s := range map[string]store.Store{"sqlite": sq, "memstore": mem} {
		t.Run(name, func(t *testing.T) { attachmentRules(t, s) })
	}
}

func attachmentRules(t *testing.T, s store.Store) {
	att := func(id, thread, owner string, size, at int64) agent.Attachment {
		return agent.Attachment{
			AttachmentRef: agent.AttachmentRef{ID: id, Name: id + ".txt", Mime: "text/plain", Size: size, Kind: agent.AttachFile},
			ThreadID:      thread, Owner: owner, DeclaredMime: "text/plain", SHA256: "ab", Path: id, CreatedAt: at,
		}
	}
	require.NoError(t, s.CreateAttachment(ctx, att("a1", "t1", "alice", 10, 100)))
	require.NoError(t, s.CreateAttachment(ctx, att("a2", "t1", "alice", 20, 200)))
	require.NoError(t, s.CreateAttachment(ctx, att("a3", "t2", "alice", 30, 300)))
	require.NoError(t, s.CreateAttachment(ctx, att("a4", "t1", "bob", 40, 400)))
	require.ErrorIs(t, s.CreateAttachment(ctx, att("a1", "t1", "alice", 1, 1)), store.ErrConflict)

	got, err := s.GetAttachment(ctx, "a1")
	require.NoError(t, err)
	require.Equal(t, att("a1", "t1", "alice", 10, 100), got, "every field round-trips")

	thread, total, err := s.AttachmentBytes(ctx, "t1")
	require.NoError(t, err)
	require.Equal(t, int64(70), thread)
	require.Equal(t, int64(100), total)

	item := func(id string) agent.Item {
		return agent.Item{ID: id, Type: agent.ItemUserMessage, Status: agent.ItemCompleted, Payload: []byte(`{"text":"x","intent":"turn","sender":{"kind":"human"}}`)}
	}
	claim := func(id, owner, msg, client string) store.AttachmentClaim {
		return store.AttachmentClaim{ID: id, Owner: owner, MessageID: msg, ClientID: client, RemotePath: "/m/" + id}
	}
	refused := func(why string, c store.AttachmentClaim, threadID string) {
		_, err := s.CommitBatch(ctx, threadID, store.Batch{Items: []agent.Item{item("i-" + why)}, Attachments: []store.AttachmentClaim{c}})
		require.ErrorIsf(t, err, store.ErrConflict, why)
		_, err = s.GetItem(ctx, "i-"+why)
		require.ErrorIsf(t, err, store.ErrNotFound, "%s: nothing of the batch applied", why)
	}
	refused("another thread's", claim("a3", "alice", "i1", "c1"), "t1")
	refused("another owner's", claim("a4", "alice", "i1", "c1"), "t1")
	refused("missing", claim("nope", "alice", "i1", "c1"), "t1")
	refused("no message", claim("a1", "alice", "", "c1"), "t1")

	_, err = s.CommitBatch(ctx, "t1", store.Batch{Items: []agent.Item{item("i1")}, Attachments: []store.AttachmentClaim{claim("a1", "alice", "i1", "c1"), claim("a2", "alice", "i1", "c1")}})
	require.NoError(t, err)
	got, err = s.GetAttachment(ctx, "a1")
	require.NoError(t, err)
	require.Equal(t, "i1", got.MessageID)
	require.Equal(t, "c1", got.ClientID)
	require.Equal(t, "/m/a1", got.RemotePath)
	require.True(t, got.Sent)

	refused("claimed by another command", claim("a1", "alice", "i2", "c2"), "t1")
	// The same command, resent after its receipt is gone, may claim again.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{Items: []agent.Item{item("i3")}, Attachments: []store.AttachmentClaim{claim("a2", "alice", "i3", "c1")}})
	require.NoError(t, err)

	// The sweeper sees and removes unclaimed attachments only.
	old, err := s.ListAttachments(ctx, store.AttachmentFilter{UnclaimedBefore: 1000})
	require.NoError(t, err)
	var ids []string
	for _, a := range old {
		ids = append(ids, a.ID)
	}
	require.Equal(t, []string{"a3", "a4"}, ids, "oldest first, claimed ones left out")
	old, err = s.ListAttachments(ctx, store.AttachmentFilter{UnclaimedBefore: 350})
	require.NoError(t, err)
	require.Len(t, old, 1, "only those created before the cutoff")
	err = s.DeleteAttachment(ctx, "a1", true)
	require.True(t, errors.Is(err, store.ErrConflict), "a claimed attachment is never swept: %v", err)
	require.NoError(t, s.DeleteAttachment(ctx, "a3", true))
	require.ErrorIs(t, s.DeleteAttachment(ctx, "a3", true), store.ErrNotFound)

	mine, err := s.ListAttachments(ctx, store.AttachmentFilter{ThreadID: "t1"})
	require.NoError(t, err)
	require.Len(t, mine, 3)
	require.NoError(t, s.DeleteAttachment(ctx, "a1", false), "thread removal deletes claimed ones too")
}
