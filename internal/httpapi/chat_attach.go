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
// POST /api/threads/{id}/attachments receives one image, multipart, from
// the Papaya page (Origin checked), for a thread the caller may see. The
// bytes stream to a partial file in the hub's private attachments directory
// (internal/attach): never more than the sniff window in memory, never a
// name from the browser on disk. What the upload is comes from its bytes.
// Only images are accepted: files are not carried to the machine yet
// (docs/chat/progress/attachments.md), so anything else is refused with
// attach.CodeFilesOff. The answer is the AttachmentRef a message.send then
// names.
//
// GET /api/attachments/{id} serves the bytes back to whoever may see the
// thread (an upload no message refers to yet: only to its uploader), with
// the sniffed type, nosniff, Cache-Control: no-store, a disposition, and for
// anything that is not an image a sandboxing content security policy and a
// download: an uploaded HTML or SVG file can never run as a Papaya page.
//
// Authority (review chat-core-b12-e86967a, finding 3). Both routes build
// the caller's authority with Server.authorise, as every chat route does (no
// gate held while a machine is first identified, recorded state under the
// gate's read side). The upload reads and inspects the body with no gate
// held, then commits under the gate's read side after building the
// authority again there and re-checking the thread's visibility: a policy
// transition (which takes the write side) is entirely before the commit, and
// then refuses it, or entirely after it. Nothing but the local rename and the
// store insert happens under the gate. The download hands its headers and
// each chunk of at most 32 KiB to the connection as one bounded write under
// the gate's read side, admitted by a check made under that read side from
// recorded state only, with a write deadline (guardedWriter). The last
// cancellable point of each write is its admission: a revocation completed
// before it means that write, and every later one, never happens; one that
// starts after it waits for that one bounded write. Refused before the
// headers, the answer is a 404 with no byte of the attachment; after, the
// response is cut.
//
// Retention. Nothing is placed on a machine: an image is sent inline in
// the agent's input line, so the only copies are the hub's file and the
// agent's own transcript. An upload no message refers to within
// attach.UnsentTTL is removed by the sweeper (SweepAttachments), and so is a
// stored file whose record is gone: deleting a thread removes its
// attachment rows in the store's transaction (store.DeleteThread), and the
// next sweep removes the files, as it does after a failed removal from disk.
// RemoveThreadAttachments has no production caller yet: it is to be wired
// to chat deletion when that is switched on.

// pilotAttachments switches attachments on for the pilot. The hello frame
// says so only when the Chat also has an attachments directory. It stays
// off until the owner turns it on after the reviewer accepts.
const pilotAttachments = false

// Bounds of the attachment routes.
const (
	// maxUploadsInFlight bounds the uploads the hub receives at once; the
	// page sends at most three at a time per person (04 section 4.5).
	maxUploadsInFlight = 8
	// multipartSlack is what a multipart body may hold beyond the file
	// itself: boundaries, part headers and the kind field.
	multipartSlack = 64 << 10
	// sweepEvery is how often unsent uploads and partial files are swept.
	sweepEvery = 10 * time.Minute
	// downloadRecheck is how long a download's authority is trusted without
	// a policy change before it is built again.
	downloadRecheck = time.Minute
	// serveChunk is the most bytes handed to the connection between two
	// authority checks of a download.
	serveChunk = 32 << 10
)

// AttachmentsSwitchedOn reports whether attachments are switched on, given
// the operator's own switch (ChatOptions.AttachmentsOn,
// PAPAYA_CHAT_ATTACHMENTS): the wiring opens the attachments directory and
// lets the store migrate to the schema with attachments only then.
func AttachmentsSwitchedOn(operator bool) bool { return pilotAttachments || operator }

// attachmentsOn reports whether attachments can be used: switched on, and
// the Chat has somewhere to keep them.
func (c *Chat) attachmentsOn() bool {
	return AttachmentsSwitchedOn(c.opts.AttachmentsOn) && c.opts.Attachments != nil
}

