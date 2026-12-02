package httpapi

// Test seams for the external test package. They exist only in test builds.

// AllowManyPeople lifts the single-person pilot's rule (pilotOnePerson) for
// c, for the tests that exercise teams on chat.
func AllowManyPeople(c *Chat) { c.onePerson = false }

// SetSocketBeforeWrite makes every chat socket's writer call f as it takes a
// frame from its queue, before the frame's guard is asked. Set it before any
// socket opens.
func SetSocketBeforeWrite(c *Chat, f func()) { c.beforeWrite = f }

// SetFrameQueued makes every chat socket call f after it queued a protected
// frame. Set it before any socket opens.
func SetFrameQueued(c *Chat, f func(v any)) { c.frameQueued = f }
