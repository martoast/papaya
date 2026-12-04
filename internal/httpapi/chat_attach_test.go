package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/attach"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
)

// storeRaw records an attachment of thread threadID directly, as an upload
// before files were refused would have left it (the store and the hub's
// directory, no route), and returns it.
func (f *chatFix) storeRaw(threadID, owner, name, mime, kind string, data []byte) agent.Attachment {
	f.t.Helper()
	up, err := f.attachDir.Receive(bytes.NewReader(data), int64(len(data)))
	require.NoError(f.t, err)
	id, err := attach.NewID()
	require.NoError(f.t, err)
	require.NoError(f.t, up.Commit(id))
	a := agent.Attachment{AttachmentRef: agent.AttachmentRef{ID: id, Name: name, Mime: mime, Size: int64(len(data)), Kind: kind},
		ThreadID: threadID, Owner: owner, SHA256: up.SHA256, Path: id, CreatedAt: f.clock.Now().UnixMilli()}
	require.NoError(f.t, f.mem.CreateAttachment(context.Background(), a))
	return a
}

// noLongerAlice removes alice from the team: a policy change after which
// she may see nothing.
func (f *chatFix) noLongerAlice(cookie string) {
	f.t.Helper()
	code, body, _ := f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{{Login: bob, Machines: []string{"bobbox"}}}}, cookie)
	require.Equalf(f.t, http.StatusOK, code, "%s", body)
}

// requireNothingStored: no attachment record, no stored file, no partial.
func (f *chatFix) requireNothingStored() {
	f.t.Helper()
	all, err := f.mem.ListAttachments(context.Background(), store.AttachmentFilter{})
	require.NoError(f.t, err)
	require.Empty(f.t, all, "nothing refused was recorded")
	ents, _ := os.ReadDir(f.attachDir.Root())
	require.Len(f.t, ents, 1, "nothing refused was stored")
	parts, _ := os.ReadDir(filepath.Join(f.attachDir.Root(), ".part"))
	require.Empty(f.t, parts, "no partial file left behind")
}

func redPNG(t *testing.T) []byte { return colourPNG(t, color.NRGBA{R: 255, A: 255}) }

func colourPNG(t *testing.T, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for x := 0; x < 8; x++ {
		for y := 0; y < 8; y++ {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, img))
	return b.Bytes()
}

// upload is one file part (and an optional kind field) in a multipart body.
type upload struct {
	name, ctype, kind string
	data              []byte
	extraFile         bool // a second file part after the first
}

func (u upload) body(t *testing.T) (string, []byte) {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	if u.kind != "" {
		require.NoError(t, mw.WriteField("kind", u.kind))
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, u.name))
	if u.ctype != "" {
		h.Set("Content-Type", u.ctype)
	}
	pw, err := mw.CreatePart(h)
	require.NoError(t, err)
	_, err = pw.Write(u.data)
	require.NoError(t, err)
	if u.extraFile {
		pw, err := mw.CreateFormFile("file", "second.txt")
		require.NoError(t, err)
		_, _ = pw.Write([]byte("two"))
	}
	require.NoError(t, mw.Close())
	return mw.FormDataContentType(), b.Bytes()
}

