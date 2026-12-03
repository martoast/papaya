package httpapi_test

import (
	"bytes"
	"cmp"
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
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/attach"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
)

// fakeMachine is the manager's threads.Attachments in these tests: the
// hub's real attachments directory, and a machine that keeps placed files in
// memory.
type fakeMachine struct {
	dir *attach.Dir

	mu       sync.Mutex
	files    map[string][]byte // "<thread>/<name>" -> bytes
	placed   []string
	unplaced []string
	dirs     int
}

const machineHome = "/home/dev/.local/state/papaya/attachments/"

func (m *fakeMachine) Open(name string) (io.ReadCloser, error) { return m.dir.Open(name) }

func (m *fakeMachine) RemoteDir(_ context.Context, _ runner.Target, threadID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dirs++
	return machineHome + threadID, nil
}

func (m *fakeMachine) Place(_ context.Context, _ runner.Target, threadID, name string, size int64, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if int64(len(data)) != size {
		return fmt.Errorf("fake machine: %d bytes, want %d", len(data), size)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[threadID+"/"+name] = data
	m.placed = append(m.placed, threadID+"/"+name)
	return nil
}

func (m *fakeMachine) Unplace(_ context.Context, _ runner.Target, threadID, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.files, threadID+"/"+name)
	m.unplaced = append(m.unplaced, threadID+"/"+name)
	return nil
}

func (m *fakeMachine) file(key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.files[key]
	return b, ok
}

func redPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for x := 0; x < 8; x++ {
		for y := 0; y < 8; y++ {
			img.Set(x, y, color.NRGBA{R: 255, A: 255})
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
	f := newChatFix(t, fixOpts{attachments: true})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	return f, phone, th
}

// An image and a file upload; what is stored, where, and what comes back.
func TestUploadImageAndFile(t *testing.T) {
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

	file := f.mustUpload(rootPhone, th.ID, upload{name: "notes.txt", ctype: "text/plain", data: []byte("line one\n")})
	require.Equal(t, agent.AttachFile, file.Kind)
	require.Equal(t, "text/plain; charset=utf-8", file.Mime)

	// Nothing else on disk but the two ids (and the empty partial folder).
	ents, err := os.ReadDir(f.attachDir.Root())
	require.NoError(t, err)
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	require.ElementsMatch(t, []string{".part", ref.ID, file.ID}, names)
	parts, _ := os.ReadDir(filepath.Join(f.attachDir.Root(), ".part"))
	require.Empty(t, parts)
}

// Hostile names never reach the disk: every stored name is an id.
func TestUploadHostileNames(t *testing.T) {
	f, _, th := attachFix(t)
	for _, name := range []string{"../../../../etc/passwd", "/abs/path.txt", `..\..\win.txt`, "a/../../b.txt", ".", "x\x00y.txt", "‮txt.exe", strings.Repeat("n", 500)} {
		ref := f.mustUpload(rootPhone, th.ID, upload{name: name, ctype: "text/plain", data: []byte("x")})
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
		require.NotContains(t, e.Name(), "win.txt")
	}
}

// Each refusal has its status and code, and leaves nothing stored.
func TestUploadRefusals(t *testing.T) {
	f, phone, th := attachFix(t)
	big := bytes.Repeat([]byte("a"), agent.MaxFileBytes+1)
	for _, c := range []struct {
		name   string
		u      upload
		as     ident
		thread string
		noOrig bool
		status int
		code   string
	}{
		{"too large", upload{name: "big.bin", data: big}, rootPhone, th.ID, false, http.StatusRequestEntityTooLarge, attach.CodeTooLarge},
		{"empty", upload{name: "e.txt", data: nil}, rootPhone, th.ID, false, http.StatusBadRequest, attach.CodeEmpty},
		{"wrong type as image", upload{name: "x.bmp", ctype: "image/bmp", data: append([]byte("BM"), make([]byte, 64)...)}, rootPhone, th.ID, false, http.StatusUnsupportedMediaType, attach.CodeNotImage},
		{"a file claiming to be an image", upload{name: "x.png", ctype: "image/png", data: []byte("<html><script>alert(1)</script>")}, rootPhone, th.ID, false, http.StatusUnsupportedMediaType, attach.CodeNotImage},
		{"svg as image", upload{name: "x.svg", ctype: "image/svg+xml", kind: "image", data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)}, rootPhone, th.ID, false, http.StatusUnsupportedMediaType, attach.CodeSVG},
		{"heic", upload{name: "x.heic", ctype: "image/heic", data: []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic")}, rootPhone, th.ID, false, http.StatusUnsupportedMediaType, attach.CodeHEIC},
		{"no origin", upload{name: "x.txt", data: []byte("x")}, rootPhone, th.ID, true, http.StatusForbidden, "forbidden"},
		{"invisible thread", upload{name: "x.txt", data: []byte("x")}, alicePhone, th.ID, false, http.StatusNotFound, "not_found"},
		{"missing thread", upload{name: "x.txt", data: []byte("x")}, rootPhone, "t-nope", false, http.StatusNotFound, "not_found"},
		{"two files", upload{name: "x.txt", data: []byte("x"), extraFile: true}, rootPhone, th.ID, false, http.StatusBadRequest, attach.CodeBadRequest},
		{"bad kind", upload{name: "x.txt", kind: "script", data: []byte("x")}, rootPhone, th.ID, false, http.StatusBadRequest, attach.CodeBadRequest},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out := f.postAttachment(c.as, c.thread, c.u, c.noOrig)
			require.Equalf(t, c.status, code, "%v", out)
			require.Equalf(t, c.code, out["code"], "%v", out)
		})
	}
	all, err := f.mem.ListAttachments(context.Background(), store.AttachmentFilter{})
	require.NoError(t, err)
	require.Empty(t, all, "nothing refused was recorded")
	ents, _ := os.ReadDir(f.attachDir.Root())
	require.Len(t, ents, 1, "nothing refused was stored")
	parts, _ := os.ReadDir(filepath.Join(f.attachDir.Root(), ".part"))
	require.Empty(t, parts, "no partial file left behind")
	_ = phone
}

