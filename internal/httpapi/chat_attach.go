package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/attach"
	"github.com/martoast/papaya/internal/store"
)

// Attachments, the hub side (docs/chat/04-chat-ui.md section 4.5).
//
// POST /api/threads/{id}/attachments receives one file, multipart, from the
// Papaya page (Origin checked), for a thread the caller may see. The bytes
// stream to a partial file in the hub's private attachments directory
// (internal/attach): never more than the sniff window in memory, never a
// name from the browser on disk. What the upload is comes from its bytes;
// the limits and the thread's and hub's totals are enforced here, and the
// answer is the AttachmentRef a message.send then names.
//
// GET /api/attachments/{id} serves the bytes back to whoever may see the
// thread (an upload no message refers to yet: only to its uploader), with
// the sniffed type, nosniff, a disposition, and for anything that is not
// an image a sandboxing content security policy and a download: an
// uploaded HTML or SVG file can never run as a Papaya page.
//
// An upload no message refers to within attach.UnsentTTL is removed by the
// sweeper (SweepAttachments), and RemoveThreadAttachments removes a
// thread's.

// pilotAttachments switches attachments on for the pilot. The hello frame
// says so only when the Chat also has an attachments directory.
const pilotAttachments = true

// Bounds of the upload route.
const (
	// maxUploadsInFlight bounds the uploads the hub receives at once; the
	// page sends at most three at a time per person (04 section 4.5).
	maxUploadsInFlight = 8
	// multipartSlack is what a multipart body may hold beyond the file
	// itself: boundaries, part headers and the kind field.
	multipartSlack = 64 << 10
	// sweepEvery is how often unsent uploads and partial files are swept.
	sweepEvery = 10 * time.Minute
)

// attachmentsOn reports whether attachments can be used: switched on, and
// the Chat has somewhere to keep them.
func (c *Chat) attachmentsOn() bool {
	return pilotAttachments && c.opts.Attachments != nil
}

// attachmentLimits are the limits the hello frame tells the page.
func attachmentLimits() *agent.AttachmentLimits {
	return &agent.AttachmentLimits{
		MaxAttachments:   agent.MaxAttachments,
		MaxImageBytes:    agent.MaxImageBytes,
		MaxImageEdge:     agent.MaxImageEdge,
		MaxInlineBytes:   agent.MaxInlineEncodedSize,
		MaxFileBytes:     agent.MaxFileBytes,
		MaxMessageFiles:  agent.MaxMessageFileBytes,
		MaxThreadBytes:   attach.MaxThreadBytes,
		UnsentTTLSeconds: int64(attach.UnsentTTL / time.Second),
		ImageTypes:       slices.Clone(agent.ImageTypes),
	}
}

