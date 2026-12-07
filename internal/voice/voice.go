// Package voice is the hub's side of a voice call to a person's Conductor
// (docs: henry briefs/papaya-conductor.md). The browser sends its WebRTC
// offer to the hub; a Driver opens the call with the voice provider, holds a
// server-side control connection, and reports what was said. The hub hands
// each request to the Conductor chat and gives the answer back to be spoken.
//
// The provider key never leaves the hub: the browser gets only the SDP answer.
package voice

import (
	"context"
	"errors"
)

// Event kinds a Call reports.
const (
	EventCaption  = "caption"  // Who said Text (Final when the utterance ended)
	EventDelegate = "delegate" // the voice model handed a request over: Delegation, Text (the caller's words)
	EventState    = "state"    // State: listening | speaking | paused
	EventEnded    = "ended"    // Reason: close_requested | expired | idle | error | ...
	EventError    = "error"    // Text: the provider's error, in words (no secret)
	// EventCheck: a check on what the voice model said (Options.Checks)
	// answered: Check names it, Probability is how likely it holds.
	EventCheck = "check"
)

// Who spoke a caption.
const (
	WhoYou   = "you"
	WhoAgent = "agent"
)

// Event is one thing that happened on a call.
type Event struct {
	Kind       string
	Who        string
	Text       string
	Final      bool
	Delegation string
	State      string
	Reason     string
	// Seconds is the provider's billed time so far, when it says.
	Seconds float64
	// Context (EventDelegate) is the call so far, both sides, most recent
	// last: the provider gives a delegation no transcript, so the app sends
	// it on (GPT-Live training, lesson 7).
	Context string
	// Check and Probability (EventCheck).
	Check       string
	Probability float64
}

// Check is a yes/no question asked about what the voice model says, as it
// says it (a GPT-Live Decisions trigger on the output transcript).
type Check struct {
	Name         string
	Instructions string
	// OnPerson asks it about what the person says (the input transcript)
	// instead of what the voice model says.
	OnPerson bool
}

// Options start a call.
type Options struct {
	Instructions string // the voice model's standing instructions
	Context      string // what it should know from the start (the overview)
	// Opening, when set, is what the voice model is asked to do first
	// (greet the caller); it is given with Context in the session's
	// initial input, so both are there before the first word.
	Opening string
	// Checks are asked about the voice model's own speech.
	Checks []Check
}

// Call is one live call.
type Call interface {
	ID() string
	// Events reports what happens on the call. It is closed when the call ends.
	Events() <-chan Event
	// Say has the voice model tell the caller text, in its own words
	// (delegation may be "" for something not asked for).
	Say(ctx context.Context, delegation, text string) error
	// Know gives the voice model context it should not say aloud.
	Know(ctx context.Context, delegation, text string) error
	// Instruct gives the voice model a directive for what it says next
	// (a correction, exact words).
	Instruct(ctx context.Context, text string) error
	// End closes the call.
	End(ctx context.Context) error
}

// Driver opens calls with one voice provider.
type Driver interface {
	// Start opens a call from the browser's SDP offer and returns the call
	// and the SDP answer for the browser.
	Start(ctx context.Context, sdpOffer string, o Options) (Call, string, error)
}

// ErrOff is returned when no voice provider is configured.
var ErrOff = errors.New("voice calls are not set up on this hub")