// The thread's total is enforced across uploads.
func TestUploadThreadTotal(t *testing.T) {
	f, _, th := attachFix(t)
	// Fill the thread to just under its total with recorded attachments.
	require.NoError(t, f.mem.CreateAttachment(context.Background(), agent.Attachment{
		AttachmentRef: agent.AttachmentRef{ID: "att" + strings.Repeat("0", 32), Name: "old", Mime: "text/plain", Size: attach.MaxThreadBytes - 4, Kind: agent.AttachFile},
		ThreadID:      th.ID, Owner: root, Path: "att" + strings.Repeat("0", 32), CreatedAt: 1,
	}))
	code, out := f.postAttachment(rootPhone, th.ID, upload{name: "x.txt", data: []byte("12345")}, false)
	require.Equal(t, http.StatusInsufficientStorage, code, "%v", out)
	require.Equal(t, attach.CodeQuota, out["code"])
	f.mustUpload(rootPhone, th.ID, upload{name: "y.txt", data: []byte("1234")})
}

// Serving: headers, visibility, and the uploader-only rule for unsent ones.
func TestServeAttachment(t *testing.T) {
	f, _, th := attachFix(t)
	img := redPNG(t)
	ref := f.mustUpload(rootPhone, th.ID, upload{name: "shot.png", ctype: "image/png", data: img})
	html := f.mustUpload(rootPhone, th.ID, upload{name: "page.html", ctype: "text/html", data: []byte("<html><script>alert(1)</script></html>")})
	svg := f.mustUpload(rootPhone, th.ID, upload{name: "logo.svg", ctype: "image/svg+xml", data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)})
	require.Equal(t, agent.AttachFile, svg.Kind, "an SVG is a file, never an image")

	code, body, resp := f.callOrigin(rootPhone, "GET", "/api/attachments/"+ref.ID, nil, "", false)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, img, body)
	require.Equal(t, "image/png", resp.Header.Get("Content-Type"))
	require.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
	require.Equal(t, "private, max-age=3600", resp.Header.Get("Cache-Control"))
	require.Equal(t, `inline; filename=shot.png`, resp.Header.Get("Content-Disposition"))
	require.NotContains(t, resp.Header.Get("Content-Security-Policy"), "script-src")

	for _, a := range []agent.AttachmentRef{html, svg} {
		code, body, resp := f.callOrigin(rootPhone, "GET", "/api/attachments/"+a.ID, nil, "", false)
		require.Equal(t, http.StatusOK, code)
		require.Contains(t, string(body), "<script>")
		ct := resp.Header.Get("Content-Type")
		require.Truef(t, ct == "application/octet-stream" || strings.HasPrefix(ct, "text/plain"), "never served as markup: %s", ct)
		require.True(t, strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment;"), resp.Header.Get("Content-Disposition"))
		require.True(t, strings.HasPrefix(resp.Header.Get("Content-Security-Policy"), "sandbox"), resp.Header.Get("Content-Security-Policy"))
		require.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
	}

	_, _, resp = f.callOrigin(rootPhone, "GET", "/api/attachments/"+html.ID, nil, "", false)
	require.Equal(t, "application/octet-stream", resp.Header.Get("Content-Type"), "HTML is never served as text/html")

	// A range request is answered.
	srv := f.server(rootPhone)
	req, _ := http.NewRequest("GET", srv.URL+"/api/attachments/"+ref.ID, nil)
	req.Header.Set("Range", "bytes=0-3")
	r2, err := srv.Client().Do(req)
	require.NoError(t, err)
	part, _ := io.ReadAll(r2.Body)
	r2.Body.Close()
	require.Equal(t, http.StatusPartialContent, r2.StatusCode)
	require.Equal(t, img[:4], part)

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
	hers := f.createThread(alicePhone, "", map[string]string{"machine": "spare", "cwd": "/work/alice"})
	ref := f.mustUpload(alicePhone, hers.ID, upload{name: "h.txt", data: []byte("hers")})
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
	require.Equal(t, "hers", string(body))
}