// postAttachment uploads u to thread threadID as id (with the page's Origin
// unless noOrigin) and returns the status and the decoded answer.
func (f *chatFix) postAttachment(id ident, threadID string, u upload, noOrigin bool) (int, map[string]any) {
	f.t.Helper()
	srv := f.server(id)
	ctype, body := u.body(f.t)
	req, err := http.NewRequest("POST", srv.URL+"/api/threads/"+threadID+"/attachments", bytes.NewReader(body))
	require.NoError(f.t, err)
	req.Header.Set("Content-Type", ctype)
	if !noOrigin {
		req.Header.Set("Origin", srv.URL)
	}
	resp, err := srv.Client().Do(req)
	require.NoError(f.t, err)
	defer resp.Body.Close()
	var out map[string]any
	raw, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func (f *chatFix) mustUpload(id ident, threadID string, u upload) agent.AttachmentRef {
	f.t.Helper()
	code, out := f.postAttachment(id, threadID, u, false)
	require.Equalf(f.t, http.StatusCreated, code, "upload %s: %v", u.name, out)
	raw, _ := json.Marshal(out)
	var ref agent.AttachmentRef
	require.NoError(f.t, json.Unmarshal(raw, &ref))
	return ref
}

func (f *chatFix) waitRun(runID string, status agent.RunStatus) {
	f.t.Helper()
	require.Eventuallyf(f.t, func() bool {
		r, err := f.mem.GetRun(context.Background(), runID)
		return err == nil && r.Status == status
	}, 10*time.Second, 5*time.Millisecond, "run %s never %s", runID, status)
}

func attachFix(t *testing.T) (*chatFix, string, agent.Thread) {
	t.Helper()
	f := newChatFix(t, fixOpts{attachments: true})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	return f, phone, th
}

// An image upload: what is stored, where, and what comes back.
func TestUploadImage(t *testing.T) {
	f, _, th := attachFix(t)
	img := redPNG(t)
	ref := f.mustUpload(rootPhone, th.ID, upload{name: "../../shot.png", ctype: "image/png", data: img})
	require.Equal(t, agent.AttachmentRef{ID: ref.ID, Name: "shot.png", Mime: "image/png", Size: int64(len(img)), Kind: agent.AttachImage}, ref)
	require.True(t, attach.ValidID(ref.ID))

	a, err := f.mem.GetAttachment(context.Background(), ref.ID)
	require.NoError(t, err)
	sum := sha256.Sum256(img)
	require.Equal(t, hex.EncodeToString(sum[:]), a.SHA256)
	require.Equal(t, th.ID, a.ThreadID)
	require.Equal(t, root, a.Owner)
	require.Equal(t, "image/png", a.DeclaredMime)
	require.Equal(t, ref.ID, a.Path, "the file on disk is named by the id, never by the client")
	fi, err := os.Lstat(filepath.Join(f.attachDir.Root(), ref.ID))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	di, err := os.Lstat(f.attachDir.Root())
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), di.Mode().Perm())

	// Nothing else on disk but the id (and the empty partial folder).
	ents, err := os.ReadDir(f.attachDir.Root())
	require.NoError(t, err)
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	require.ElementsMatch(t, []string{".part", ref.ID}, names)
	parts, _ := os.ReadDir(filepath.Join(f.attachDir.Root(), ".part"))
	require.Empty(t, parts)
}

// Hostile names never reach the disk: every stored name is an id.
func TestUploadHostileNames(t *testing.T) {
	f, _, th := attachFix(t)
	img := redPNG(t)
	for _, name := range []string{"../../../../etc/passwd", "/abs/path.png", `..\..\win.png`, "a/../../b.png", ".", "x\x00y.png", "\u202egnp.exe", strings.Repeat("n", 500)} {
		ref := f.mustUpload(rootPhone, th.ID, upload{name: name, ctype: "image/png", data: img})
		require.NotContains(t, ref.Name, "/")
		require.NotContains(t, ref.Name, "\x00")
		require.LessOrEqual(t, len([]rune(ref.Name)), attach.MaxDisplayName)
	}
	ents, err := os.ReadDir(f.attachDir.Root())
	require.NoError(t, err)
	for _, e := range ents {
		require.Truef(t, e.Name() == ".part" || attach.ValidID(e.Name()), "unexpected name on disk %q", e.Name())
	}
	// And nothing above the attachments directory was written.
	parent, err := os.ReadDir(filepath.Dir(f.attachDir.Root()))
	require.NoError(t, err)
	for _, e := range parent {
		require.NotContains(t, e.Name(), "passwd")
		require.NotContains(t, e.Name(), "win.png")
	}
}

