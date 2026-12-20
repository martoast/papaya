package httpapi

// Media: pictures and videos an agent produced, shown in its thread (proof
// of work). Two sources: images cut out of tool results by the adapters
// (agent.ToolImages, stored through threads.Config.StoreMedia) and files an
// agent shares with papaya-share (chat_peers_share.go).
//
// The bytes live in their own directory (ChatOptions.Media), one file per
// agent.MediaID, with a row in the store's media table; they never enter a
// thread row, an event or a log. GET /api/media/{id} serves them to whoever
// may see the thread, with the attachment route's checks: no-store, nosniff,
// a CSP that forbids everything, and only an allowlisted picture or video
// type, inline; anything else is never served. Video answers ranges
// (http.ServeContent).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/attach"
	"github.com/martoast/papaya/internal/store"
)

// MediaTypes are the only types a media file is stored or served as.
var MediaTypes = append([]string{"image/png", "image/jpeg", "image/gif", "image/webp", "video/mp4", "audio/ogg", "audio/mpeg", "audio/wav", "audio/mp4"}, attach.DocTypes...)

// StoreMedia keeps blob b as media of thread threadID (owner its owner) from
// source (agent.MediaFrom*). Storing an id already kept does nothing: a
// replayed log stores the same blobs again.
func (c *Chat) StoreMedia(ctx context.Context, threadID, owner, source string, b agent.Blob) error {
	return c.storeMedia(ctx, threadID, owner, source, b.ID, b.ItemID, b.Name, b.Mime, bytes.NewReader(b.Data))
}

func (c *Chat) storeMedia(ctx context.Context, threadID, owner, source, id, itemID, name, mime string, r io.Reader) error {
	dir := c.opts.Media
	if dir == nil {
		return errors.New("chat: media are off")
	}
	if !agent.ValidMediaID(id) {
		return fmt.Errorf("chat: %q is not a media id", id)
	}
	if !slices.Contains(MediaTypes, mime) {
		return fmt.Errorf("chat: media type %q is not allowed", mime)
	}
	if _, err := c.opts.Store.GetMedia(ctx, id); err == nil {
		return nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	up, err := dir.Receive(r, MaxShareBytes)
	if err != nil {
		return err
	}
	defer up.Discard()
	// A file under the id with no row: an earlier store stopped between
	// the two. The id names these bytes alone, so it is replaced.
	if err := dir.Remove(id); err != nil {
		return err
	}
	if err := up.Commit(id); err != nil {
		return err
	}
	m := agent.MediaFile{
		AttachmentRef: agent.AttachmentRef{ID: id, Kind: agent.MediaKind(mime), Name: name, Mime: mime, Size: up.Size},
		ThreadID:      threadID, Owner: owner, ItemID: itemID, Source: source,
		SHA256: up.SHA256, Path: id, CreatedAt: c.now().UnixMilli(),
	}
	if err := c.opts.Store.CreateMedia(ctx, m); err != nil {
		_ = dir.Remove(id)
		return err
	}
	return nil
}

// MaxShareBytes is the most one media file may be (papaya-share's cap; tool
// images are capped lower by the adapters, agent.MaxToolImageBytes).
const MaxShareBytes = 50 << 20

// SweepMedia removes media files no record names (their thread was deleted:
// the rows go with it), once old enough that no store can still be between
// writing a file and recording it, and the partial files a crash left.
func (c *Chat) SweepMedia(ctx context.Context, now time.Time) (int, error) {
	dir := c.opts.Media
	if dir == nil {
		return 0, nil
	}
	if _, err := dir.SweepParts(now.Add(-attach.PartTTL)); err != nil {
		return 0, err
	}
	files, err := dir.Stored()
	if err != nil {
		return 0, err
	}
	known, err := c.opts.Store.ListMediaPaths(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for id, mod := range files {
		if known[id] || mod.After(now.Add(-attach.PartTTL)) {
			continue
		}
		if err := dir.Remove(id); err == nil {
			n++
		}
	}
	return n, nil
}

// mayReadMedia: media belong to their thread's items, so whoever may see
// the thread may see them.
func (s *Server) mayReadMedia(ctx context.Context, sc scope, m agent.MediaFile) (bool, error) {
	_, found, err := s.visibleThread(ctx, sc, m.ThreadID)
	return found, err
}

// getMedia is GET /api/media/{id}.
func (s *Server) getMedia(w http.ResponseWriter, r *http.Request) {
	c := s.chat
	if c.opts.Media == nil {
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return
	}
	f, ok := factsOf(r)
	if !ok {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	gen := c.gen.Load()
	auth, ok := s.attachAuthority(w, r, f)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !agent.ValidMediaID(id) {
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return
	}
	m, err := c.opts.Store.GetMedia(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return
	}
	if err != nil {
		writeRefusal(w, http.StatusInternalServerError, attach.CodeUnavailable, "could not read the media")
		return
	}
	if may, err := s.mayReadMedia(r.Context(), auth.sc, m); err != nil {
		writeRefusal(w, http.StatusInternalServerError, attach.CodeUnavailable, "could not read the thread")
		return
	} else if !may || !slices.Contains(MediaTypes, m.Mime) {
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return
	}
	file, err := c.opts.Media.Open(m.Path)
	if err != nil {
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return
	}
	defer file.Close()
	if h := c.beforeServe; h != nil {
		h()
	}
	timeout := c.opts.SocketWriteTimeout
	if timeout <= 0 {
		timeout = defaultHandoffTimeout
	}
	check := s.serveCheck(r, f, gen, c.now(), func(ctx context.Context, sc scope) (bool, error) {
		return s.mayReadMedia(ctx, sc, m)
	})
	gw := &guardedWriter{w: w, rc: http.NewResponseController(w), timeout: timeout, check: check, c: c}
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("ETag", `"`+m.SHA256+`"`)
	h.Set("Content-Type", m.Mime)
	how := "inline"
	if agent.MediaKind(m.Mime) == "file" {
		// A document is downloaded, never opened in Papaya's own origin.
		how = "attachment"
	}
	h.Set("Content-Disposition", disposition(how, m.Name))
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	http.ServeContent(gw, r, "", time.UnixMilli(m.CreatedAt), file)
}
