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
	// From here every answer says something of that chat (its name, what
	// it shared, even that it shared nothing): its handoff is checked again
	// under the gate (HandleMCPGuarded), against this policy version (Sol,
	// conductor-plus-745aa3b 2).
	info, ok := ctx.Value(mcpGuardKey{}).(*mcpGuardInfo)
	if !ok {
		return nil, errors.New("this can only be answered through a guarded answer")
	}
	*info = mcpGuardInfo{set: true, owner: me.Owner, policy: sc.policy, source: me.ID, target: tg.chat.ID}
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
		if k := agent.MediaKind(mf.Mime); k == "audio" {
			out = append(out, peers.TextBlock(fmt.Sprintf("%s (a %s audio file of %d KB: you cannot listen to it)", label, mf.Mime, mf.Size/1024)))
			continue
		} else if k == "file" {
			out = append(out, peers.TextBlock(fmt.Sprintf("%s (a %s file of %d KB, given to the person as a download)", label, mf.Mime, mf.Size/1024)))
			continue
		} else if k != "image" {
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
	return out, nil
}
