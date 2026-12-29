package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
)

// Human checks (Alex, 2026-12-14): when Colibrí, driving a browser on one of
// the machines, meets a "confirm you're human" check (a checkbox, a press and
// hold), it writes what it waits for to ~/.local/state/colibri/needs-you.json
// on that machine. Papaya shows the person a picture of that tab and passes
// THE PERSON'S OWN pointer (a tap, a press and hold, a drag) to it, from
// wherever they are: a remote view, never a click of Papaya's or an agent's.
// The same-origin browser route checks the caller and the live record on
// every event. Machines running agents follow the hub's approval policy.

// needsYouPath is where Colibrí writes its record, in the account's home on
// the machine.
const needsYouPath = ".local/state/colibri/needs-you.json"

// humanCheckFresh is how long a reading of a machine's record is reused.
const humanCheckFresh = 3 * time.Second

// HumanCheck is one check as the person is shown it.
type HumanCheck struct {
	ThreadID   string `json:"threadId,omitempty"`
	ThreadName string `json:"threadName,omitempty"`
	ID         string `json:"id"`
	Host       string `json:"host"`
	Site       string `json:"site"`
	URL        string `json:"url,omitempty"`
	Shape      string `json:"shape,omitempty"` // "checkbox" | "other"
	Message    string `json:"message,omitempty"`
	// Until is when Colibrí stops waiting (unix ms).
	Until int64 `json:"until"`
	// Live: Papaya can show the tab and pass the person's pointer to it;
	// otherwise the card only says what waits, at the machine.
	Live bool `json:"live"`
}

// needsYouRecord is Colibrí's record (one, the latest).
type needsYouRecord struct {
	ThreadID   string `json:"threadId"`
	ThreadName string `json:"threadName"`
	Kind       string `json:"kind"` // human_check | human_check_resolved
	ID         string `json:"id"`
	TS         int64  `json:"ts"`
	Host       string `json:"host"`
	URL        string `json:"url"`
	Site       string `json:"site"`
	Shape      string `json:"shape"`
	Reachable  bool   `json:"reachable"`
	WaitS      int64  `json:"wait_s"`
	Msg        string `json:"msg"`
	For        string `json:"for"`
	Devtools   *struct {
		Port     int    `json:"port"`
		TargetID string `json:"targetId"`
	} `json:"devtools"`
}

// live reports whether the record names a tab Papaya can reach.
func (r needsYouRecord) live() bool {
	return r.Devtools != nil && r.Devtools.Port > 0 && r.Devtools.Port < 65536 && r.Devtools.TargetID != "" && !strings.ContainsAny(r.Devtools.TargetID, "/?#. ")
}

// liveUntil is when the record's check stops being live (unix ms), or 0 for
// a record that is no live check.
func (r needsYouRecord) liveUntil() int64 {
	if r.Kind != "human_check" || r.ID == "" || r.TS <= 0 || r.WaitS <= 0 {
		return 0
	}
	ts := r.TS
	if ts < 1e12 { // seconds
		ts *= 1000
	}
	return ts + r.WaitS*1000
}

// humanChecks keeps the latest record read from each machine.
type humanChecks struct {
	mu   sync.Mutex
	recs map[string]humanCheckReading // by configured machine name
}

type humanCheckReading struct {
	machine string
	rec     needsYouRecord
	target  string // the verified target key it was read over ("" for a terminal-only machine)
	host    string // the host dialled when there is no verified target
	user    string
	at      time.Time
}

// sshTo is a connection to the machine a reading came from: its verified
// chat connection, or for a machine that runs no chats (omarchy2, Colibrí's
// browser box) the terminals' connection, checked by the hub's known hosts.
func (s *Server) sshTo(ctx context.Context, rd humanCheckReading) (*ssh.Client, func(), error) {
	if rd.target != "" {
		conn, err := s.dialTarget(ctx, rd.target, rd.user)
		if err != nil {
			return nil, nil, err
		}
		return conn.Client, conn.Close, nil
	}
	p, ok := s.chat.opts.Targets.(interface {
		Acquire(ctx context.Context, host, user string) (*ssh.Client, func(), error)
	})
	if !ok || rd.host == "" {
		return nil, nil, errors.New("no connection to that machine")
	}
	return p.Acquire(ctx, rd.host, rd.user)
}

// refresh reads the record of every configured machine whose reading is
// older than humanCheckFresh, all at once, each bounded.
func (s *Server) refreshHumanChecks(ctx context.Context) {
	st := s.store()
	if st == nil {
		return
	}
	hc := &s.chat.humanChecks
	var wg sync.WaitGroup
	for _, m := range st.Get().Machines {
		if !m.Ready {
			continue
		}
		hc.mu.Lock()
		if hc.recs == nil {
			hc.recs = map[string]humanCheckReading{}
		}
		fresh := time.Since(hc.recs[m.Name].at) < humanCheckFresh
		hc.mu.Unlock()
		if fresh {
			continue
		}
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			rctx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			rd := humanCheckReading{at: time.Now()}
			if rec, got, err := s.readNeedsYou(rctx, name); err == nil {
				got.rec, got.at = rec, rd.at
				rd = got
			}
			hc.mu.Lock()
			hc.recs[name] = rd
			hc.mu.Unlock()
		}(m.Name)
	}
	wg.Wait()
}