// attachmentLimits are the limits the hello frame tells the page.
func attachmentLimits() *agent.AttachmentLimits {
	return &agent.AttachmentLimits{
		MaxAttachments:   agent.MaxAttachments,
		MaxImageBytes:    agent.MaxImageBytes,
		MaxImageEdge:     agent.MaxImageEdge,
		MaxInlineBytes:   agent.MaxInlineEncodedSize,
		MaxThreadBytes:   attach.MaxThreadBytes,
		UnsentTTLSeconds: int64(attach.UnsentTTL / time.Second),
		ImageTypes:       slices.Clone(agent.ImageTypes),
		Files:            false,
	}
}

// attachAuthority builds the caller's authority for an attachment route.
// ok is false when the refusal was written.
func (s *Server) attachAuthority(w http.ResponseWriter, r *http.Request, f connFacts) (authority, bool) {
	a, err := s.authorise(r.Context(), f, sessionToken(r))
	switch {
	case errors.Is(err, errNoLongerMember):
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return a, false
	case err != nil:
		log.Printf("chat: attachment route: caller: %v", err)
		writeRefusal(w, http.StatusServiceUnavailable, attach.CodeUnavailable, "could not check who is calling; retry")
		return a, false
	}
	return a, true
}

// uploadAttachment is POST /api/threads/{id}/attachments.
//
// The body is multipart with one file part, optionally preceded by a field
// "kind" ("image"; "file" is refused while files are off; absent: decided
// from the bytes). Answers 201 with the agent.AttachmentRef, or a refusal
// with a code (attach.Code*, refusalForbidden, "not_found").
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
	auth, ok := s.attachAuthority(w, r, f)
	if !ok {
		return
	}
	// Visibility first: a thread the caller may not see answers exactly as
	// a missing one, before anything of the body is read.
	t, found, err := s.visibleThread(r.Context(), auth.sc, r.PathValue("id"))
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
	r.Body = http.MaxBytesReader(w, r.Body, agent.MaxImageBytes+multipartSlack)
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
			case attach.WantAuto, attach.WantImage:
				want = strings.TrimSpace(string(v))
			case attach.WantFile:
				writeRefusal(w, http.StatusUnsupportedMediaType, attach.CodeFilesOff, errFilesOff)
				return
			default:
				writeRefusal(w, http.StatusBadRequest, attach.CodeBadRequest, `kind must be "image"`)
				return
			}
			continue
		}
		rawName, declared = part.FileName(), part.Header.Get("Content-Type")
		up, err = c.opts.Attachments.Receive(part, agent.MaxImageBytes)
		part.Close()
		switch {
		case err == nil:
		case errors.Is(err, attach.ErrTooLarge), isTooLarge(err):
			writeRefusal(w, http.StatusRequestEntityTooLarge, attach.CodeTooLarge, fmt.Sprintf("the image is over the %d byte limit", agent.MaxImageBytes))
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
	// Whatever is not committed below leaves no file behind.
	defer up.Discard()
	// One file per request: anything after it is refused, so a request is
	// never half taken.
	if _, err := mr.NextPart(); !errors.Is(err, io.EOF) {
		writeRefusal(w, http.StatusBadRequest, attach.CodeBadRequest, "one file per request")
		return
	}
	v, refusal := attach.Inspect(up, declared, want)
	if refusal == nil && v.Kind != agent.AttachImage {
		refusal = &attach.Refusal{Code: attach.CodeFilesOff, Msg: errFilesOff}
	}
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
	if h := c.beforeUploadCommit; h != nil {
		h()
	}
	a, status, refusal := s.commitUpload(r.Context(), f, sessionToken(r), t.ID, up, v, attach.DisplayName(rawName), declared)
	if refusal != nil {
		writeRefusal(w, status, refusal.Code, refusal.Msg)
		return
	}
	writeJSON(w, http.StatusCreated, a.AttachmentRef)
}

// errFilesOff is the answer to an upload that is not an image.
const errFilesOff = "only images can be attached for now: files are not carried to the machine yet"