// uploadAttachment is POST /api/threads/{id}/attachments.
//
// The body is multipart with one file part, optionally preceded by a field
// "kind" ("image" or "file"; absent: decided from the bytes). Answers 201
// with the agent.AttachmentRef, or a refusal with a code
// (attach.Code*, refusalForbidden, "not_found").
func (s *Server) uploadAttachment(w http.ResponseWriter, r *http.Request) {
	c := s.chat
	if !c.attachmentsOn() {
		writeRefusal(w, http.StatusServiceUnavailable, attach.CodeUnavailable, errAttachmentsUnavailable)
		return
	}
	f, ok := factsOf(r)
	if !ok {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	sc, err := s.scopeFor(f)
	if err != nil {
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return
	}
	// Visibility first: a thread the caller may not see answers exactly as
	// a missing one, before anything of the body is read.
	t, found, err := s.visibleThread(r.Context(), sc, r.PathValue("id"))
	if err != nil {
		writeRefusal(w, http.StatusInternalServerError, attach.CodeUnavailable, "could not read the thread")
		return
	}
	if !found {
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return
	}
	select {
	case c.uploadSlots <- struct{}{}:
		defer func() { <-c.uploadSlots }()
	default:
		writeRefusal(w, http.StatusTooManyRequests, attach.CodeUnavailable, "too many uploads at once; retry in a moment")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, agent.MaxFileBytes+multipartSlack)
	mr, err := r.MultipartReader()
	if err != nil {
		writeRefusal(w, http.StatusBadRequest, attach.CodeBadRequest, "expected a multipart body")
		return
	}
	want := attach.WantAuto
	var up *attach.Upload
	var declared, rawName string
	for up == nil {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			writeRefusal(w, http.StatusBadRequest, attach.CodeBadRequest, "no file part in the request")
			return
		}
		if err != nil {
			writeRefusal(w, http.StatusBadRequest, attach.CodeBadRequest, "malformed multipart body")
			return
		}
		if part.FileName() == "" {
			if part.FormName() != "kind" {
				part.Close()
				writeRefusal(w, http.StatusBadRequest, attach.CodeBadRequest, "unexpected field "+fmt.Sprintf("%q", clipText(part.FormName(), 40)))
				return
			}
			v, _ := io.ReadAll(io.LimitReader(part, 16))
			part.Close()
			switch strings.TrimSpace(string(v)) {
			case attach.WantAuto, attach.WantImage, attach.WantFile:
				want = strings.TrimSpace(string(v))
			default:
				writeRefusal(w, http.StatusBadRequest, attach.CodeBadRequest, `kind must be "image" or "file"`)
				return
			}
			continue
		}
		rawName, declared = part.FileName(), part.Header.Get("Content-Type")
		up, err = c.opts.Attachments.Receive(part, agent.MaxFileBytes)
		part.Close()
		switch {
		case err == nil:
		case errors.Is(err, attach.ErrTooLarge), isTooLarge(err):
			writeRefusal(w, http.StatusRequestEntityTooLarge, attach.CodeTooLarge, fmt.Sprintf("the file is over the %d byte limit", agent.MaxFileBytes))
			return
		case errors.Is(err, attach.ErrEmpty):
			writeRefusal(w, http.StatusBadRequest, attach.CodeEmpty, "the file is empty")
			return
		case err != nil:
			log.Printf("chat: receive an attachment for thread %s: %v", t.ID, err)
			writeRefusal(w, http.StatusBadRequest, attach.CodeBadRequest, "the upload broke off")
			return
		}
	}
	defer up.Discard()
	// One file per request: anything after it is refused, so a request is
	// never half taken.
	if _, err := mr.NextPart(); !errors.Is(err, io.EOF) {
		writeRefusal(w, http.StatusBadRequest, attach.CodeBadRequest, "one file per request")
		return
	}
	v, refusal := attach.Inspect(up, declared, want)
	if refusal != nil {
		status := http.StatusUnsupportedMediaType
		switch refusal.Code {
		case attach.CodeTooLarge:
			status = http.StatusRequestEntityTooLarge
		case attach.CodeImageSize:
			status = http.StatusUnprocessableEntity
		}
		writeRefusal(w, status, refusal.Code, refusal.Msg)
		return
	}
	a, refusal := c.storeUpload(r.Context(), t, f.login, up, v, attach.DisplayName(rawName), declared)
	if refusal != nil {
		status := http.StatusInsufficientStorage
		if refusal.Code != attach.CodeQuota {
			status = http.StatusInternalServerError
		}
		writeRefusal(w, status, refusal.Code, refusal.Msg)
		return
	}
	writeJSON(w, http.StatusCreated, a.AttachmentRef)
}

