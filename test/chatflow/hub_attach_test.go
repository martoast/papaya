//go:build linux

package chatflow

import (
	"bytes"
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
	"github.com/martoast/papaya/internal/store"
)

// uploadFile posts one file to the thread's attachments route from the
// phone, as the page does, and returns the reference.
func (h *hubEnv) uploadFile(threadID, name, ctype string, data []byte) agent.AttachmentRef {
	h.t.Helper()
	code, out := h.uploadRaw(threadID, name, ctype, data)
	require.Equalf(h.t, http.StatusCreated, code, "upload %s: %s", name, out)
	var ref agent.AttachmentRef
	require.NoError(h.t, json.Unmarshal(out, &ref))
	return ref
}

// uploadRaw is uploadFile's request, answered with the status and body.
func (h *hubEnv) uploadRaw(threadID, name, ctype string, data []byte) (int, []byte) {
	h.t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	hd := textproto.MIMEHeader{}
	hd.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, name))
	hd.Set("Content-Type", ctype)
	pw, err := mw.CreatePart(hd)
	require.NoError(h.t, err)
	_, err = pw.Write(data)
	require.NoError(h.t, err)
	require.NoError(h.t, mw.Close())
	req, err := http.NewRequestWithContext(h.ctx, "POST", h.http.URL+"/api/threads/"+threadID+"/attachments", &b)
	require.NoError(h.t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", h.http.URL)
	resp, err := h.client(phone).Do(req)
	require.NoError(h.t, err)
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func smallPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 6, 4))
	for x := 0; x < 6; x++ {
		img.Set(x, 1, color.NRGBA{R: 200, G: 10, B: 10, A: 255})
	}
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, img))
	return b.Bytes()
}

// assistantText is the text of the run's closing assistant message.
func (h *hubEnv) assistantText(threadID, runID string) string {
	h.t.Helper()
	items, _, err := h.chat.Store.ListItems(h.ctx, threadID, 200, "")
	require.NoError(h.t, err)
	text := ""
	for _, it := range items {
		if it.RunID == runID && it.Type == agent.ItemAssistantMessage {
			var m agent.AssistantMessage
			require.NoError(h.t, json.Unmarshal(it.Payload, &m))
			text = m.Text
		}
	}
	return text
}

// A message with one small image, end to end: the real runner, the fake
// agent. The agent receives the image as an inline block with the very
// bytes, the run completes, neither the hub's outbox nor the runner's log
// holds the image's bytes, and nothing is placed on the machine. A text
// file is refused at upload (files are not carried to the machine yet).
func TestHubMessageWithAttachments(t *testing.T) {
	h := newHubEnv(t)
	h.adapter.setExtra("--synthetic")
	cookie := h.bootstrap()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)
	th := h.createThread(cookie, nil)
	s.subscribe(th.ID)

	code, body := h.uploadRaw(th.ID, "notes.txt", "text/plain", []byte("the build is red since Tuesday\n"))
	require.Equalf(t, http.StatusUnsupportedMediaType, code, "%s", body)
	require.Contains(t, string(body), `"code":"files_off"`)

	img := smallPNG(t)
	imgRef := h.uploadFile(th.ID, "screen shot.png", "image/png", img)
	require.Equal(t, agent.AttachImage, imgRef.Kind)

	ack := s.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "What does this say?",
		"attachments": []string{imgRef.ID}})
	require.Truef(t, ack.OK, "send: %s", ack.raw)
	run := s.waitRunEnded(th.ID, ack.RunID)
	require.Equal(t, agent.RunCompleted, run.Status, "run failure: %+v", run.Failure)

	reply := h.assistantText(th.ID, ack.RunID)
	sum := sha256.Sum256(img)
	require.Contains(t, reply, fmt.Sprintf("[image image/png %d bytes sha256:%s]", len(img), hex.EncodeToString(sum[:])),
		"the agent received the image block with the uploaded bytes: %q", reply)
	require.NotContains(t, reply, "is saved at:")

	// Nothing was placed on the machine, and the agent was given no
	// attachments directory.
	_, err := os.Stat(filepath.Join(h.runnerDir, "attachments"))
	require.True(t, os.IsNotExist(err), "an attachments directory on the machine: %v", err)
	specs := h.adapter.specs()
	require.NotEmpty(t, specs)
	require.NotContains(t, specs[len(specs)-1].Argv, "--add-dir")

	// The image's bytes are nowhere at rest.
	b64 := base64.StdEncoding.EncodeToString(img)
	rows, err := h.chat.Store.ListOutbox(h.ctx, th.ID)
	require.NoError(t, err)
	for _, r := range rows {
		require.NotContains(t, string(r.Line), b64)
	}
	for _, l := range h.runnerLog(th.ID) {
		require.NotContains(t, string(l.Line), b64, "the runner's log holds the image")
	}
}

// A message withdrawn at the dispatch gate sends no byte of its image: its
// sender's session ends while the message waits at the gate (the agent is
// already running from an earlier message), and the message is refused
// before anything is written.
func TestHubWithdrawnMessageSendsNoImage(t *testing.T) {
	h := newHubEnv(t)
	h.adapter.setExtra("--synthetic")
	cookie := h.bootstrap()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)
	th := h.createThread(cookie, nil)
	s.subscribe(th.ID)
	first := s.sendOK(th.ID, "Say hello.")
	require.Equal(t, agent.RunCompleted, s.waitRunEnded(th.ID, first.RunID).Status)

	img := smallPNG(t)
	ref := h.uploadFile(th.ID, "secret.png", "image/png", img)

	reached, release := make(chan struct{}), make(chan struct{})
	var reachedOnce, releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	hold := func(string) {
		reachedOnce.Do(func() {
			close(reached)
			<-release
		})
	}
	h.beforeDispatch.Store(&hold)

	ack := s.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "Look at this.", "attachments": []string{ref.ID}})
	require.Truef(t, ack.OK, "send: %s", ack.raw)
	select {
	case <-reached:
	case <-time.After(waitTimeout):
		t.Fatal("the message never reached the dispatch gate")
	}
	code, body, _ := h.call(phone, "DELETE", "/api/chat/session", nil, cookie)
	require.Equalf(t, http.StatusNoContent, code, "end the session: %s", body)
	letGo()

	run := s.waitRunEnded(th.ID, ack.RunID)
	require.Equal(t, agent.RunCancelled, run.Status)
	var row store.OutboxEntry
	h.eventually("the message recorded undeliverable", func() (bool, string) {
		rows, err := h.chat.Store.ListOutbox(h.ctx, th.ID)
		if err != nil {
			return false, err.Error()
		}
		for _, r := range rows {
			if r.Kind == "turn" && strings.HasSuffix(ack.ItemID, "/user:"+r.ID) {
				row = r
				return r.State == store.OutboxUndeliverable, r.State
			}
		}
		return false, "no row"
	})
	require.Equal(t, "the session that sent it ended or its access changed before it was sent", row.Reason)
	for _, l := range hubLines(h.runnerLog(th.ID), row.ID) {
		t.Fatalf("the withdrawn message reached the runner: %s", l.Line)
	}
	b64 := base64.StdEncoding.EncodeToString(img)
	for _, l := range h.runnerLog(th.ID) {
		require.NotContains(t, string(l.Line), b64)
	}
}
