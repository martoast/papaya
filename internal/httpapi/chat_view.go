package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/peers"
)

// view_shared (Alex, 2026-12-10: the Conductor had to judge Kiru's video
// blind): the Conductor looks at what an agent shared in its chat (share_file:
// screenshots, frames, recordings). Pictures come back as images it can see;
// a video is described, and the Conductor asks the agent for frames.

// Limits of one look.
const (
	viewMaxItems      = 4
	viewMaxImageBytes = 4 << 20  // one picture
	viewMaxTotalBytes = 12 << 20 // all of them
)

// ViewShared is the Conductor's view_shared: the newest count files name
// shared in its chat, newest first.
func (b peerBackend) ViewShared(ctx context.Context, me agent.Thread, name string, count int) ([]peers.ContentBlock, error) {
	if !me.Conductor {
		return nil, errNotConductor
	}
	sc, err := b.ownerScope(me)
	if err != nil {
		return nil, err
	}
	c := b.s.chat
	if c.opts.Media == nil {
		return nil, errors.New("shared files are not kept on this hub")
	}
	tg, err := b.resolve(ctx, sc, "chat:"+strings.TrimPrefix(strings.TrimSpace(name), "chat:"))
	if err != nil {
		return nil, err
	}
	if tg.chat == nil {
		return nil, errors.New("only chats share files; a terminal tab does not")
	}
	if count <= 0 || count > viewMaxItems {
		count = min(max(count, 1), viewMaxItems)
	}
	snap, err := c.opts.Store.Snapshot(ctx, tg.chat.ID, 400)
	if err != nil {
		return nil, errors.New("could not read that chat; retry")
	}
	var shared []agent.Media
	for i := len(snap.Items) - 1; i >= 0 && len(shared) < count; i-- {
		it := snap.Items[i]
		if it.Type != agent.ItemMedia {
			continue
		}
		var m agent.Media
		if json.Unmarshal(it.Payload, &m) == nil && m.File.ID != "" {
			shared = append(shared, m)
		}
	}
	who := peers.ThreadName(*tg.chat)
	if len(shared) == 0 {
		return []peers.ContentBlock{peers.TextBlock(who + " has shared no pictures or videos in its chat. Ask it to share what you need to see with share_file (frames of a video as pictures).")}, nil
	}
	out := []peers.ContentBlock{peers.TextBlock(fmt.Sprintf("The newest %d file(s) %s shared, newest first:", len(shared), who))}
	total := 0
	for i, m := range shared {
		label := fmt.Sprintf("%d. %s", i+1, m.File.Name)
		if m.Caption != "" {
			label += ": " + m.Caption
		}
		mf, err := c.opts.Store.GetMedia(ctx, m.File.ID)
		if err != nil || mf.ThreadID != tg.chat.ID {
			out = append(out, peers.TextBlock(label+" (no longer kept)"))
			continue
		}
		if agent.MediaKind(mf.Mime) != "image" {
			out = append(out, peers.TextBlock(fmt.Sprintf("%s (a %s video of %d KB: you cannot watch it; ask %s to share a few frames as pictures)", label, mf.Mime, mf.Size/1024, who)))
			continue
		}
		if mf.Size > viewMaxImageBytes {
			out = append(out, peers.TextBlock(label+" (too large to show here; ask for a smaller picture)"))
			continue
		}
		f, err := c.opts.Media.Open(mf.Path)
		if err != nil {
			out = append(out, peers.TextBlock(label+" (could not be read)"))
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, viewMaxImageBytes+1))
		f.Close()
		if err != nil || len(data) > viewMaxImageBytes {
			out = append(out, peers.TextBlock(label+" (could not be read)"))
			continue
		}
		if total+len(data) > viewMaxTotalBytes {
			// The bytes actually read count, not the recorded size (Sol,
			// conductor-plus-882fdcf 4).
			out = append(out, peers.TextBlock(label+" (over this look's size limit; ask for fewer or smaller pictures)"))
			continue
		}
		total += len(data)
		out = append(out, peers.TextBlock(label), peers.ImageBlock(base64.StdEncoding.EncodeToString(data), mf.Mime))
	}
	// Access may have changed while the files were read (the owner removed,
	// the chat deleted or no longer theirs): checked again before any byte
	// is handed back (finding 4).
	// Under the gate's read side with the policy version unchanged since
	// the files were chosen: a removal or a change of who may see what
	// takes the write side and raises the version, so it is either before
	// this check (refused) or after the answer left (Sol,
	// conductor-plus-7884b82 2).
	c.readGate(me.Owner)
	defer c.gate.RUnlock()
	if v, err := c.opts.Store.PolicyVersion(ctx); err != nil || v != sc.policy {
		return nil, errors.New("access changed while the files were read; ask again")
	}
	sc2, err := b.ownerScope(me)
	if err != nil {
		return nil, err
	}
	// The asking Conductor too: still its owner's live Conductor.
	if src, err := c.opts.Store.GetThread(ctx, me.ID); err != nil || !src.Conductor || src.Owner != me.Owner || src.ArchivedAt != 0 || src.DeletingAt != 0 {
		return nil, errors.New("this chat is no longer the Conductor")
	}
	cs, err := b.chats(ctx, sc2)
	if err != nil {
		return nil, errors.New("could not check that chat; retry")
	}
	still := false
	for _, t := range cs {
		if t.ID == tg.chat.ID {
			still = true
		}
	}
	if !still {
		return nil, errors.New("that chat is no longer yours to see")
	}
	return out, nil
}