// storeUpload makes up an attachment of thread t owned by owner, within the
// thread's and the hub's totals. The check and the insert are one step
// under attachMu, so two uploads cannot both pass a total that only one of
// them fits.
func (c *Chat) storeUpload(ctx context.Context, t agent.Thread, owner string, up *attach.Upload, v attach.Verdict, name, declared string) (agent.Attachment, *attach.Refusal) {
	c.attachMu.Lock()
	defer c.attachMu.Unlock()
	thread, total, err := c.opts.Store.AttachmentBytes(ctx, t.ID)
	if err != nil {
		return agent.Attachment{}, &attach.Refusal{Code: attach.CodeUnavailable, Msg: "could not read the stored attachments"}
	}
	switch {
	case thread+up.Size > attach.MaxThreadBytes:
		return agent.Attachment{}, &attach.Refusal{Code: attach.CodeQuota, Msg: fmt.Sprintf(
			"this thread already holds %d bytes of attachments; it may hold %d", thread, int64(attach.MaxThreadBytes))}
	case total+up.Size > attach.MaxHubBytes:
		return agent.Attachment{}, &attach.Refusal{Code: attach.CodeQuota, Msg: "this Papaya has no room for more attachments; old unsent ones are removed after a day"}
	}
	id, err := attach.NewID()
	if err != nil {
		return agent.Attachment{}, &attach.Refusal{Code: attach.CodeUnavailable, Msg: "could not store the file"}
	}
	a := agent.Attachment{
		AttachmentRef: agent.AttachmentRef{ID: id, Name: name, Mime: v.Mime, Size: up.Size, Kind: v.Kind},
		ThreadID:      t.ID, Owner: owner, DeclaredMime: clipText(declared, 200), SHA256: up.SHA256,
		Path: id, CreatedAt: c.now().UnixMilli(),
	}
	if err := up.Commit(id); err != nil {
		log.Printf("chat: store an attachment: %v", err)
		return agent.Attachment{}, &attach.Refusal{Code: attach.CodeUnavailable, Msg: "could not store the file"}
	}
	if err := c.opts.Store.CreateAttachment(ctx, a); err != nil {
		_ = c.opts.Attachments.Remove(id)
		log.Printf("chat: record an attachment: %v", err)
		return agent.Attachment{}, &attach.Refusal{Code: attach.CodeUnavailable, Msg: "could not store the file"}
	}
	return a, nil
}

// codeNotFound is the code of an answer for a missing (or hidden) thread
// or attachment.
const codeNotFound = "not_found"

// servedFileTypes are the sniffed types a non-image is served with as
// they are; anything else (HTML, XML, SVG, scripts) is served as
// application/octet-stream. All of them are downloads under a sandbox.
var servedFileTypes = []string{"text/plain", "application/pdf", "application/json", "application/zip", "application/x-gzip"}