// Each refusal has its status and code, and leaves nothing stored. Files
// (anything that is not an image) are refused while they are not carried
// to the machine.
func TestUploadRefusals(t *testing.T) {
	f, _, th := attachFix(t)
	img := redPNG(t)
	big := bytes.Repeat([]byte("a"), agent.MaxImageBytes+1)
	webp := append([]byte("RIFF\x1a\x00\x00\x00WEBPVP8L\x0d\x00\x00\x00\x2f"), make([]byte, 12)...)
	for _, c := range []struct {
		name   string
		u      upload
		as     ident
		thread string
		noOrig bool
		status int
		code   string
	}{
		{"too large", upload{name: "big.png", ctype: "image/png", data: big}, rootPhone, th.ID, false, http.StatusRequestEntityTooLarge, attach.CodeTooLarge},
		{"empty", upload{name: "e.png", data: nil}, rootPhone, th.ID, false, http.StatusBadRequest, attach.CodeEmpty},
		{"a text file", upload{name: "notes.txt", ctype: "text/plain", data: []byte("line one\n")}, rootPhone, th.ID, false, http.StatusUnsupportedMediaType, attach.CodeFilesOff},
		{"an image asked as a file", upload{name: "x.png", ctype: "image/png", kind: "file", data: img}, rootPhone, th.ID, false, http.StatusUnsupportedMediaType, attach.CodeFilesOff},
		{"an svg", upload{name: "x.svg", ctype: "image/svg+xml", data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)}, rootPhone, th.ID, false, http.StatusUnsupportedMediaType, attach.CodeFilesOff},
		{"webp", upload{name: "x.webp", ctype: "image/webp", data: webp}, rootPhone, th.ID, false, http.StatusUnsupportedMediaType, attach.CodeWebP},
		{"wrong type as image", upload{name: "x.bmp", ctype: "image/bmp", data: append([]byte("BM"), make([]byte, 64)...)}, rootPhone, th.ID, false, http.StatusUnsupportedMediaType, attach.CodeNotImage},
		{"a file claiming to be an image", upload{name: "x.png", ctype: "image/png", data: []byte("<html><script>alert(1)</script>")}, rootPhone, th.ID, false, http.StatusUnsupportedMediaType, attach.CodeNotImage},
		{"svg as image", upload{name: "x.svg", ctype: "image/svg+xml", kind: "image", data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)}, rootPhone, th.ID, false, http.StatusUnsupportedMediaType, attach.CodeSVG},
		{"heic", upload{name: "x.heic", ctype: "image/heic", data: []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic")}, rootPhone, th.ID, false, http.StatusUnsupportedMediaType, attach.CodeHEIC},
		{"no origin", upload{name: "x.png", data: img}, rootPhone, th.ID, true, http.StatusForbidden, "forbidden"},
		{"invisible thread", upload{name: "x.png", data: img}, alicePhone, th.ID, false, http.StatusNotFound, "not_found"},
		{"missing thread", upload{name: "x.png", data: img}, rootPhone, "t-nope", false, http.StatusNotFound, "not_found"},
		{"two files", upload{name: "x.png", data: img, extraFile: true}, rootPhone, th.ID, false, http.StatusBadRequest, attach.CodeBadRequest},
		{"bad kind", upload{name: "x.png", kind: "script", data: img}, rootPhone, th.ID, false, http.StatusBadRequest, attach.CodeBadRequest},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out := f.postAttachment(c.as, c.thread, c.u, c.noOrig)
			require.Equalf(t, c.status, code, "%v", out)
			require.Equalf(t, c.code, out["code"], "%v", out)
		})
	}
	f.requireNothingStored()
}