// commitUpload makes up an attachment of thread threadID owned by the
// caller, within the thread's and the hub's totals. It runs under the
// gate's read side with the caller's authority built again there and the
// thread's visibility checked again (the top of this file): a caller who
// lost the thread, or chat, since the upload began gets "not found" and
// nothing is recorded or kept. The totals' check and the insert are one
// step under attachMu, so two uploads cannot both pass a total that only
// one of them fits. Lock order: the gate, then attachMu.
func (s *Server) commitUpload(ctx context.Context, f connFacts, token []byte, threadID string, up *attach.Upload, v attach.Verdict, name, declared string) (agent.Attachment, int, *attach.Refusal) {
	c := s.chat
	c.readGate(f.login)
	defer c.gate.RUnlock()
	fresh, err := s.authoriseLocked(ctx, f, token)
	switch {
	case errors.Is(err, errNoLongerMember):
		return agent.Attachment{}, http.StatusNotFound, &attach.Refusal{Code: codeNotFound, Msg: notFoundBody}
	case err != nil:
		log.Printf("chat: commit an attachment: caller: %v", err)
		return agent.Attachment{}, http.StatusServiceUnavailable, &attach.Refusal{Code: attach.CodeUnavailable, Msg: "could not check who is calling; retry"}
	}
	t, found, err := s.visibleThread(ctx, fresh.sc, threadID)
	if err != nil {
		return agent.Attachment{}, http.StatusInternalServerError, &attach.Refusal{Code: attach.CodeUnavailable, Msg: "could not read the thread"}
	}
	if !found {
		return agent.Attachment{}, http.StatusNotFound, &attach.Refusal{Code: codeNotFound, Msg: notFoundBody}
	}
	c.attachMu.Lock()
	defer c.attachMu.Unlock()
	thread, total, err := c.opts.Store.AttachmentBytes(ctx, t.ID)
	if err != nil {
		return agent.Attachment{}, http.StatusInternalServerError, &attach.Refusal{Code: attach.CodeUnavailable, Msg: "could not read the stored attachments"}
	}
	switch {
	case thread+up.Size > attach.MaxThreadBytes:
		return agent.Attachment{}, http.StatusInsufficientStorage, &attach.Refusal{Code: attach.CodeQuota, Msg: fmt.Sprintf(
			"this thread already holds %d bytes of attachments; it may hold %d", thread, int64(attach.MaxThreadBytes))}
	case total+up.Size > attach.MaxHubBytes:
		return agent.Attachment{}, http.StatusInsufficientStorage, &attach.Refusal{Code: attach.CodeQuota, Msg: "this Papaya has no room for more attachments; old unsent ones are removed after a day"}
	}
	unavailable := &attach.Refusal{Code: attach.CodeUnavailable, Msg: "could not store the file"}
	id, err := attach.NewID()
	if err != nil {
		return agent.Attachment{}, http.StatusInternalServerError, unavailable
	}
	a := agent.Attachment{
		AttachmentRef: agent.AttachmentRef{ID: id, Name: name, Mime: v.Mime, Size: up.Size, Kind: v.Kind},
		ThreadID:      t.ID, Owner: f.login, DeclaredMime: clipText(declared, 200), SHA256: up.SHA256,
		Path: id, CreatedAt: c.now().UnixMilli(),
	}
	if err := up.Commit(id); err != nil {
		log.Printf("chat: store an attachment: %v", err)
		return agent.Attachment{}, http.StatusInternalServerError, unavailable
	}
	if err := c.opts.Store.CreateAttachment(ctx, a); err != nil {
		_ = c.opts.Attachments.Remove(id)
		log.Printf("chat: record an attachment: %v", err)
		return agent.Attachment{}, http.StatusInternalServerError, unavailable
	}
	return a, 0, nil
}

// codeNotFound is the code of an answer for a missing (or hidden) thread
// or attachment.
const codeNotFound = "not_found"

