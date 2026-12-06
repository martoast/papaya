package codex

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

// An MCP tool's result with a picture (the MCP content shape Codex passes
// on): the text is the output, the picture becomes media, and the base64
// is kept out of the item.
func TestMCPToolImageBecomesMedia(t *testing.T) {
	var pic bytes.Buffer
	if err := png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(pic.Bytes())
	h := started(t, agent.ModeAuto)
	openTurn(t, h, testNative)
	ups := h.agent(`{"method":"item/completed","params":{"turnId":"turn-1","item":{"type":"mcpToolCall","id":"call-9","server":"colibri","tool":"screenshot","status":"completed","arguments":{},` +
		`"result":{"content":[{"type":"text","text":"Took a screenshot"},{"type":"image","data":"` + b64 + `","mimeType":"image/png"}]},"error":null}}}`)
	if len(ups) != 1 || ups[0].Item == nil {
		t.Fatalf("updates = %+v", ups)
	}
	it := ups[0].Item
	tool := decode[agent.Tool](t, it.Payload)
	if tool.Output != "Took a screenshot" || len(tool.Images) != 1 || len(ups[0].Blobs) != 1 {
		t.Fatalf("tool = %+v, blobs = %d", tool, len(ups[0].Blobs))
	}
	if bl := ups[0].Blobs[0]; bl.ID != tool.Images[0].ID || !bytes.Equal(bl.Data, pic.Bytes()) || bl.ItemID != it.ID || !agent.ValidMediaID(bl.ID) {
		t.Errorf("blob = %s %s, ref = %+v", bl.ID, bl.ItemID, tool.Images[0])
	}
	if strings.Contains(string(it.Payload), b64[:20]) {
		t.Error("the item carries the picture's bytes")
	}
}
