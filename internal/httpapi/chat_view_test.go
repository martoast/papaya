package httpapi_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/stretchr/testify/require"
)

type viewBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
}

// viewShared calls view_shared as th and returns the answer's blocks.
func (f *chatFix) viewShared(th agent.Thread, args any) ([]viewBlock, bool) {
	f.t.Helper()
	th, err := f.mem.GetThread(context.Background(), th.ID)
	require.NoError(f.t, err)
	a, _ := json.Marshal(args)
	raw, guard := f.chat.HandleMCPGuarded(context.Background(), th, json.RawMessage(fmt.Sprintf(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"view_shared","arguments":%s}}`, a)))
	if f.beforeHandoff != nil {
		f.beforeHandoff()
	}
	if guard != nil {
		release, ok := guard()
		if !ok {
			return []viewBlock{{Type: "text", Text: "withheld at handoff"}}, true
		}
		release()
	}
	var m struct {
		Result struct {
			Content []viewBlock `json:"content"`
			IsError bool        `json:"isError"`
		} `json:"result"`
		Error *struct{ Message string } `json:"error"`
	}
	require.NoErrorf(f.t, json.Unmarshal(raw, &m), "%s", raw)
	if m.Error != nil {
		return []viewBlock{{Type: "text", Text: m.Error.Message}}, true
	}
	return m.Result.Content, m.Result.IsError
}

// The Conductor sees an agent's shared picture as an image and is told to
// ask for frames of a video; no other chat has the tool.
func TestConductorViewsSharedWork(t *testing.T) {
	img := redPNG(t)
	mp4 := append([]byte("\x00\x00\x00\x20ftypisom\x00\x00\x02\x00isomiso2avc1mp41"), make([]byte, 64)...)
	files := map[string][]byte{"/tmp/frame.png": img, "/tmp/cut.mp4": mp4}
	fetch := func(_ context.Context, _ agent.Thread, p string, _ int64) ([]byte, error) {
		if b, ok := files[p]; ok {
			return b, nil
		}
		return nil, errors.New("runner: fetch: no such file")
	}
	f := newChatFix(t, fixOpts{fetch: fetch, script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	cond, _ := f.mem.GetThread(context.Background(), m["id"].(string))
	kiru := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "kiru", "cwd": "/work/kiru"})
	w := f.dial(rootPhone, dialOpts{})
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": kiru.ID, "text": "cut the video"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	var a agent.Ack
	require.NoError(t, json.Unmarshal(ack.raw, &a))
	f.waitRun(a.RunID, agent.RunCompleted)

	blocks, isErr := f.viewShared(cond, map[string]any{"name": "kiru"})
	require.False(t, isErr)
	require.Contains(t, blocks[0].Text, "has shared no pictures")

	_, isErr = f.shareCall(kiru, map[string]any{"path": "/tmp/cut.mp4", "caption": "the Casa Lux cut"})
	require.False(t, isErr)
	_, isErr = f.shareCall(kiru, map[string]any{"path": "/tmp/frame.png", "caption": "frame at 0:12"})
	require.False(t, isErr)

	blocks, isErr = f.viewShared(cond, map[string]any{"name": "kiru", "count": 2})
	require.False(t, isErr, "%+v", blocks)
	var image *viewBlock
	sawVideoNote := false
	for i, b := range blocks {
		if b.Type == "image" {
			image = &blocks[i]
		}
		if b.Type == "text" && strings.Contains(b.Text, "ask kiru to share a few frames") {
			sawVideoNote = true
		}
	}
	require.NotNil(t, image, "the picture came back as an image: %+v", blocks)
	require.Equal(t, "image/png", image.MimeType)
	data, err := base64.StdEncoding.DecodeString(image.Data)
	require.NoError(t, err)
	require.Equal(t, img, data)
	require.True(t, sawVideoNote, "%+v", blocks)

	// Access changes after the answer was made and before it is handed to
	// the runner: it is withheld.
	f.beforeHandoff = func() { _, _ = f.db.BumpPolicyVersion(context.Background()) }
	blocks, isErr = f.viewShared(cond, map[string]any{"name": "kiru", "count": 1})
	require.True(t, isErr, "%+v", blocks)
	require.Equal(t, "withheld at handoff", blocks[0].Text)
	f.beforeHandoff = nil

	// An ordinary chat has no such tool.
	blocks, isErr = f.viewShared(kiru, map[string]any{"name": "kiru"})
	require.True(t, isErr, "%+v", blocks)
}