// readNeedsYou reads Colibrí's record on a machine.
func (s *Server) readNeedsYou(ctx context.Context, machine string) (needsYouRecord, humanCheckReading, error) {
	rd := humanCheckReading{machine: machine, user: s.sshUserFor(machine)}
	if _, id, err := s.canonicalTarget(ctx, machine); err == nil && s.chatAllowed()[machine] {
		rd.target = claimKey(id)
	} else {
		rd.host = machine
		if st := s.store(); st != nil {
			if m, ok := configuredMachine(st.Get().Machines, machine); ok && m.FQDN != "" {
				rd.host = m.FQDN
			}
		}
	}
	client, release, err := s.sshTo(ctx, rd)
	if err != nil {
		return needsYouRecord{}, rd, err
	}
	defer release()
	sess, err := client.NewSession()
	if err != nil {
		return needsYouRecord{}, rd, err
	}
	defer sess.Close()
	out, _ := sess.Output("cat \"$HOME/" + needsYouPath + "\" 2>/dev/null; true")
	var rec needsYouRecord
	if len(out) == 0 || len(out) > 64<<10 || json.Unmarshal(out, &rec) != nil {
		return needsYouRecord{}, rd, nil
	}
	return rec, rd, nil
}

// visibleChecks are the live checks login may see: those for them, and for
// the admin those that name no one.
func (s *Server) visibleChecks(f connFacts, now int64) []struct {
	HumanCheck
	reading humanCheckReading
} {
	hc := &s.chat.humanChecks
	hc.mu.Lock()
	defer hc.mu.Unlock()
	var out []struct {
		HumanCheck
		reading humanCheckReading
	}
	for name, rd := range hc.recs {
		r := rd.rec
		until := r.liveUntil()
		if until <= now || (rd.target == "" && rd.host == "") {
			continue
		}
		if r.For != "" && !strings.EqualFold(r.For, f.login) {
			continue
		}
		if r.For == "" && f.member {
			continue // a machine's browser is the admin's unless the record names its person
		}
		out = append(out, struct {
			HumanCheck
			reading humanCheckReading
		}{HumanCheck{ThreadID: r.ThreadID, ThreadName: r.ThreadName, ID: r.ID, Host: firstNonEmpty(r.Host, name), Site: r.Site, URL: r.URL, Shape: r.Shape, Message: r.Msg, Until: until, Live: r.live()}, rd})
	}
	return out
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// getHumanChecks is GET /api/chat/humancheck: the caller's live checks.
func (s *Server) getHumanChecks(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if s.chat == nil || !ok || f.login == "" {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	s.refreshHumanChecks(r.Context())
	list := []HumanCheck{}
	for _, c := range s.visibleChecks(f, s.chat.now().UnixMilli()) {
		list = append(list, c.HumanCheck)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, list)
}

// checkFor finds the caller's live check id, or writes a 404.
func (s *Server) checkFor(w http.ResponseWriter, f connFacts, id string) (needsYouRecord, humanCheckReading, bool) {
	for _, c := range s.visibleChecks(f, s.chat.now().UnixMilli()) {
		if c.ID == id {
			if !c.reading.rec.live() {
				writeError(w, http.StatusConflict, "this check's tab cannot be reached from Papaya")
				return needsYouRecord{}, humanCheckReading{}, false
			}
			return c.reading.rec, c.reading, true
		}
	}
	writeError(w, http.StatusNotFound, "no such check now")
	return needsYouRecord{}, humanCheckReading{}, false
}

// cdpSession is one DevTools connection to the check's tab, over the
// machine's verified SSH connection (the port is never exposed further).
type cdpSession struct {
	ws      *websocket.Conn
	release func()
	next    int
}

func (s *Server) openCDP(ctx context.Context, rec needsYouRecord, rd humanCheckReading) (*cdpSession, error) {
	client, release, err := s.sshTo(ctx, rd)
	if err != nil {
		return nil, err
	}
	d := websocket.Dialer{
		HandshakeTimeout: 5 * time.Second,
		NetDialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			c, err := client.Dial("tcp", addr)
			if err != nil {
				return nil, err
			}
			return noDeadlineConn{c}, nil
		},
	}
	u := fmt.Sprintf("ws://127.0.0.1:%d/devtools/page/%s", rec.Devtools.Port, rec.Devtools.TargetID)
	ws, _, err := d.DialContext(ctx, u, nil)
	if err != nil {
		release()
		return nil, err
	}
	// The request's time is the session's: when it ends, the connection is
	// closed, which ends any read or write still waiting.
	go func() {
		<-ctx.Done()
		_ = ws.Close()
	}()
	return &cdpSession{ws: ws, release: release}, nil
}

// noDeadlineConn is a connection over an SSH channel, which has no
// deadlines (golang.org/x/crypto/ssh: "deadline not supported"): setting one
// does nothing, and the session's context closes it instead (openCDP).
type noDeadlineConn struct{ net.Conn }

func (noDeadlineConn) SetDeadline(time.Time) error      { return nil }
func (noDeadlineConn) SetReadDeadline(time.Time) error  { return nil }
func (noDeadlineConn) SetWriteDeadline(time.Time) error { return nil }

func (c *cdpSession) Close() {
	_ = c.ws.Close()
	c.release()
}

// call sends one DevTools command and returns its result.
func (c *cdpSession) call(method string, params any, out any) error {
	c.next++
	id := c.next
	_ = c.ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := c.ws.WriteJSON(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	_ = c.ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		var m struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := c.ws.ReadJSON(&m); err != nil {
			return err
		}
		if m.ID != id {
			continue // an event
		}
		if m.Error != nil {
			return errors.New(m.Error.Message)
		}
		if out != nil {
			return json.Unmarshal(m.Result, out)
		}
		return nil
	}
}

// getHumanCheckScreen is GET /api/chat/humancheck/{id}/screen: a picture of
// the check's tab now (JPEG).
func (s *Server) getHumanCheckScreen(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if s.chat == nil || !ok || f.login == "" {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	s.refreshHumanChecks(r.Context())
	rec, rd, ok := s.checkFor(w, f, r.PathValue("id"))
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	cdp, err := s.openCDP(ctx, rec, rd)
	if err != nil {
		log.Printf("humancheck: %s: could not reach the tab of check %s on %s: %v", f.login, rec.ID, rec.Host, err)
		writeError(w, http.StatusBadGateway, "could not reach the check's tab")
		return
	}
	defer cdp.Close()
	var shot struct {
		Data string `json:"data"`
	}
	if err := cdp.call("Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": 60}, &shot); err != nil {
		log.Printf("humancheck: screenshot of check %s on %s: %v", rec.ID, rec.Host, err)
		writeError(w, http.StatusBadGateway, "could not take the picture")
		return
	}
	img, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		writeError(w, http.StatusBadGateway, "could not take the picture")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/jpeg")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(img)
}

// humanPointer is one of the person's pointer events on the picture: x and y
// as fractions of its width and height.
type humanPointer struct {
	Phase string  `json:"phase"` // down | move | up
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
}

// postHumanCheckPointer is POST /api/chat/humancheck/{id}/pointer: the
// PERSON'S pointer, passed to the check's tab as the same mouse event at the
// same place. Keep the existing phone flow even on strict installations.
// A computer running agents must also be allowed to approve on this hub.
func (s *Server) postHumanCheckPointer(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if s.chat == nil || !ok || f.login == "" || f.node == "" {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	if _, worker := s.machineStanding(r.Context(), f, true); worker {
		if _, allowed := s.approver(w, r); !allowed {
			return
		}
	}
	var p humanPointer
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&p); err != nil ||
		!p.valid() {
		writeError(w, http.StatusBadRequest, `expected {"phase":"down|move|up","x":0..1,"y":0..1}`)
		return
	}
	s.refreshHumanChecks(r.Context())
	rec, rd, ok := s.checkFor(w, f, r.PathValue("id"))
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	cdp, err := s.openCDP(ctx, rec, rd)
	if err != nil {
		writeError(w, http.StatusBadGateway, "could not reach the check's tab")
		return
	}
	defer cdp.Close()
	var lm struct {
		CSSVisualViewport struct {
			ClientWidth  float64 `json:"clientWidth"`
			ClientHeight float64 `json:"clientHeight"`
		} `json:"cssVisualViewport"`
	}
	if err := cdp.call("Page.getLayoutMetrics", map[string]any{}, &lm); err != nil || lm.CSSVisualViewport.ClientWidth <= 0 {
		writeError(w, http.StatusBadGateway, "could not read the tab's size")
		return
	}
	ev := p.event(lm.CSSVisualViewport.ClientWidth, lm.CSSVisualViewport.ClientHeight)
	if err := cdp.call("Input.dispatchMouseEvent", ev, nil); err != nil {
		writeError(w, http.StatusBadGateway, "could not pass it on")
		return
	}
	if p.Phase != "move" {
		log.Printf("humancheck: %s %s on %s (check %s, from node %s)", f.login, p.Phase, rec.Site, rec.ID, f.node)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (p humanPointer) valid() bool {
	return (p.Phase == "down" || p.Phase == "move" || p.Phase == "up") && p.X >= 0 && p.X <= 1 && p.Y >= 0 && p.Y <= 1
}
func (p humanPointer) event(width, height float64) map[string]any {
	ev := map[string]any{
		"x": p.X * width, "y": p.Y * height,
		"button": "left", "pointerType": "mouse",
	}
	switch p.Phase {
	case "down":
		ev["type"], ev["clickCount"], ev["buttons"] = "mousePressed", 1, 1
	case "up":
		ev["type"], ev["clickCount"], ev["buttons"] = "mouseReleased", 1, 0
	default:
		ev["type"], ev["buttons"] = "mouseMoved", 1
		ev["button"] = "none"
	}
	return ev
}