// message.send with an image and a file: the item lists them, the agent
// line carries the image block and the file note, the file is on the
// machine, and no image bytes are stored in the outbox row or the log.
func TestSendWithAttachments(t *testing.T) {
	f, phone, th := attachFix(t)
	img := redPNG(t)
	imgRef := f.mustUpload(rootPhone, th.ID, upload{name: "shot.png", ctype: "image/png", data: img})
	fileRef := f.mustUpload(rootPhone, th.ID, upload{name: "my notes.txt", ctype: "text/plain", data: []byte("remember\n")})

	w := f.dial(rootPhone, dialOpts{cookie: phone})
	require.True(t, w.hello.Capabilities.Attachments)
	require.NotNil(t, w.hello.Capabilities.Limits)
	require.Equal(t, int64(agent.MaxImageBytes), w.hello.Capabilities.Limits.MaxImageBytes)

	cmd := map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "what is in these?", "clientId": "send-att-1",
		"attachments": []string{imgRef.ID, fileRef.ID}}
	w.send(cmd)
	ack := w.ack("send-att-1")
	require.Truef(t, ack.OK, "%s", ack.raw)
	var a agent.Ack
	require.NoError(t, json.Unmarshal(ack.raw, &a))
	f.waitRun(a.RunID, agent.RunCompleted)

	// The item lists the refs.
	it, err := f.mem.GetItem(context.Background(), a.ItemID)
	require.NoError(t, err)
	var um agent.UserMessage
	require.NoError(t, json.Unmarshal(it.Payload, &um))
	imgRef.Inline = true
	require.Equal(t, []agent.AttachmentRef{imgRef, fileRef}, um.Attachments)

	// The file is on the machine, in the thread's attachments directory,
	// under a generated name, with the uploaded bytes.
	remote := machineHome + th.ID + "/" + attach.MachineName(fileRef.ID, "my notes.txt")
	got, ok := f.machine.file(th.ID + "/" + attach.MachineName(fileRef.ID, "my notes.txt"))
	require.True(t, ok, "the file was placed")
	require.Equal(t, "remember\n", string(got))

	// What the agent received: the verified image block first, the text
	// with the file's path line last.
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
	require.Equal(t, map[string]any{"type": "text", "text": fmt.Sprintf("what is in these?\n[Attached file %q is saved at: %s]", "my notes.txt", remote)}, content[1])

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
	// Claimed: the sweeper will not touch them, and another message cannot
	// take them.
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