// getAttachment is GET /api/attachments/{id}.
func (s *Server) getAttachment(w http.ResponseWriter, r *http.Request) {
	c := s.chat
	if !c.attachmentsOn() {
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return
	}
	f, ok := factsOf(r)
	if !ok {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	sc, err := s.scopeFor(f)
	if err != nil {
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return
	}
	id := r.PathValue("id")
	if !attach.ValidID(id) {
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return
	}
	a, err := c.opts.Store.GetAttachment(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return
	}
	if err != nil {
		writeRefusal(w, http.StatusInternalServerError, attach.CodeUnavailable, "could not read the attachment")
		return
	}
	if _, found, err := s.visibleThread(r.Context(), sc, a.ThreadID); err != nil {
		writeRefusal(w, http.StatusInternalServerError, attach.CodeUnavailable, "could not read the thread")
		return
	} else if !found || (a.MessageID == "" && a.Owner != f.login) {
		// An upload no message refers to yet is its uploader's alone.
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return
	}
	file, err := c.opts.Attachments.Open(a.Path)
	if err != nil {
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return
	}
	defer file.Close()
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, max-age=3600")
	h.Set("ETag", `"`+a.SHA256+`"`)
	if a.Kind == agent.AttachImage && slices.Contains(agent.ImageTypes, a.Mime) {
		h.Set("Content-Type", a.Mime)
		h.Set("Content-Disposition", disposition("inline", a.Name))
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	} else {
		typ := "application/octet-stream"
		if base, _, _ := strings.Cut(a.Mime, ";"); slices.Contains(servedFileTypes, base) {
			typ = a.Mime
		}
		h.Set("Content-Type", typ)
		h.Set("Content-Disposition", disposition("attachment", a.Name))
		h.Set("Content-Security-Policy", "sandbox; default-src 'none'; frame-ancestors 'none'")
	}
	// ServeContent answers ranges and conditional requests; the name is
	// empty so it never guesses a type of its own.
	http.ServeContent(w, r, "", time.UnixMilli(a.CreatedAt), file)
}

// disposition is a Content-Disposition with the display name, encoded as
// RFC 6266 asks (filename* for anything beyond plain ASCII).
func disposition(kind, name string) string {
	if v := mime.FormatMediaType(kind, map[string]string{"filename": name}); v != "" {
		return v
	}
	return kind
}

// SweepAttachments removes what no one will use: uploads no message refers
// to that are older than attach.UnsentTTL at now, partial uploads older
// than attach.PartTTL, and stored files with no record (a crash between
// storing a file and recording it, or a record removed whose file was
// not). It returns how many attachments it removed. A send that claims an
// upload while it is swept wins or loses as one: the record is removed only
// while unclaimed, and the file only after its record.
func (c *Chat) SweepAttachments(ctx context.Context, now time.Time) (int, error) {
	dir := c.opts.Attachments
	if dir == nil {
		return 0, nil
	}
	if _, err := dir.SweepParts(now.Add(-attach.PartTTL)); err != nil {
		log.Printf("chat: sweep partial uploads: %v", err)
	}
	old, err := c.opts.Store.ListAttachments(ctx, store.AttachmentFilter{UnclaimedBefore: now.Add(-attach.UnsentTTL).UnixMilli()})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, a := range old {
		switch err := c.opts.Store.DeleteAttachment(ctx, a.ID, true); {
		case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrNotFound):
			continue // claimed by a message meanwhile, or gone
		case err != nil:
			return n, err
		}
		if err := dir.Remove(a.Path); err != nil {
			log.Printf("chat: remove attachment %s: %v", a.ID, err)
		}
		n++
	}
	// Files with no record, once old enough that no upload can still be
	// between storing and recording them.
	files, err := dir.Stored()
	if err != nil {
		return n, err
	}
	for id, mod := range files {
		if mod.After(now.Add(-attach.PartTTL)) {
			continue
		}
		if _, err := c.opts.Store.GetAttachment(ctx, id); errors.Is(err, store.ErrNotFound) {
			_ = dir.Remove(id)
		}
	}
	return n, nil
}

// runSweeper sweeps attachments on every tick until the Chat closes.
func (c *Chat) runSweeper() {
	defer c.bg.Done()
	t := c.opts.NewSweepTicker(sweepEvery)
	defer t.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-t.C():
			if _, err := c.SweepAttachments(c.ctx, c.now()); err != nil {
				log.Printf("chat: sweep attachments: %v", err)
			}
		}
	}
}

// RemoveThreadAttachments removes every attachment of a thread from the hub:
// records and files. Thread deletion calls it before the thread's rows go
// (this branch has no route that deletes a thread yet). The copies placed
// on the thread's machine live in its attachments directory there, which
// runner.SSHClient.RemoveState removes with the runner's state.
func (c *Chat) RemoveThreadAttachments(ctx context.Context, threadID string) error {
	if threadID == "" {
		return errors.New("chat: no thread")
	}
	all, err := c.opts.Store.ListAttachments(ctx, store.AttachmentFilter{ThreadID: threadID})
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range all {
		if err := c.opts.Store.DeleteAttachment(ctx, a.ID, false); err != nil && !errors.Is(err, store.ErrNotFound) {
			errs = append(errs, err)
			continue
		}
		if dir := c.opts.Attachments; dir != nil {
			if err := dir.Remove(a.Path); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
