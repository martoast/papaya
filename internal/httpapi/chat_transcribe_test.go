package httpapi_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/transcribe"
	"github.com/martoast/papaya/internal/tsnode"
	"github.com/martoast/papaya/test/harness"
)

// ---- voice for chat: POST /api/transcribe?thread=<id> returns the text ----

func fakeTranscriber(t *testing.T) (*harness.FakeOpenAI, *transcribe.Client) {
	t.Helper()
	fake := harness.NewFakeOpenAI(t)
	return fake, transcribe.New(transcribe.Options{APIKey: "sk-test-key", BaseURL: fake.BaseURL(), Model: "gpt-transcribe"})
}

// postAudio posts one recording to url as the page does (multipart, field
// "audio"), with the page's Origin, or another site's when crossOrigin.
func postAudio(t *testing.T, base, query string, crossOrigin bool) (int, []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("audio", "recording.webm")
	require.NoError(t, err)
	_, _ = part.Write([]byte("fake audio bytes"))
	require.NoError(t, mw.Close())
	req, err := http.NewRequest(http.MethodPost, base+"/api/transcribe"+query, &buf)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", base)
	if crossOrigin {
		req.Header.Set("Origin", "https://elsewhere.example")
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, body
}

// The thread mode answers {"text": ...} and nothing else: nothing is
// written to the store (no item, no event, no outbox row) and nothing is
// injected anywhere. A thread the caller may not see answers exactly as a
// missing one, before anything is sent upstream; both or neither parameter
// is refused; the Origin rule holds.
func TestTranscribeForAThreadReturnsTheText(t *testing.T) {
	fake, tr := fakeTranscriber(t)
	fake.Text = "please run the tests"
	f := newChatFix(t, fixOpts{transcriber: tr})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	srv := f.server(rootPhone).URL

	writes, events := f.db.writes.Load(), f.eventCount()
	items, _, err := f.mem.ListItems(t.Context(), th.ID, 0, "")
	require.NoError(t, err)

	code, body := postAudio(t, srv, "?thread="+th.ID, false)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	var out map[string]any
	require.NoError(t, json.Unmarshal(body, &out))
	require.Equal(t, map[string]any{"text": "please run the tests"}, out)
	require.Equal(t, 1, fake.Calls())
	require.Contains(t, fake.Keywords(), th.SSHUser, "the thread's account is a hint")

	require.Equal(t, writes, f.db.writes.Load(), "the store was written")
	require.Equal(t, events, f.eventCount(), "an event was recorded")
	after, _, err := f.mem.ListItems(t.Context(), th.ID, 0, "")
	require.NoError(t, err)
	require.Equal(t, len(items), len(after), "an item was added to the thread")
	require.Empty(t, f.outboxKinds(th.ID), "something was queued for the agent")

	// An empty transcript is an empty text, still nothing written.
	fake.Text = ""
	code, body = postAudio(t, srv, "?thread="+th.ID, false)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	require.JSONEq(t, `{"text":""}`, string(body))
	require.Equal(t, writes, f.db.writes.Load())

	// Visibility: a teammate does not see root's thread; it answers as a
	// missing one, and nothing goes upstream.
	calls := fake.Calls()
	codeHidden, hidden := postAudio(t, f.server(alicePhone).URL, "?thread="+th.ID, false)
	codeMissing, missing := postAudio(t, srv, "?thread=t_no_such_thread", false)
	require.Equal(t, http.StatusNotFound, codeHidden)
	require.Equal(t, http.StatusNotFound, codeMissing)
	require.Equal(t, string(missing), string(hidden), "an invisible thread answers differently from a missing one")
	require.Equal(t, calls, fake.Calls(), "audio was sent upstream for a thread the caller cannot see")

	// Exactly one of session or thread.
	for _, q := range []string{"", "?session=s1&thread=" + th.ID, "?thread=" + th.ID + "&session="} {
		code, body := postAudio(t, srv, q, false)
		require.Equalf(t, http.StatusBadRequest, code, "%q: %s", q, body)
		require.Contains(t, string(body), "exactly one of session")
	}
	// The Origin rule of every mutating route: another site's page is refused.
	code, _ = postAudio(t, srv, "?thread="+th.ID, true)
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, calls, fake.Calls())
	require.Equal(t, writes, f.db.writes.Load())
}

// Chat off: the thread mode answers 404, on a hub whose single-person pilot
// switched chat off (a second person) and on a hub without chat at all.
func TestTranscribeForAThreadNeedsChat(t *testing.T) {
	fake, tr := fakeTranscriber(t)
	f := newChatFix(t, fixOpts{onePerson: true, transcriber: tr})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	code, body := postAudio(t, f.server(rootPhone).URL, "?thread="+th.ID, false)
	require.Equalf(t, http.StatusOK, code, "chat on: %s", body)

	require.NoError(t, f.settings.SetTeam([]setup.Member{{Login: alice, Machines: []string{"box"}}}, func(l string) bool { return l == root }))
	code, body = postAudio(t, f.server(rootPhone).URL, "?thread="+th.ID, false)
	require.Equalf(t, http.StatusNotFound, code, "chat off: %s", body)

	calls := fake.Calls()
	api := httpapi.NewWithTranscriber(nil, tsnode.NewAuth(rootPhone, map[string]bool{root: true}, nil), nil, nil, tr,
		httpapi.Options{Hostname: "papaya", DefaultSSHUser: "dev"})
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)
	code, body = postAudio(t, srv.URL, "?thread="+th.ID, false)
	require.Equalf(t, http.StatusNotFound, code, "no chat: %s", body)
	require.Equal(t, calls, fake.Calls())
}
