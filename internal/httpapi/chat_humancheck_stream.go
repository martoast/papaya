package httpapi

import (
	"context"
	"encoding/base64"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

// Pin the viewer to one live record, recipient, machine and tab. A new wait
// (even in the same browser) needs a new authorization and connection.
func sameCheck(a, b needsYouRecord, now int64) bool {
	return a.live() && b.live() && a.ID == b.ID && a.TS == b.TS && a.For == b.For && a.ThreadID == b.ThreadID &&
		*a.Devtools == *b.Devtools && b.liveUntil() > now && a.liveUntil() > now
}

type checkFrame struct {
	ID     int       `json:"id"`
	Method string    `json:"method"`
	Error  *struct{} `json:"error"`
	Params struct {
		Session  int    `json:"sessionId"`
		Data     string `json:"data"`
		Metadata struct {
			Width  float64 `json:"deviceWidth"`
			Height float64 `json:"deviceHeight"`
		} `json:"metadata"`
	} `json:"params"`
}

// A single ordered channel carries the person's gestures and JPEG changes.
// No client-provided command, address or target is forwarded to DevTools.
func (s *Server) streamHumanCheck(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if !ok || s.chat == nil || f.login == "" || f.node == "" {
		writeRefusal(w, 403, refusalForbidden, "forbidden")
		return
	}
	if _, worker := s.machineStanding(r.Context(), f, true); worker {
		if _, ok := s.approver(w, r); !ok {
			return
		}
	}
	rec, rd, ok := s.checkFor(w, f, r.PathValue("id"))
	if !ok {
		return
	}
	token := sessionToken(r)
	ctx, cancel := context.WithDeadline(r.Context(), time.UnixMilli(rec.liveUntil()))
	defer cancel()
	up := websocket.Upgrader{CheckOrigin: s.browserOrigin}
	view, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer view.Close()
	view.SetReadLimit(512)
	c, err := s.openCDP(ctx, rec, rd)
	if err != nil {
		return
	}
	defer c.Close()
	defer cancel()
	go func() { <-ctx.Done(); view.Close() }()
	// Recheck only this machine in the background, never all SSH hosts in
	// the input path. Fail closed if its record changes or disappears.
	go func() {
		defer cancel()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			if _, err := s.scopeFor(f); err != nil {
				return
			}
			readCtx, stop := context.WithTimeout(ctx, 3*time.Second)
			latest, where, err := s.readNeedsYou(readCtx, rd.machine)
			stop()
			if err != nil || where.target != rd.target || where.host != rd.host || where.user != rd.user || !sameCheck(rec, latest, s.chat.now().UnixMilli()) {
				return
			}
		}
	}()
	inputs := make(chan humanPointer, 8)
	go func() {
		defer cancel()
		for {
			var p humanPointer
			if view.ReadJSON(&p) != nil || !p.valid() {
				return
			}
			select {
			case inputs <- p:
			case <-ctx.Done():
				return
			}
		}
	}()
	replies := make(chan checkFrame, 4)
	go func() {
		defer cancel()
		for {
			var m checkFrame
			if c.ws.ReadJSON(&m) != nil {
				return
			}
			select {
			case replies <- m:
			case <-ctx.Done():
				return
			}
		}
	}()
	// Slow networks drop obsolete pictures instead of building up a delay.
	frames := make(chan []byte, 1)
	go func() {
		defer cancel()
		ping := time.NewTicker(15 * time.Second)
		defer ping.Stop()
		for {
			var typ int
			var body []byte
			select {
			case <-ctx.Done():
				return
			case body = <-frames:
				typ = websocket.BinaryMessage
			case <-ping.C:
				typ = websocket.PingMessage
			}
			view.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if view.WriteMessage(typ, body) != nil {
				return
			}
		}
	}()
	send := func(method string, params any) bool {
		c.next++
		return c.ws.WriteJSON(map[string]any{"id": c.next, "method": method, "params": params}) == nil
	}
	if !send("Page.startScreencast", map[string]any{"format": "jpeg", "quality": 68, "maxWidth": 1100, "maxHeight": 900, "everyNthFrame": 1}) {
		return
	}
	var width, height float64
	var pressed bool
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-replies:
			if m.Error != nil {
				return
			}
			if m.Method != "Page.screencastFrame" {
				continue
			}
			if !send("Page.screencastFrameAck", map[string]any{"sessionId": m.Params.Session}) {
				return
			}
			width, height = m.Params.Metadata.Width, m.Params.Metadata.Height
			img, err := base64.StdEncoding.DecodeString(m.Params.Data)
			if err != nil || len(img) == 0 || width <= 0 || height <= 0 {
				return
			}
			select {
			case <-frames:
			default:
			}
			select {
			case frames <- img:
			case <-ctx.Done():
				return
			}
		case p := <-inputs:
			if width <= 0 || height <= 0 || (p.Phase == "down") == pressed {
				continue
			}
			a, err := s.authoriseGated(ctx, f, token)
			if err != nil {
				return
			}
			if _, worker := s.machineStanding(ctx, f, true); worker && !a.caller.MayApprove(s.chat.now().UnixMilli()) {
				return
			}
			if ctx.Err() != nil || !send("Input.dispatchMouseEvent", p.event(width, height)) {
				return
			}
			pressed = p.Phase != "up"
		}
	}
}
