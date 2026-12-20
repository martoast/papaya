package httpapi_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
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

// shareCall calls share_file as the agent of thread th (what the runner
// relays for papaya-share) and returns the tool's text and whether it is a
// refusal.
func (f *chatFix) shareCall(th agent.Thread, args map[string]any) (string, bool) {
	f.t.Helper()
	t, err := f.mem.GetThread(context.Background(), th.ID)
	require.NoError(f.t, err)
	req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "share_file", "arguments": args}})
	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	require.NoError(f.t, json.Unmarshal(f.chat.HandleMCP(context.Background(), t, req), &resp))
	require.NotEmpty(f.t, resp.Result.Content)
	return resp.Result.Content[0].Text, resp.Result.IsError
}

// papaya-share: the agent's file is fetched from its machine, checked from
// its bytes, kept, and shown in its own chat as a media item with the
// caption; whatever is not a PNG, JPEG, GIF or MP4 of at most 50 MB is
// refused with the reason, and nothing is kept.
func TestShareFile(t *testing.T) {
	img := redPNG(t)
	// The head of an MP4 as ffmpeg writes it (brands isom, iso2, avc1, mp41).
	mp4 := append([]byte("\x00\x00\x00\x20ftypisom\x00\x00\x02\x00isomiso2avc1mp41"), make([]byte, 64)...)
	files := map[string][]byte{
		"/home/dev/shots/login page.png": img,
		"/tmp/rec/run.mp4":               mp4,
		"/tmp/page.png":                  []byte("<html><script>alert(1)</script></html>"),
		"/tmp/invoice.pdf":               []byte("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n"),
	}
	var fetched []string
	fetch := func(_ context.Context, th agent.Thread, p string, max int64) ([]byte, error) {
		fetched = append(fetched, th.Machine+":"+th.SSHUser+":"+p)
		require.Equal(t, int64(50<<20), max)
		if p == "/tmp/huge.mp4" {
			return nil, runner.ErrFileTooLarge
		}
		b, ok := files[p]
		if !ok {
			return nil, errors.New("runner: fetch: open x: no such file or directory")
		}
		return b, nil
	}
	f := newChatFix(t, fixOpts{fetch: fetch})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	f.server(rootPhone)
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	w.send(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "make a screenshot", "clientId": "share-1"})
	ack := w.ack("share-1")
	require.Truef(t, ack.OK, "%s", ack.raw)
	var a agent.Ack
	require.NoError(t, json.Unmarshal(ack.raw, &a))
	f.waitRun(a.RunID, agent.RunCompleted)

	text, isErr := f.shareCall(th, map[string]any{"path": "/home/dev/shots/login page.png", "caption": "The login page\nafter the fix\u202e"})
	require.Falsef(t, isErr, "%s", text)
	require.Contains(t, text, `"name": "login page.png"`)
	text, isErr = f.shareCall(th, map[string]any{"path": "/tmp/rec/run.mp4"})
	require.Falsef(t, isErr, "%s", text)
	require.Contains(t, text, `"kind": "video"`)

	for path, want := range map[string]string{
		"/tmp/huge.mp4": "larger than 50 MB",
		"/tmp/gone.png": "no such file",
		"relative.png":  "absolute",
		"/tmp/../x.png": "absolute",
	} {
		text, isErr := f.shareCall(th, map[string]any{"path": path})
		require.Truef(t, isErr, "%s accepted", path)
		require.Containsf(t, text, want, "%s", path)
	}
	require.NotContains(t, fetched, "box:dev:relative.png")

	items, _, err := f.mem.ListItems(context.Background(), th.ID, 0, "")
	require.NoError(t, err)
	var shared []agent.Media
	for _, it := range items {
		if it.Type == agent.ItemMedia {
			var m agent.Media
			require.NoError(t, json.Unmarshal(it.Payload, &m))
			shared = append(shared, m)
		}
	}
	require.Len(t, shared, 2)
	defer func() {
		// Any other file is a download (Alex, 2026-12-19): a PDF as itself,
		// HTML posing as a picture as a plain download; never inline.
		for p, mime := range map[string]string{"/tmp/invoice.pdf": "application/pdf", "/tmp/page.png": "application/octet-stream"} {
			text, isErr := f.shareCall(th, map[string]any{"path": p})
			require.Falsef(t, isErr, "%s", text)
			require.Contains(t, text, `"kind": "file"`)
			items, _, _ := f.mem.ListItems(context.Background(), th.ID, 0, "")
			var m agent.Media
			require.NoError(t, json.Unmarshal(items[len(items)-1].Payload, &m))
			require.Equal(t, mime, m.File.Mime)
			code, _, resp := f.callOrigin(rootPhone, "GET", "/api/media/"+m.File.ID, nil, "", false)
			require.Equal(t, http.StatusOK, code)
			require.Equal(t, mime, resp.Header.Get("Content-Type"))
			require.True(t, strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment"), resp.Header.Get("Content-Disposition"))
		}
	}()
	require.Equal(t, "The login page after the fix", shared[0].Caption)
	require.Equal(t, "image", shared[0].File.Kind)
	require.Equal(t, "video", shared[1].File.Kind)
	require.Equal(t, "video/mp4", shared[1].File.Mime)

	// Served to the thread's people with its type, ranges for the video.
	code, body, resp := f.callOrigin(rootPhone, "GET", "/api/media/"+shared[1].File.ID, nil, "", false)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, mp4, body)
	require.Equal(t, "video/mp4", resp.Header.Get("Content-Type"))
	code, _, _ = f.callOrigin(alicePhone, "GET", "/api/media/"+shared[0].File.ID, nil, "", false)
	require.Equal(t, http.StatusNotFound, code)

	// Only the two shared files were kept.
	paths, err := f.mem.ListMediaPaths(context.Background())
	require.NoError(t, err)
	require.Len(t, paths, 2)
}