// The thread's total is enforced across uploads.
func TestUploadThreadTotal(t *testing.T) {
	f, _, th := attachFix(t)
	img := redPNG(t)
	// Fill the thread to one byte under what one more image needs.
	require.NoError(t, f.mem.CreateAttachment(context.Background(), agent.Attachment{
		AttachmentRef: agent.AttachmentRef{ID: "att" + strings.Repeat("0", 32), Name: "old", Mime: "image/png", Size: attach.MaxThreadBytes - int64(len(img)), Kind: agent.AttachImage},
		ThreadID:      th.ID, Owner: root, Path: "att" + strings.Repeat("0", 32), CreatedAt: 1,
	}))
	f.mustUpload(rootPhone, th.ID, upload{name: "fits.png", ctype: "image/png", data: img})
	code, out := f.postAttachment(rootPhone, th.ID, upload{name: "over.png", ctype: "image/png", data: img}, false)
	require.Equal(t, http.StatusInsufficientStorage, code, "%v", out)
	require.Equal(t, attach.CodeQuota, out["code"])
}

// Serving: headers, no-store everywhere, visibility, and markup as a
// sandboxed download.
func TestServeAttachment(t *testing.T) {
	f, _, th := attachFix(t)
	img := redPNG(t)
	ref := f.mustUpload(rootPhone, th.ID, upload{name: "shot.png", ctype: "image/png", data: img})
	// Files stored before they were refused are still served safely.
	html := f.storeRaw(th.ID, root, "page.html", "text/html; charset=utf-8", agent.AttachFile, []byte("<html><script>alert(1)</script></html>"))
	svg := f.storeRaw(th.ID, root, "logo.svg", "text/xml; charset=utf-8", agent.AttachFile, []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))

	code, body, resp := f.callOrigin(rootPhone, "GET", "/api/attachments/"+ref.ID, nil, "", false)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, img, body)
	require.Equal(t, "image/png", resp.Header.Get("Content-Type"))
	require.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
	require.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	require.Equal(t, `inline; filename=shot.png`, resp.Header.Get("Content-Disposition"))
	require.NotContains(t, resp.Header.Get("Content-Security-Policy"), "script-src")

	for _, a := range []agent.Attachment{html, svg} {
		code, body, resp := f.callOrigin(rootPhone, "GET", "/api/attachments/"+a.ID, nil, "", false)
		require.Equal(t, http.StatusOK, code)
		require.Contains(t, string(body), "<script>")
		require.Equal(t, "application/octet-stream", resp.Header.Get("Content-Type"), "never served as markup")
		require.True(t, strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment;"), resp.Header.Get("Content-Disposition"))
		require.True(t, strings.HasPrefix(resp.Header.Get("Content-Security-Policy"), "sandbox"), resp.Header.Get("Content-Security-Policy"))
		require.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
		require.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	}

	// A range and a conditional request are answered, and not cached either.
	srv := f.server(rootPhone)
	req, _ := http.NewRequest("GET", srv.URL+"/api/attachments/"+ref.ID, nil)
	req.Header.Set("Range", "bytes=0-3")
	r2, err := srv.Client().Do(req)
	require.NoError(t, err)
	part, _ := io.ReadAll(r2.Body)
	r2.Body.Close()
	require.Equal(t, http.StatusPartialContent, r2.StatusCode)
	require.Equal(t, img[:4], part)
	require.Equal(t, "no-store", r2.Header.Get("Cache-Control"))
	req, _ = http.NewRequest("GET", srv.URL+"/api/attachments/"+ref.ID, nil)
	req.Header.Set("If-None-Match", resp.Header.Get("ETag"))
	r3, err := srv.Client().Do(req)
	require.NoError(t, err)
	r3.Body.Close()
	require.Equal(t, http.StatusNotModified, r3.StatusCode)
	require.Equal(t, "no-store", r3.Header.Get("Cache-Control"))

	// Another caller who may not see the thread gets "not found", exactly
	// as for an id that does not exist.
	for _, path := range []string{"/api/attachments/" + ref.ID, "/api/attachments/att" + strings.Repeat("f", 32), "/api/attachments/..%2f..%2fetc%2fpasswd"} {
		code, body, _ := f.callOrigin(alicePhone, "GET", path, nil, "", false)
		require.Equalf(t, http.StatusNotFound, code, "%s: %s", path, body)
	}
}

