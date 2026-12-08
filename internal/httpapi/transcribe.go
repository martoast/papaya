package httpapi

import (
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/hub"
	"github.com/martoast/papaya/internal/transcribe"
)

// Capabilities tells the frontend which optional features are configured, so it
// can hide a control rather than offer one that always fails.
type Capabilities struct {
	Transcription bool   `json:"transcription"`
	MaxUploadMB   int64  `json:"maxUploadMB"`
	MaxAudioMB    int64  `json:"maxAudioMB"`
	MaxSessions   int    `json:"maxSessions"`
	DefaultUser   string `json:"defaultUser"`
	// VoiceSettable says the voice key can be pasted (or removed) in the app.
	VoiceSettable bool `json:"voiceSettable"`
	// Role is "admin" (full access) or "member" (a teammate limited to their
	// own machines), so the app can leave out what a member cannot use.
	Role string `json:"role"`
	// Chat is true exactly when chat is enabled on this server, so the page
	// offers chat (its Devices menu) only then and never probes chat routes
	// on a hub without it.
	Chat bool `json:"chat"`
	// Accounts is true when this hub holds provider accounts, so the page
	// asks for them only then (the route answers 404 otherwise, which a
	// browser logs as an error).
	Accounts bool `json:"accounts"`
}

func (s *Server) capabilities(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}
	role := "admin"
	if sc.member {
		role = "member"
	}
	writeJSON(w, http.StatusOK, Capabilities{
		Transcription: s.transcriber.Enabled(),
		MaxUploadMB:   s.opts.MaxUploadBytes >> 20,
		MaxAudioMB:    s.opts.MaxAudioBytes >> 20,
		MaxSessions:   s.opts.MaxSessions,
		DefaultUser:   s.opts.DefaultSSHUser,
		VoiceSettable: !sc.member && s.transcriber != nil && s.opts.VoiceKeyPath != "" && !s.opts.VoiceKeyFromEnv,
		Role:          role,
		Chat:          s.chat != nil,
		Accounts:      s.chat != nil && s.chat.opts.ProviderAccounts != nil && s.chat.opts.ProviderAccounts.Vault != nil,
	})
}

// transcribeAudio converts a recording to text. It has two modes, chosen by
// exactly one query parameter (400 when both or neither is given):
//
//   - ?session=<terminal session id>: the transcript is injected at that
//     terminal's shell cursor, the same way an uploaded image's path is
//     injected, and returned as {"text", "languages", "injected"};
//   - ?thread=<chat thread id>: the transcript is only returned, as
//     {"text": ...}, for the page to put in the thread's message box; nothing
//     is injected or written anywhere (transcribeForThread).
//
// The audio streams through to the upstream API; it is never buffered here.
func (s *Server) transcribeAudio(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	if q.Has("session") == q.Has("thread") {
		writeError(w, http.StatusBadRequest, "give exactly one of session (to type into a terminal) or thread (to get the text for a chat)")
		return
	}
	if q.Has("thread") {
		s.transcribeForThread(w, r, q.Get("thread"))
		return
	}
	user := sc.user

	if !s.transcriber.Enabled() {
		writeError(w, http.StatusServiceUnavailable,
			"voice transcription is not configured (set PAPAYA_OPENAI_API_KEY)")
		return
	}

	if !s.transcribeLimit.allow(user, time.Now()) {
		log.Printf("rate limited: %s exceeded the transcription budget", user)
		writeError(w, http.StatusTooManyRequests,
			"too many transcription requests, try again shortly")
		return
	}

	// A session is required: the transcript is injected into its stdin, and
	// ownership must be checked before anything is sent upstream.
	sess, err := s.sessionFor(sc, r.URL.Query().Get("session"))
	if err != nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, s.opts.MaxAudioBytes)

	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "expected a multipart body")
		return
	}

	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "malformed multipart body")
			return
		}
		if part.FileName() == "" {
			part.Close()
			continue
		}

		// Host names are the terms most often misheard, and papaya already
		// knows them, so they are passed as keywords for this request.
		res, err := s.transcriber.Transcribe(r.Context(), part.FileName(), part, s.transcriptionKeywords(sess))
		part.Close()

		if err != nil {
			switch {
			case errors.Is(err, transcribe.ErrNotConfigured):
				writeError(w, http.StatusServiceUnavailable, "voice transcription is not configured")
			case isTooLarge(err):
				writeError(w, http.StatusRequestEntityTooLarge, "recording exceeds the audio size limit")
			default:
				log.Printf("transcription for session %s failed: %v", sess.ID, err)
				writeError(w, http.StatusBadGateway, sanitizeUpstream(err))
			}
			return
		}

		if res.Text == "" {
			writeJSON(w, http.StatusOK, map[string]any{"text": "", "injected": false})
			return
		}

		// Cancelled in the app while the words were on their way back: the
		// person changed their mind, so nothing is typed.
		if r.Context().Err() != nil {
			log.Printf("transcription for session %s cancelled; not typing it", sess.ID)
			return
		}

		// Injected without a trailing newline: the user reads it and decides.
		injected := true
		if err := sess.InjectText(res.Text); err != nil {
			if errors.Is(err, hub.ErrNotConnected) {
				injected = false
			} else {
				log.Printf("injecting transcript into session %s: %v", sess.ID, err)
				injected = false
			}
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"text":      res.Text,
			"languages": res.Languages,
			"injected":  injected,
		})
		return
	}

	writeError(w, http.StatusBadRequest, "no audio part in request")
}

