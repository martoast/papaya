package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"
)

// POST /api/notify (Alex, 2026-12-18: polycopy's alert timer, a script with
// no agent or model, needs a private phone push to him): the caller's own
// devices get a push, from a script on one of their machines, called over
// the tailnet like papaya-status (the node's owner is the caller; nothing
// else to sign). It only ever reaches the caller, never another person.
//
//	curl -sS -X POST -H 'Content-Type: application/json' \
//	  --data '{"title":"polycopy","body":"paper recorder stopped","tag":"polycopy-paper"}' \
//	  "$(cat ~/.config/papaya/url)/api/notify"
//
// A tag collapses repeats on the phone: a new push with the tag of one still
// shown replaces it (use the same tag for the failure and its recovery).
// Answers {"sent": n}: n is how many of their devices took it (0: no device
// has notifications on).

// notifyPerHour caps a person's script pushes, so a looping script cannot
// flood their phone.
const notifyPerHour = 30

type notifyLimiter struct {
	mu   sync.Mutex
	sent map[string][]time.Time
}

func (l *notifyLimiter) allow(login string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sent == nil {
		l.sent = map[string][]time.Time{}
	}
	keep := l.sent[login][:0]
	for _, t := range l.sent[login] {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	if len(keep) >= notifyPerHour {
		l.sent[login] = keep
		return false
	}
	l.sent[login] = append(keep, now)
	return true
}

func (s *Server) postNotify(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}
	var req struct {
		Title string `json:"title"`
		Body  string `json:"body"`
		Tag   string `json:"tag"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: want {title, body, tag}")
		return
	}
	title, body := cleanLabel(req.Title, 80), cleanLabel(req.Body, 300)
	if body == "" {
		writeError(w, http.StatusBadRequest, "body is required")
		return
	}
	if title == "" {
		title = "Papaya"
	}
	tag := "notify"
	if t := cleanLabel(req.Tag, 60); t != "" {
		tag = "notify-" + t // never one of Papaya's own tags
	}
	if !s.notifyLimit.allow(sc.user, time.Now()) {
		writeError(w, http.StatusTooManyRequests, "at most 30 pushes an hour")
		return
	}
	sent, err := s.chat.Notify(r.Context(), sc.user, Notification{Title: title, Body: body, URL: "/", Tag: tag})
	if errors.Is(err, ErrPushOff) {
		writeError(w, http.StatusServiceUnavailable, "phone notifications are off on this hub")
		return
	}
	if err != nil && sent == 0 {
		writeError(w, http.StatusBadGateway, "the push service did not take it")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"sent": sent})
}