// Another thread's or another caller's attachment is refused as missing;
// nothing is written.
func TestSendRefusesForeignAttachments(t *testing.T) {
	f, phone, th := attachFix(t)
	th2 := f.createThread(rootPhone, phone, map[string]string{"machine": "box", "cwd": "/work/other"})
	elsewhere := f.mustUpload(rootPhone, th2.ID, upload{name: "x.txt", data: []byte("x")})

	// An upload by another person to a thread both may see (alice's thread,
	// which the admin sees) is not the admin's to send.
	aliceThread := f.createThread(alicePhone, "", map[string]string{"machine": "spare", "cwd": "/work/alice"})
	hers := f.mustUpload(alicePhone, aliceThread.ID, upload{name: "h.txt", data: []byte("h")})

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
	unsent := f.mustUpload(rootPhone, th.ID, upload{name: "old.txt", data: []byte("old")})
	sent := f.mustUpload(rootPhone, th.ID, upload{name: "kept.txt", data: []byte("kept")})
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
	ref := f.mustUpload(rootPhone, th.ID, upload{name: "old.txt", data: []byte("old")})
	f.clock.advance(attach.UnsentTTL + time.Minute)
	f.sweepTicks <- time.Time{}
	require.Eventually(t, func() bool {
		_, err := f.mem.GetAttachment(context.Background(), ref.ID)
		return err != nil
	}, 5*time.Second, 5*time.Millisecond)
}

// A message whose files were placed and that is then refused at the gate,
// before its line is written, has its files removed again: a withdrawn
// message leaves no file on the machine.
func TestSendRefusedAfterPlacementRemovesFiles(t *testing.T) {
	var mu sync.Mutex
	asked := 0
	f := newChatFix(t, fixOpts{attachments: true, gate: func(d threads.DispatchInfo) (bool, string) {
		if d.Kind != "turn" || d.Launch {
			return true, ""
		}
		mu.Lock()
		defer mu.Unlock()
		asked++
		// The first question (before the copy) passes; the second (before
		// the write) finds the sender's authority gone.
		if asked == 2 {
			return false, threads.ReasonMessageWithdrawn
		}
		return true, ""
	}})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	ref := f.mustUpload(rootPhone, th.ID, upload{name: "a.txt", data: []byte("a")})
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "read it", "attachments": []string{ref.ID}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	var a agent.Ack
	require.NoError(t, json.Unmarshal(ack.raw, &a))
	f.waitRun(a.RunID, agent.RunCancelled)

	key := th.ID + "/" + attach.MachineName(ref.ID, "a.txt")
	f.machine.mu.Lock()
	defer f.machine.mu.Unlock()
	require.Equal(t, []string{key}, f.machine.placed, "placed after the first question")
	require.Equal(t, []string{key}, f.machine.unplaced, "and removed when the write was refused")
	require.Empty(t, f.machine.files)
	for _, raw := range f.runners.receivedLines() {
		require.NotContains(t, string(raw), "read it", "the refused message reached the agent")
	}
}

// A message to a thread whose machine is no longer allowed for chat (or is
// quarantined: the gate's other refusal) places nothing: the dispatch gate
// is asked with the row's authority before any copy, and its refusal comes
// first (release 0.4: chat-core-b12's placement under chat-wire-r5's
// machine selection).
func TestSendToADelistedMachinePlacesNoFile(t *testing.T) {
	for _, reason := range []string{httpapi.ReasonMachineNotAllowed, ""} {
		t.Run(cmp.Or(reason, "untrusted"), func(t *testing.T) {
			f := newChatFix(t, fixOpts{attachments: true, gate: func(d threads.DispatchInfo) (bool, string) {
				if d.Kind == "turn" && !d.Launch {
					return false, reason
				}
				return true, ""
			}})
			phone := f.bootstrap()
			th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
			ref := f.mustUpload(rootPhone, th.ID, upload{name: "a.txt", data: []byte("a")})
			w := f.dial(rootPhone, dialOpts{cookie: phone})
			ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "read it", "attachments": []string{ref.ID}})
			require.Truef(t, ack.OK, "%s", ack.raw)
			var a agent.Ack
			require.NoError(t, json.Unmarshal(ack.raw, &a))
			f.waitRun(a.RunID, agent.RunCancelled)

			f.machine.mu.Lock()
			defer f.machine.mu.Unlock()
			require.Empty(t, f.machine.placed, "a file was placed on a machine the gate refused")
			require.Empty(t, f.machine.files)
			for _, raw := range f.runners.receivedLines() {
				require.NotContains(t, string(raw), "read it", "the refused message reached the agent")
			}
		})
	}
}