// transcribeForThread is the chat mode of POST /api/transcribe: the
// transcript comes back as {"text": "..."} and nothing is injected into any
// terminal or written to any thread. The rules are the terminal mode's (the
// same multipart body and audio size limit, the same per-person rate limit,
// the same key handling, and the Origin check every mutating route passes)
// plus chat's: chat must be on (404 when it is not, as for any chat route on
// a hub without chat), and the caller must be allowed to see the thread by
// the chat visibility rule, a thread they may not see answering exactly as a
// missing one (404), before anything is sent upstream.
func (s *Server) transcribeForThread(w http.ResponseWriter, r *http.Request, threadID string) {
	if s.chat == nil {
		writeError(w, http.StatusNotFound, notFoundBody)
		return
	}
	f, ok := factsOf(r)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	sc, err := s.scopeFor(f)
	if err != nil {
		writeError(w, http.StatusNotFound, notFoundBody)
		return
	}
	if !s.transcriber.Enabled() {
		writeError(w, http.StatusServiceUnavailable,
			"voice transcription is not configured (set PAPAYA_OPENAI_API_KEY)")
		return
	}
	if !s.transcribeLimit.allow(sc.user, time.Now()) {
		log.Printf("rate limited: %s exceeded the transcription budget", sc.user)
		writeError(w, http.StatusTooManyRequests,
			"too many transcription requests, try again shortly")
		return
	}
	t, found, err := s.visibleThread(r.Context(), sc, threadID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the thread")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, notFoundBody)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, s.opts.MaxAudioBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "expected a multipart body")
		return
	}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "malformed multipart body")
			return
		}
		if part.FileName() == "" {
			part.Close()
			continue
		}
		res, err := s.transcriber.Transcribe(r.Context(), part.FileName(), part, s.keywordsFor(t.SSHUser))
		part.Close()
		if err != nil {
			switch {
			case errors.Is(err, transcribe.ErrNotConfigured):
				writeError(w, http.StatusServiceUnavailable, "voice transcription is not configured")
			case isTooLarge(err):
				writeError(w, http.StatusRequestEntityTooLarge, "recording exceeds the audio size limit")
			default:
				log.Printf("transcription for thread %s failed: %v", t.ID, err)
				writeError(w, http.StatusBadGateway, sanitizeUpstream(err))
			}
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"text": res.Text})
		return
	}
	writeError(w, http.StatusBadRequest, "no audio part in request")
}

// keywordsFor is the hint list of a chat transcription: the thread's account
// and every configured host name, with short forms. (A thread's machine is a
// verified identity key, not a name anyone says.)
func (s *Server) keywordsFor(user string) []string {
	words := make([]string, 0, len(s.opts.StaticHosts)*2+1)
	if user != "" {
		words = append(words, user)
	}
	words = append(words, s.opts.StaticHosts...)
	for _, h := range s.opts.StaticHosts {
		if i := strings.Index(h, "."); i > 0 {
			words = append(words, h[:i])
		}
	}
	return words
}

// transcriptionKeywords builds the per-request hint list: the session's own
// host, plus every configured host name.
func (s *Server) transcriptionKeywords(sess *hub.Session) []string {
	view := sess.View()

	words := make([]string, 0, len(s.opts.StaticHosts)+4)
	words = append(words, view.Host, view.User)
	words = append(words, s.opts.StaticHosts...)

	// Short forms too: "devbox-1.tailnet.ts.net" is never spoken in full.
	for _, h := range s.opts.StaticHosts {
		if i := strings.Index(h, "."); i > 0 {
			words = append(words, h[:i])
		}
	}
	return words
}

// sanitizeUpstream keeps upstream detail useful without leaking configuration.
func sanitizeUpstream(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "API key was rejected"):
		return "the transcription API key was rejected"
	case strings.Contains(msg, "rate limit"):
		return "transcription rate limit reached, try again shortly"
	case strings.Contains(msg, "context deadline"), strings.Contains(msg, "timeout"):
		return "transcription timed out"
	default:
		return "transcription failed"
	}
}