// An upload is its uploader's alone until a message refers to it; then
// whoever may see the thread may fetch it.
func TestUnsentUploadIsTheUploadersAlone(t *testing.T) {
	f, _, _ := attachFix(t)
	img := redPNG(t)
	hers := f.createThread(alicePhone, "", map[string]string{"machine": "spare", "cwd": "/work/alice"})
	ref := f.mustUpload(alicePhone, hers.ID, upload{name: "h.png", ctype: "image/png", data: img})
	// The admin sees alice's thread, but not her unsent upload.
	code, _, _ := f.callOrigin(rootPhone, "GET", "/api/attachments/"+ref.ID, nil, "", false)
	require.Equal(t, http.StatusNotFound, code)
	code, _, _ = f.callOrigin(alicePhone, "GET", "/api/attachments/"+ref.ID, nil, "", false)
	require.Equal(t, http.StatusOK, code)

	w := f.dial(alicePhone, dialOpts{})
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": hers.ID, "text": "mine", "attachments": []string{ref.ID}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	code, body, _ := f.callOrigin(rootPhone, "GET", "/api/attachments/"+ref.ID, nil, "", false)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, img, body)
}

// message.send with an image: the item lists it, the agent line carries the
// image block, and no image bytes are stored in the outbox row or the log.
func TestSendWithImage(t *testing.T) {
	f, phone, th := attachFix(t)
	img := redPNG(t)
	imgRef := f.mustUpload(rootPhone, th.ID, upload{name: "shot.png", ctype: "image/png", data: img})

	w := f.dial(rootPhone, dialOpts{cookie: phone})
	require.True(t, w.hello.Capabilities.Attachments)
	require.NotNil(t, w.hello.Capabilities.Limits)
	require.Equal(t, int64(agent.MaxImageBytes), w.hello.Capabilities.Limits.MaxImageBytes)
	require.False(t, w.hello.Capabilities.Limits.Files)

	cmd := map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "what is in this?", "clientId": "send-att-1",
		"attachments": []string{imgRef.ID}}
	w.send(cmd)
	ack := w.ack("send-att-1")
	require.Truef(t, ack.OK, "%s", ack.raw)
	var a agent.Ack
	require.NoError(t, json.Unmarshal(ack.raw, &a))
	f.waitRun(a.RunID, agent.RunCompleted)

	it, err := f.mem.GetItem(context.Background(), a.ItemID)
	require.NoError(t, err)
	var um agent.UserMessage
	require.NoError(t, json.Unmarshal(it.Payload, &um))
	imgRef.Inline = true
	require.Equal(t, []agent.AttachmentRef{imgRef}, um.Attachments)

	// What the agent received: the verified image block first, the text last.
	var line map[string]any
	for _, raw := range f.runners.receivedLines() {
		var m map[string]any
		require.NoError(t, json.Unmarshal(raw, &m))
		if m["type"] == "user" {
			line = m
		}
	}
	require.NotNil(t, line)
	content := line["message"].(map[string]any)["content"].([]any)
	require.Len(t, content, 2)
	require.Equal(t, map[string]any{"type": "image", "source": map[string]any{
		"type": "base64", "media_type": "image/png", "data": base64.StdEncoding.EncodeToString(img)}}, content[0])
	require.Equal(t, map[string]any{"type": "text", "text": "what is in this?"}, content[1])

	// No image bytes in the stored row or in the runner's log.
	b64 := base64.StdEncoding.EncodeToString(img)
	rows, err := f.mem.ListOutbox(context.Background(), th.ID)
	require.NoError(t, err)
	for _, r := range rows {
		require.NotContains(t, string(r.Line), b64[:40])
		if r.Kind == "turn" {
			require.Contains(t, string(r.Line), agent.InlinePlaceholder(strings.TrimPrefix(a.ItemID, th.ID+"/user:"), imgRef.ID))
			require.Equal(t, []string{"/message/content/0/source/data"}, r.Redact)
		}
	}
	for _, l := range f.runners.logLines(th.ID) {
		require.NotContains(t, string(l.Line), b64[:40])
	}
	// Claimed: the sweeper will not touch it, and another message cannot
	// take it.
	stored, err := f.mem.GetAttachment(context.Background(), imgRef.ID)
	require.NoError(t, err)
	require.Equal(t, a.ItemID, stored.MessageID)

	other := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "again", "attachments": []string{imgRef.ID}})
	require.False(t, other.OK)
	require.Equal(t, "conflict", other.Code)

	// A resend of the same command is answered from its receipt.
	w.send(cmd)
	again := w.ack("send-att-1")
	require.Equal(t, ack.raw, again.raw)
}