// servedFileTypes are the sniffed types a non-image is served with as
// they are; anything else (HTML, XML, SVG, scripts) is served as
// application/octet-stream. All of them are downloads under a sandbox.
var servedFileTypes = []string{"text/plain", "application/pdf", "application/json", "application/zip", "application/x-gzip"}

// mayRead reports whether the caller with scope sc and login may read
// attachment a: it may see a's thread, and an upload no message refers to
// yet is its uploader's alone.
func (s *Server) mayRead(ctx context.Context, sc scope, login string, a agent.Attachment) (bool, error) {
	_, found, err := s.visibleThread(ctx, sc, a.ThreadID)
	if err != nil {
		return false, err
	}
	return found && (a.MessageID != "" || a.Owner == login), nil
}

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
	// Read before the authority is built: a change after this is seen by
	// the checks while serving.
	gen := c.gen.Load()
	auth, ok := s.attachAuthority(w, r, f)
	if !ok {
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
	if may, err := s.mayRead(r.Context(), auth.sc, f.login, a); err != nil {
		writeRefusal(w, http.StatusInternalServerError, attach.CodeUnavailable, "could not read the thread")
		return
	} else if !may {
		writeRefusal(w, http.StatusNotFound, codeNotFound, notFoundBody)
		return
	}
	file, err := c.opts.Attachments.Open(a.Path)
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
	gw := &guardedWriter{w: w, rc: http.NewResponseController(w), timeout: timeout,
		check: s.downloadCheck(r, f, a.ID, gen, c.now()), c: c}
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	// Private bytes: never kept by a browser or a proxy, for a full answer,
	// a range or a 304 alike, so a revocation is never outlived by a cache.
	h.Set("Cache-Control", "no-store")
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
	// empty so it never guesses a type of its own. It writes through gw,
	// which hands the headers and every chunk to the connection under the
	// gate's read side, each after its own check (guardedWriter).
	http.ServeContent(gw, r, "", time.UnixMilli(a.CreatedAt), file)
}

// defaultHandoffTimeout bounds one bounded write of a download (the headers,
// or one chunk) when ChatOptions.SocketWriteTimeout is zero: the longest a
// stalled client can hold the gate's read side, and so delay a revocation.
const defaultHandoffTimeout = 5 * time.Second

// downloadCheck is the authority check of one download of attachment id,
// authorised at generation gen at time at. The caller holds the gate's read
// side, so it reads recorded state only: when the generation moved or
// downloadRecheck passed it builds the authority again with authoriseLocked
// (which refuses to dial) and reads the attachment and its thread from the
// store. It reports whether the caller may still read the attachment.
func (s *Server) downloadCheck(r *http.Request, f connFacts, id string, gen int64, at time.Time) func() bool {
	return s.serveCheck(r, f, gen, at, func(ctx context.Context, sc scope) (bool, error) {
		a, err := s.chat.opts.Store.GetAttachment(ctx, id)
		if err != nil {
			return false, err
		}
		return s.mayRead(ctx, sc, f.login, a)
	})
}

// serveCheck is downloadCheck for any file: may says whether the caller,
// with its current scope, may still read it.
func (s *Server) serveCheck(r *http.Request, f connFacts, gen int64, at time.Time, may func(context.Context, scope) (bool, error)) func() bool {
	c := s.chat
	return func() bool {
		now := c.now()
		g := c.gen.Load()
		if g == gen && now.Sub(at) < downloadRecheck {
			return true
		}
		auth, err := s.authoriseLocked(r.Context(), f, sessionToken(r))
		if err != nil {
			return false
		}
		if ok, err := may(r.Context(), auth.sc); err != nil || !ok {
			return false
		}
		gen, at = g, now
		return true
	}
}

// errRevoked ends a download whose caller may no longer read it.
var errRevoked = errors.New("chat: the caller may no longer read this attachment")

