package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/attach"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/threads"
)

// share_file (papaya-share), the hub's end: the calling thread's agent shows
// its person a picture, a video or an audio file it made. The call comes over the thread's
// own runner connection (the runner checked the agent's process token), so
// the file is the calling thread's and goes to that thread alone.
//
// The hub fetches the file from the thread's machine as the thread's
// account (runner.SSHClient.FetchFile: a regular file, no symlink followed,
// at most 50 MB), decides its type from the bytes (PNG, JPEG, GIF, MP4, and
// audio: Ogg Opus or Vorbis, MP3, WAV, M4A; nothing else, whatever the name
// says), keeps it as media and adds a media
// item to the thread. It is served only by GET /api/media/{id}, inline,
// under a CSP that forbids everything (chat_media.go): never executed.

// shareSlots bounds the shares in flight on the hub: each holds its file
// (up to 50 MB) in memory while it is checked and kept.
var shareSlots = make(chan struct{}, 2)

// shareTypes are what a shared file may be, decided from its bytes.
var shareTypes = attach.ShareTypes

func (b peerBackend) Share(ctx context.Context, me agent.Thread, p, caption string) (peers.ShareResult, error) {
	c := b.s.chat
	if c.opts.Media == nil || c.opts.FetchFile == nil || c.opts.Manager == nil {
		return peers.ShareResult{}, errors.New("sharing files is not available on this hub")
	}
	if _, err := b.ownerScope(me); err != nil {
		return peers.ShareResult{}, err
	}
	select {
	case shareSlots <- struct{}{}:
		defer func() { <-shareSlots }()
	case <-ctx.Done():
		return peers.ShareResult{}, ctx.Err()
	}
	data, err := c.opts.FetchFile(ctx, me, p, MaxShareBytes)
	switch {
	case errors.Is(err, runner.ErrFileTooLarge):
		return peers.ShareResult{}, errors.New("the file is larger than 50 MB")
	case err != nil:
		return peers.ShareResult{}, fmt.Errorf("could not read %s on %s: %s", p, me.MachineName, strings.TrimPrefix(err.Error(), "runner: "))
	case len(data) == 0:
		return peers.ShareResult{}, errors.New("the file is empty")
	}
	mime := attach.ShareType(data)
	if !slices.Contains(shareTypes, mime) {
		return peers.ShareResult{}, fmt.Errorf("the file is %s; only PNG, JPEG, GIF, MP4 and audio (OGG, MP3, WAV, M4A) can be shared", mime)
	}
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return peers.ShareResult{}, err
	}
	id := agent.MediaID(me.ID, "share:"+hex.EncodeToString(rnd[:]), 0)
	name := attach.DisplayName(path.Base(p))
	if err := c.storeMedia(ctx, me.ID, me.Owner, agent.MediaShared, id, "media:"+id, name, mime, bytes.NewReader(data)); err != nil {
		return peers.ShareResult{}, fmt.Errorf("could not keep the file: %v", err)
	}
	ref := agent.AttachmentRef{ID: id, Kind: agent.MediaKind(mime), Name: name, Mime: mime, Size: int64(len(data))}
	if _, err := c.opts.Manager.PostMedia(ctx, me.ID, agent.Media{File: ref, Caption: cleanCaption(caption)}); err != nil {
		if errors.Is(err, threads.ErrNoProcess) {
			return peers.ShareResult{}, errors.New("this chat's agent is not running")
		}
		return peers.ShareResult{}, fmt.Errorf("could not add the file to the chat: %v", err)
	}
	return peers.ShareResult{Name: name, Kind: ref.Kind, Size: ref.Size}, nil
}

// cleanCaption is a caption as shown: one line, no control or format
// characters, at most agent.MaxCaptionRunes.
func cleanCaption(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' {
			r = ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if n == agent.MaxCaptionRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}