// A file attachment (one recorded before files were refused) is refused at
// send: nothing is written, claimed or sent to the machine (review finding
// 1: no file crosses to the machine).
func TestSendRefusesAFile(t *testing.T) {
	f, phone, th := attachFix(t)
	file := f.storeRaw(th.ID, root, "notes.txt", "text/plain; charset=utf-8", agent.AttachFile, []byte("remember\n"))
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "read it", "attachments": []string{file.ID}})
	require.Falsef(t, ack.OK, "%s", ack.raw)
	require.Equal(t, "invalid", ack.Code)
	a, err := f.mem.GetAttachment(context.Background(), file.ID)
	require.NoError(t, err)
	require.Empty(t, a.MessageID, "nothing was claimed")
	require.Empty(t, f.outboxKinds(th.ID))
	require.Empty(t, f.runners.receivedLines())
}

// Another thread's or another caller's attachment is refused as missing;
// nothing is written.
func TestSendRefusesForeignAttachments(t *testing.T) {
	f, phone, th := attachFix(t)
	img := redPNG(t)
	th2 := f.createThread(rootPhone, phone, map[string]string{"machine": "box", "cwd": "/work/other"})
	elsewhere := f.mustUpload(rootPhone, th2.ID, upload{name: "x.png", ctype: "image/png", data: img})

	// An upload by another person to a thread both may see (alice's thread,
	// which the admin sees) is not the admin's to send.
	aliceThread := f.createThread(alicePhone, "", map[string]string{"machine": "spare", "cwd": "/work/alice"})
	hers := f.mustUpload(alicePhone, aliceThread.ID, upload{name: "h.png", ctype: "image/png", data: img})

	w := f.dial(rootPhone, dialOpts{cookie: phone})
	for _, c := range []struct {
		thread, att string
	}{{th.ID, elsewhere.ID}, {aliceThread.ID, hers.ID}, {th.ID, "att" + strings.Repeat("1", 32)}} {
		ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": c.thread, "text": "see", "attachments": []string{c.att}})
		require.Falsef(t, ack.OK, "%s", ack.raw)
		require.Equal(t, "not_found", ack.Code)
	}
	for _, id := range []string{elsewhere.ID, hers.ID} {
		a, err := f.mem.GetAttachment(context.Background(), id)
		require.NoError(t, err)
		require.Empty(t, a.MessageID, "nothing was claimed")
	}
	require.Empty(t, f.outboxKinds(th.ID))
}

// The sweeper removes uploads no message refers to after the time to live,
// and keeps the rest.
func TestSweeperRemovesUnsentUploads(t *testing.T) {
	f, phone, th := attachFix(t)
	img := redPNG(t)
	unsent := f.mustUpload(rootPhone, th.ID, upload{name: "old.png", ctype: "image/png", data: img})
	sent := f.mustUpload(rootPhone, th.ID, upload{name: "kept.png", ctype: "image/png", data: img})
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "here", "attachments": []string{sent.ID}})
	require.Truef(t, ack.OK, "%s", ack.raw)

	// Not yet: within the time to live.
	n, err := f.chat.SweepAttachments(context.Background(), f.clock.Now().Add(attach.UnsentTTL-time.Minute))
	require.NoError(t, err)
	require.Zero(t, n)

	f.clock.advance(attach.UnsentTTL + time.Minute)
	n, err = f.chat.SweepAttachments(context.Background(), f.clock.Now())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	_, err = f.mem.GetAttachment(context.Background(), unsent.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = os.Lstat(filepath.Join(f.attachDir.Root(), unsent.ID))
	require.True(t, os.IsNotExist(err), "the file went with its record")
	_, err = f.mem.GetAttachment(context.Background(), sent.ID)
	require.NoError(t, err, "a sent attachment is kept")
	_, err = os.Lstat(filepath.Join(f.attachDir.Root(), sent.ID))
	require.NoError(t, err)

	// A message naming the swept one is refused as missing.
	ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "late", "attachments": []string{unsent.ID}})
	require.Equal(t, "not_found", ack.Code)

	// The thread's removal takes the rest.
	require.NoError(t, f.chat.RemoveThreadAttachments(context.Background(), th.ID))
	left, err := f.mem.ListAttachments(context.Background(), store.AttachmentFilter{ThreadID: th.ID})
	require.NoError(t, err)
	require.Empty(t, left)
	_, err = os.Lstat(filepath.Join(f.attachDir.Root(), sent.ID))
	require.True(t, os.IsNotExist(err))
}

