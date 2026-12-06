package httpapi_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
)

func (f *chatFix) storeMedia(th agent.Thread, n int, mime string, data []byte) agent.Blob {
	f.t.Helper()
	b := agent.Blob{ID: agent.MediaID(th.ID, "item-1", n), ItemID: "item-1", Name: "image-1.png", Mime: mime, Data: data}
	require.NoError(f.t, f.chat.StoreMedia(context.Background(), th.ID, th.Owner, agent.MediaFromTool, b))
	return b
}

// A picture an agent produced is served to whoever may see its thread,
// with attachments off, under the attachment route's protections; a
// range is answered (video seeks).
func TestServeMedia(t *testing.T) {
	f := newChatFix(t, fixOpts{}) // attachments off: media are still served
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	img := redPNG(t)
	b := f.storeMedia(th, 0, "image/png", img)

	code, body, resp := f.callOrigin(rootPhone, "GET", "/api/media/"+b.ID, nil, "", false)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, img, body)
	require.Equal(t, "image/png", resp.Header.Get("Content-Type"))
	require.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
	require.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	require.Equal(t, "inline; filename=image-1.png", resp.Header.Get("Content-Disposition"))
	require.Equal(t, "default-src 'none'; frame-ancestors 'none'", resp.Header.Get("Content-Security-Policy"))

	srv := f.server(rootPhone)
	req, _ := http.NewRequest("GET", srv.URL+"/api/media/"+b.ID, nil)
	req.Header.Set("Range", "bytes=1-4")
	r2, err := srv.Client().Do(req)
	require.NoError(t, err)
	part, _ := io.ReadAll(r2.Body)
	r2.Body.Close()
	require.Equal(t, http.StatusPartialContent, r2.StatusCode)
	require.Equal(t, img[1:5], part)

	// Someone who may not see the thread: not found, as for no such id.
	for _, path := range []string{"/api/media/" + b.ID, "/api/media/med" + strings.Repeat("f", 32), "/api/media/att" + strings.Repeat("f", 32), "/api/media/..%2f..%2fetc%2fpasswd"} {
		code, body, _ := f.callOrigin(alicePhone, "GET", path, nil, "", false)
		require.Equalf(t, http.StatusNotFound, code, "%s: %s", path, body)
	}
}

// Storing is idempotent (a replayed log stores the same blobs), refuses a
// type outside the allowlist, and leaves nothing for a refusal.
func TestStoreMedia(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	img := redPNG(t)
	b := f.storeMedia(th, 0, "image/png", img)
	require.NoError(t, f.chat.StoreMedia(context.Background(), th.ID, th.Owner, agent.MediaFromTool, b))
	m, err := f.mem.GetMedia(context.Background(), b.ID)
	require.NoError(t, err)
	require.Equal(t, th.ID, m.ThreadID)
	require.Equal(t, int64(len(img)), m.Size)
	require.Equal(t, agent.AttachImage, m.Kind)

	bad := agent.Blob{ID: agent.MediaID(th.ID, "item-1", 1), Name: "x.svg", Mime: "image/svg+xml", Data: []byte("<svg/>")}
	require.Error(t, f.chat.StoreMedia(context.Background(), th.ID, th.Owner, agent.MediaFromTool, bad))
	bad = agent.Blob{ID: "../../etc/passwd", Mime: "image/png", Data: img}
	require.Error(t, f.chat.StoreMedia(context.Background(), th.ID, th.Owner, agent.MediaFromTool, bad))
	ents, _ := os.ReadDir(f.mediaDir.Root())
	names := []string{}
	for _, e := range ents {
		names = append(names, e.Name())
	}
	require.ElementsMatch(t, []string{".part", b.ID}, names)
}

// The sweep removes a media file no record names (its thread was deleted)
// once it is old enough, and keeps every recorded one.
func TestSweepMedia(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	kept := f.storeMedia(th, 0, "image/png", redPNG(t))
	orphan := agent.MediaID(th.ID, "gone", 0)
	p := filepath.Join(f.mediaDir.Root(), orphan)
	require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
	old := f.clock.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(p, old, old))
	require.NoError(t, os.Chtimes(filepath.Join(f.mediaDir.Root(), kept.ID), old, old))

	n, err := f.chat.SweepMedia(context.Background(), f.clock.Now())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	_, err = os.Stat(p)
	require.True(t, os.IsNotExist(err))
	_, err = os.Stat(filepath.Join(f.mediaDir.Root(), kept.ID))
	require.NoError(t, err)
}

// screenshotAgent answers every message with a tool call whose result holds
// a picture, as a browser tool's screenshot does.
func screenshotAgent(pic []byte) func(json.RawMessage) []json.RawMessage {
	echo := echoAgent()
	return func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type string `json:"type"`
			UUID string `json:"uuid"`
		}
		_ = json.Unmarshal(line, &m)
		if m.Type != "user" {
			return echo(line)
		}
		return []json.RawMessage{
			jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"}),
			jsonLine(map[string]any{"type": "assistant", "message": map[string]any{"id": "msg-t-" + m.UUID, "role": "assistant",
				"content": []any{map[string]any{"type": "tool_use", "id": "toolu_" + m.UUID, "name": "mcp__colibri__screenshot", "input": map[string]any{}}}}}),
			jsonLine(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "toolu_" + m.UUID, "content": []any{
					map[string]any{"type": "text", "text": "Took a screenshot"},
					map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": base64.StdEncoding.EncodeToString(pic)}},
				}},
			}}}),
			jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "done", "user_message_uuid": m.UUID}),
		}
	}
}

// End to end: a tool's screenshot becomes a picture in the thread, kept by
// the hub and served from /api/media; the thread's rows hold no bytes.
func TestToolScreenshotShownInThread(t *testing.T) {
	img := redPNG(t)
	f := newChatFix(t, fixOpts{script: screenshotAgent(img)})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	w.send(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "show me", "clientId": "shot-1"})
	ack := w.ack("shot-1")
	require.Truef(t, ack.OK, "%s", ack.raw)
	var a agent.Ack
	require.NoError(t, json.Unmarshal(ack.raw, &a))
	f.waitRun(a.RunID, agent.RunCompleted)

	items, _, err := f.mem.ListItems(context.Background(), th.ID, 0, "")
	require.NoError(t, err)
	var tool agent.Tool
	for _, it := range items {
		if it.Type == agent.ItemTool {
			require.NotContains(t, string(it.Payload), base64.StdEncoding.EncodeToString(img)[:24])
			require.NoError(t, json.Unmarshal(it.Payload, &tool))
		}
	}
	require.Len(t, tool.Images, 1)
	code, body, resp := f.callOrigin(rootPhone, "GET", "/api/media/"+tool.Images[0].ID, nil, "", false)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, img, body)
	require.Equal(t, "image/png", resp.Header.Get("Content-Type"))
}