// guardedWriter hands a download to the connection in bounded writes: the
// headers (flushed on their own), then chunks of at most serveChunk bytes,
// each read from disk before it is handed over (ServeContent fills the
// buffer before it calls Write). Every bounded write is one handoff:
//
//   - take the gate's read side;
//   - check the authority (downloadCheck: recorded state only, nothing is
//     dialled and no other I/O is done under the gate);
//   - refused: release the read side and write nothing more of the
//     attachment. Before the headers the answer becomes a 404 with no byte
//     of it; after, the response is cut (its length was announced);
//   - admitted: set a write deadline (SocketWriteTimeout, 5 s by default),
//     write and flush that one header block or chunk, clear the deadline and
//     release the read side.
//
// The first body chunk is checked like every other one, so a revocation
// that lands between the headers and the body stops the body.
//
// Linearisation point, and the last cancellable point of each write: its
// admission, the check under the read side. A revocation takes the write
// side, so it completes entirely before an admission (that write and every
// later one never happen) or waits for the admitted write to return, which
// the deadline bounds. The write side is never requested while the read
// side is held. It does not implement io.ReaderFrom, so the copy goes
// through Write.
type guardedWriter struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	timeout time.Duration
	check   func() bool
	c       *Chat
	// started: the headers were handed off; dead: refused, nothing more is
	// written; n: handoffs attempted (0 is the headers).
	started, dead bool
	n             int
}

func (g *guardedWriter) Header() http.Header { return g.w.Header() }

// handoff runs write, one bounded write to the connection, if the check
// admits it under the gate's read side. ok is false when it was refused, and
// then write did not run.
func (g *guardedWriter) handoff(write func() error) (ok bool, err error) {
	n := g.n
	g.n++
	if h := g.c.beforeServeHandoff; h != nil {
		h(n)
	}
	g.c.gate.RLock()
	defer g.c.gate.RUnlock()
	if !g.check() {
		return false, nil
	}
	if h := g.c.duringServeHandoff; h != nil {
		h(n)
	}
	// A writer that does not support deadlines (ErrNotSupported) is not a
	// network connection, and cannot stall.
	_ = g.rc.SetWriteDeadline(time.Now().Add(g.timeout))
	err = write()
	_ = g.rc.SetWriteDeadline(time.Time{})
	return true, err
}

func (g *guardedWriter) WriteHeader(code int) {
	if g.started || g.dead {
		return
	}
	ok, _ := g.handoff(func() error {
		g.w.WriteHeader(code)
		return g.flush()
	})
	if ok {
		// A failed flush surfaces on the next write.
		g.started = true
		return
	}
	g.dead = true
	h := g.w.Header()
	for _, k := range []string{"Content-Length", "Content-Range", "Content-Disposition", "ETag", "Last-Modified", "Accept-Ranges", "Content-Encoding"} {
		h.Del(k)
	}
	writeRefusal(g.w, http.StatusNotFound, codeNotFound, notFoundBody)
}

func (g *guardedWriter) Write(p []byte) (int, error) {
	if !g.started && !g.dead {
		g.WriteHeader(http.StatusOK)
	}
	if g.dead {
		return 0, errRevoked
	}
	n := 0
	for len(p) > 0 {
		chunk := p[:min(len(p), serveChunk)]
		ok, err := g.handoff(func() error {
			m, err := g.w.Write(chunk)
			n += m
			if err != nil {
				return err
			}
			return g.flush()
		})
		if !ok {
			g.dead = true
			return n, errRevoked
		}
		if err != nil {
			return n, err
		}
		p = p[len(chunk):]
	}
	return n, nil
}

// flush hands what was written to the connection now, so the bytes leave
// within the handoff that admitted them.
func (g *guardedWriter) flush() error {
	if err := g.rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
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
			if _, err := c.SweepMedia(c.ctx, c.now()); err != nil {
				log.Printf("chat: sweep media: %v", err)
			}
		}
	}
}

// RemoveThreadAttachments removes every attachment of a thread from the hub:
// records and files. Nothing calls it in production yet: it is to be wired
// to thread deletion, before the thread's rows go, when chat deletion is
// switched on (until then the sweeper removes the files of a deleted
// thread, whose rows the store's DeleteThread removed). No copy exists on
// the thread's machine: images are sent inline.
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