// The sweeper also runs on its ticker, with the Chat's clock.
func TestSweeperRunsOnItsTicker(t *testing.T) {
	f, _, th := attachFix(t)
	ref := f.mustUpload(rootPhone, th.ID, upload{name: "old.png", ctype: "image/png", data: redPNG(t)})
	f.clock.advance(attach.UnsentTTL + time.Minute)
	f.sweepTicks <- time.Time{}
	require.Eventually(t, func() bool {
		_, err := f.mem.GetAttachment(context.Background(), ref.ID)
		return err != nil
	}, 5*time.Second, 5*time.Millisecond)
}

// Review finding 1: an image's stored bytes are read and checked with no
// gate held, before the dispatch gate is asked; the gate is held only
// through the write of the finished line. And a turn the gate refuses (as a
// revocation would) sends no byte of its image, and nothing else of it, to
// the agent.
func TestAttachImageBytesNeverUnderTheGate(t *testing.T) {
	var held, refuse atomic.Bool
	var openedUnder, opened atomic.Int32
	f := newChatFix(t, fixOpts{attachments: true,
		opened: func(string) {
			opened.Add(1)
			if held.Load() {
				openedUnder.Add(1)
			}
		},
		gate: func(_ context.Context, d threads.DispatchInfo) (func(), bool, string) {
			if d.Kind == "turn" && !d.Launch && refuse.Load() {
				return nil, false, threads.ReasonMessageWithdrawn
			}
			held.Store(true)
			return func() { held.Store(false) }, true, ""
		}})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	img := redPNG(t)
	w := f.dial(rootPhone, dialOpts{cookie: phone})

	ref := f.mustUpload(rootPhone, th.ID, upload{name: "a.png", ctype: "image/png", data: img})
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "look", "attachments": []string{ref.ID}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	var a agent.Ack
	require.NoError(t, json.Unmarshal(ack.raw, &a))
	f.waitRun(a.RunID, agent.RunCompleted)
	require.Positive(t, opened.Load(), "the image was read for the line")
	require.Zero(t, openedUnder.Load(), "the image was read while the dispatch gate was held")

	refuse.Store(true)
	blue := colourPNG(t, color.NRGBA{B: 255, A: 255})
	ref2 := f.mustUpload(rootPhone, th.ID, upload{name: "b.png", ctype: "image/png", data: blue})
	ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "withdrawn", "attachments": []string{ref2.ID}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.NoError(t, json.Unmarshal(ack.raw, &a))
	f.waitRun(a.RunID, agent.RunCancelled)
	b64 := base64.StdEncoding.EncodeToString(blue)
	for _, raw := range f.runners.receivedLines() {
		require.NotContains(t, string(raw), b64, "image bytes reached the agent after the gate refused")
		require.NotContains(t, string(raw), "withdrawn", "the refused message reached the agent")
	}
}

