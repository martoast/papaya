package httpapi_test

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
)

// Review chat-attach-5ebe9a9, blocking 1: a download hands its headers and
// each chunk to the connection under the gate's read side, each admitted by
// its own check. These tests put a barrier at each handoff.

// serveChunk is the hub's chunk of a download (chat_attach.go).
const serveChunk = 32 << 10

// download is what a client received for one attachment request.
type download struct {
	status int
	header http.Header
	body   []byte
	err    error // reading the body: set when the response was cut
}

// getAttachmentAs fetches attachment id as caller with one optional request
// header, keeping whatever arrived before the response ended or was cut.
func (f *chatFix) getAttachmentAs(caller ident, id string, hdr [2]string) download {
	srv := f.server(caller)
	req, err := http.NewRequest("GET", srv.URL+"/api/attachments/"+id, nil)
	if err != nil {
		return download{err: err}
	}
	if hdr[0] != "" {
		req.Header.Set(hdr[0], hdr[1])
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		return download{err: err}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return download{status: resp.StatusCode, header: resp.Header, body: body, err: err}
}

// revokeAlice removes alice from the team (a policy transition, which takes
// the gate's write side) and returns the answer's status. It does not use
// require, so it may run on another goroutine.
func (f *chatFix) revokeAlice(cookie string) int {
	srv := f.server(rootPhone)
	raw, _ := json.Marshal(map[string]any{"members": []setup.Member{{Login: bob, Machines: []string{"bobbox"}}}})
	req, err := http.NewRequest("PUT", srv.URL+"/api/team", bytes.NewReader(raw))
	if err != nil {
		return 0
	}
	req.Header.Set("Origin", srv.URL)
	req.AddCookie(&http.Cookie{Name: "papaya_chat_session", Value: cookie})
	resp, err := srv.Client().Do(req)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

// bigAttachment records an attachment of alice's of size bytes (served as an
// image: what is served is not inspected again) in a thread of hers.
func bigAttachment(t *testing.T, f *chatFix, size int) (agent.Attachment, []byte) {
	t.Helper()
	data := make([]byte, size)
	_, err := rand.Read(data)
	require.NoError(t, err)
	hers := f.createThread(alicePhone, "", map[string]string{"machine": "spare", "cwd": "/work/alice"})
	return f.storeRaw(hers.ID, alice, "big.png", "image/png", agent.AttachImage, data), data
}

// handoffCases are the requests and how many bounded writes each makes for
// a 100 000 byte attachment: the headers, then its chunks.
func handoffCases(etag string) []struct {
	name   string
	hdr    [2]string
	writes int
	want   int // the status when nothing is revoked
	span   int // the bytes the full answer carries
} {
	return []struct {
		name   string
		hdr    [2]string
		writes int
		want   int
		span   int
	}{
		{"plain", [2]string{}, 5, http.StatusOK, 100_000},
		{"range", [2]string{"Range", "bytes=0-70000"}, 4, http.StatusPartialContent, 70_001},
		{"conditional", [2]string{"If-None-Match", etag}, 1, http.StatusNotModified, 0},
	}
}

// A revocation that completes before a bounded write is admitted means that
// write, and every later one, never happens: before the headers, a 404 with
// no byte of the attachment; before the first or a later chunk, the
// response is cut after the writes admitted before it.
func TestDownloadRevokedBeforeEachHandoff(t *testing.T) {
	for _, tc := range handoffCases("") {
		for stage := 0; stage < tc.writes && stage < 3; stage++ {
			t.Run(fmt.Sprintf("%s/%d", tc.name, stage), func(t *testing.T) {
				f, phone, _ := attachFix(t)
				a, data := bigAttachment(t, f, 100_000)
				hdr := tc.hdr
				if tc.name == "conditional" {
					hdr[1] = `"` + a.SHA256 + `"`
				}
				paused, resume := make(chan struct{}), make(chan struct{})
				unpause := sync.OnceFunc(func() { close(resume) })
				defer unpause()
				var once sync.Once
				var mu sync.Mutex
				admitted := []int{}
				httpapi.SetServeHandoff(f.chat, func(n int) {
					if n == stage {
						once.Do(func() {
							close(paused)
							<-resume
						})
					}
				}, func(n int) {
					mu.Lock()
					admitted = append(admitted, n)
					mu.Unlock()
				})
				done := make(chan download, 1)
				go func() { done <- f.getAttachmentAs(alicePhone, a.ID, hdr) }()
				select {
				case <-paused:
				case <-time.After(5 * time.Second):
					t.Fatal("the download never reached the barrier")
				}
				require.Equal(t, http.StatusOK, f.revokeAlice(phone))
				unpause()
				r := <-done
				mu.Lock()
				got := slices.Clone(admitted)
				mu.Unlock()
				want := make([]int, stage)
				for i := range want {
					want[i] = i
				}
				require.Equal(t, want, got, "a write was admitted after the revocation completed")
				if stage == 0 {
					require.NoError(t, r.err)
					require.Equalf(t, http.StatusNotFound, r.status, "%s", r.body)
					require.Empty(t, r.header.Get("ETag"))
					require.Empty(t, r.header.Get("Content-Disposition"))
					require.False(t, bytes.Contains(r.body, data[:16]), "a byte of the attachment went out")
					return
				}
				require.Equal(t, tc.want, r.status, "the headers were admitted before the revocation")
				require.Error(t, r.err, "the response must be cut")
				require.Equal(t, data[:(stage-1)*serveChunk], r.body, "only the chunks admitted before the revocation arrive")
			})
		}
	}
}

// A revocation that starts while a bounded write is admitted waits for that
// one write, and no later write is admitted.
func TestDownloadRevocationWaitsForTheAdmittedWrite(t *testing.T) {
	for _, tc := range handoffCases("") {
		for stage := 0; stage < tc.writes && stage < 3; stage++ {
			t.Run(fmt.Sprintf("%s/%d", tc.name, stage), func(t *testing.T) {
				f, phone, _ := attachFix(t)
				a, data := bigAttachment(t, f, 100_000)
				hdr := tc.hdr
				if tc.name == "conditional" {
					hdr[1] = `"` + a.SHA256 + `"`
				}
				held, release := make(chan struct{}), make(chan struct{})
				let := sync.OnceFunc(func() { close(release) })
				defer let()
				var once sync.Once
				var last atomic.Int32
				last.Store(-1)
				httpapi.SetServeHandoff(f.chat, nil, func(n int) {
					last.Store(int32(n))
					if n == stage {
						once.Do(func() {
							close(held)
							<-release
						})
					}
				})
				done := make(chan download, 1)
				go func() { done <- f.getAttachmentAs(alicePhone, a.ID, hdr) }()
				select {
				case <-held:
				case <-time.After(5 * time.Second):
					t.Fatal("the download never reached the barrier")
				}
				revoked := make(chan int, 1)
				go func() { revoked <- f.revokeAlice(phone) }()
				require.Eventually(t, func() bool { return httpapi.GateWriterWaiting(f.chat) }, 5*time.Second, time.Millisecond,
					"the revocation never reached the gate")
				select {
				case <-revoked:
					t.Fatal("the revocation completed while a write was admitted")
				case <-time.After(50 * time.Millisecond):
				}
				let()
				select {
				case code := <-revoked:
					require.Equal(t, http.StatusOK, code)
				case <-time.After(5 * time.Second):
					t.Fatal("the revocation never completed")
				}
				r := <-done
				require.Equal(t, int32(stage), last.Load(), "a write was admitted after the revocation")
				require.Equal(t, tc.want, r.status, "the admitted headers went out")
				if stage+1 < tc.writes {
					require.Error(t, r.err, "the response must be cut")
				}
				require.Equal(t, data[:min(stage*serveChunk, tc.span)], r.body, "exactly the admitted writes arrive")
			})
		}
	}
}

// A stalled client cannot hold a revocation off for longer than one write's
// deadline: the admitted write fails at its deadline, the read side is
// released, the revocation completes, and nothing more is admitted.
func TestDownloadStalledWriterIsBounded(t *testing.T) {
	f := newChatFix(t, fixOpts{attachments: true, writeTimeout: 2 * time.Second})
	phone := f.bootstrap()
	f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	a, _ := bigAttachment(t, f, 24<<20)
	var admitted atomic.Int32
	httpapi.SetServeHandoff(f.chat, nil, func(int) { admitted.Add(1) })

	conn, err := net.Dial("tcp", f.server(alicePhone).Listener.Addr().String())
	require.NoError(t, err)
	defer conn.Close()
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetReadBuffer(4096)
	}
	_, err = fmt.Fprintf(conn, "GET /api/attachments/%s HTTP/1.1\r\nHost: papaya\r\n\r\n", a.ID)
	require.NoError(t, err)
	// The client reads nothing more: the hub's writes fill the buffers and
	// stall. Wait until no write has been admitted for a while.
	prev, still := int32(-1), 0
	for still < 6 {
		time.Sleep(50 * time.Millisecond)
		if n := admitted.Load(); n == prev {
			still++
		} else {
			prev, still = n, 0
		}
	}
	require.Positive(t, prev)
	stalledAt := admitted.Load()
	revoked := make(chan int, 1)
	go func() { revoked <- f.revokeAlice(phone) }()
	select {
	case code := <-revoked:
		require.Equal(t, http.StatusOK, code)
	case <-time.After(8 * time.Second):
		t.Fatal("a stalled client held the revocation off past the write deadline")
	}
	require.Equal(t, stalledAt, admitted.Load(), "a write was admitted after the revocation")
	// The response was cut: the client reads what was buffered, then EOF,
	// short of the attachment.
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(conn)
	status, _ := br.ReadString('\n')
	require.True(t, strings.HasPrefix(status, "HTTP/1.1 200"), status)
	n, _ := io.Copy(io.Discard, br)
	require.Less(t, n, int64(24<<20), "the whole attachment went out")
}
