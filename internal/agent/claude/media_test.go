package claude

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

func testPNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 4, 3))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// A tool result with a picture (Colibrí's screenshot, a browser tool): the
// picture is cut out into a blob with a media id, the item names it, and
// neither the item nor its output carries the bytes.
func TestToolResultImageBecomesMedia(t *testing.T) {
	pic := testPNG(t)
	b64 := base64.StdEncoding.EncodeToString(pic)
	run := func() (agent.Item, []agent.Blob) {
		_, _, apply := newLive(t, "t_med")
		var item *agent.Item
		var blobs []agent.Blob
		take := func(ups []agent.Update) {
			for _, u := range ups {
				if u.Item != nil && u.Item.Type == agent.ItemTool {
					it := *u.Item
					item, blobs = &it, u.Blobs
				}
			}
		}
		take(apply(hubLine(2, "u-1", userMsg("u-1"))))
		take(apply(written(3, "u-1")))
		take(apply(agentLine(4, map[string]any{"type": "assistant", "message": map[string]any{"id": "m1", "content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_s", "name": "mcp__colibri__screenshot", "input": map[string]any{}},
		}}})))
		take(apply(agentLine(5, map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_s", "content": []any{
				map[string]any{"type": "text", "text": "Took a screenshot"},
				map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": b64}},
				map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": base64.StdEncoding.EncodeToString([]byte("<svg onload=x>"))}},
			}},
		}}})))
		if item == nil {
			t.Fatal("no tool item")
		}
		return *item, blobs
	}
	item, blobs := run()
	tool := decode[agent.Tool](t, item.Payload)
	if len(tool.Images) != 1 || len(blobs) != 1 || tool.ImagesOmitted != 1 {
		t.Fatalf("images = %+v, blobs = %d, omitted = %d", tool.Images, len(blobs), tool.ImagesOmitted)
	}
	ref, bl := tool.Images[0], blobs[0]
	if !agent.ValidMediaID(ref.ID) || ref.ID != bl.ID || ref.Mime != "image/png" || ref.Size != int64(len(pic)) || !bytes.Equal(bl.Data, pic) || bl.ItemID != item.ID {
		t.Errorf("ref = %+v, blob = %s %s %s", ref, bl.ID, bl.Mime, bl.ItemID)
	}
	if strings.Contains(string(item.Payload), b64[:40]) {
		t.Error("the item carries the picture's bytes")
	}
	if !strings.Contains(tool.Output, "Took a screenshot") {
		t.Errorf("output = %q", tool.Output)
	}
	// A replay of the same log names the same media: stored once.
	again, _ := run()
	if decode[agent.Tool](t, again.Payload).Images[0].ID != ref.ID {
		t.Error("a replay gave the picture another id")
	}
}

func decode[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}