// Review finding 3, upload: an upload whose caller loses the thread while
// its bytes are in (here: removed from the team, a policy change) is
// refused at its commit, exactly as a missing thread, and leaves no record
// and no file.
func TestUploadRevokedBeforeCommitLeavesNothing(t *testing.T) {
	f, phone, _ := attachFix(t)
	hers := f.createThread(alicePhone, "", map[string]string{"machine": "spare", "cwd": "/work/alice"})
	paused, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	httpapi.SetBeforeUploadCommit(f.chat, func() {
		once.Do(func() {
			close(paused)
			<-resume
		})
	})
	type result struct {
		code int
		out  map[string]any
	}
	done := make(chan result, 1)
	go func() {
		code, out := f.postAttachment(alicePhone, hers.ID, upload{name: "h.png", ctype: "image/png", data: redPNG(t)}, false)
		done <- result{code, out}
	}()
	select {
	case <-paused:
	case <-time.After(5 * time.Second):
		t.Fatal("the upload never reached its commit")
	}
	f.noLongerAlice(phone)
	close(resume)
	r := <-done
	require.Equalf(t, http.StatusNotFound, r.code, "%v", r.out)
	require.Equal(t, "not_found", r.out["code"])
	f.requireNothingStored()
}

// Review finding 3, download: a download authorised before a revocation
// and held until after it sends a 404 and no byte of the attachment.
func TestDownloadRevokedBeforeServeSendsNoByte(t *testing.T) {
	f, phone, _ := attachFix(t)
	img := redPNG(t)
	hers := f.createThread(alicePhone, "", map[string]string{"machine": "spare", "cwd": "/work/alice"})
	ref := f.mustUpload(alicePhone, hers.ID, upload{name: "h.png", ctype: "image/png", data: img})
	paused, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	httpapi.SetBeforeServe(f.chat, func() {
		once.Do(func() {
			close(paused)
			<-resume
		})
	})
	type result struct {
		code int
		body []byte
		resp *http.Response
	}
	done := make(chan result, 1)
	go func() {
		code, body, resp := f.callOrigin(alicePhone, "GET", "/api/attachments/"+ref.ID, nil, "", false)
		done <- result{code, body, resp}
	}()
	select {
	case <-paused:
	case <-time.After(5 * time.Second):
		t.Fatal("the download never reached its handoff")
	}
	f.noLongerAlice(phone)
	close(resume)
	r := <-done
	require.Equalf(t, http.StatusNotFound, r.code, "%s", r.body)
	require.NotContains(t, string(r.body), string(img[:8]), "a byte of the image went out after the revocation")
	require.Empty(t, r.resp.Header.Get("Content-Disposition"))
	require.Empty(t, r.resp.Header.Get("ETag"))
}

// Review finding 3: after a revocation, plain, range and conditional
// requests are all refused (a person off the team is turned away by the
// tailnet middleware before chat), with nothing a cache could have kept.
func TestDownloadAfterRevocation(t *testing.T) {
	f, phone, _ := attachFix(t)
	img := redPNG(t)
	hers := f.createThread(alicePhone, "", map[string]string{"machine": "spare", "cwd": "/work/alice"})
	ref := f.mustUpload(alicePhone, hers.ID, upload{name: "h.png", ctype: "image/png", data: img})
	code, _, resp := f.callOrigin(alicePhone, "GET", "/api/attachments/"+ref.ID, nil, "", false)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	etag := resp.Header.Get("ETag")
	f.noLongerAlice(phone)
	srv := f.server(alicePhone)
	for name, hdr := range map[string][2]string{"plain": {}, "range": {"Range", "bytes=0-3"}, "conditional": {"If-None-Match", etag}} {
		req, _ := http.NewRequest("GET", srv.URL+"/api/attachments/"+ref.ID, nil)
		if hdr[0] != "" {
			req.Header.Set(hdr[0], hdr[1])
		}
		r, err := srv.Client().Do(req)
		require.NoError(t, err)
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		require.Containsf(t, []int{http.StatusForbidden, http.StatusNotFound}, r.StatusCode, "%s: %s", name, body)
		require.NotContains(t, string(body), string(img[:8]), name)
	}
}
