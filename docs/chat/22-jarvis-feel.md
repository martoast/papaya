# 22. The Conductor's voice: the "Jarvis" feel

Alex, 2026-12-07: "something is just not feeling quite right about it
still … our vision needs to be clear about this Jarvis feel, which is what we
are really going for." This is the shared target for Henry2, Neon and Sol.

## The feel, in one line

A presence that is always there, knows everything going on, speaks first when
it matters, answers at once, never chatters, and gets things done, so that
talking to it feels like talking to a brilliant chief of staff, not operating
a phone app.

## What that means, concretely

1. **Always there, invisible until needed.** "Hey Jarvis" from across the
   room; no screen, tap or app needed. Ends by itself when the conversation
   is over ("that's all", or silence); no hang-up ritual, no cost while idle.
2. **Instant.** The first sound within about a second of the person stopping.
   Status questions are answered from what it already knows, never "let me
   check" for something it was told. Real work is acknowledged at once and
   reported when done.
3. **Knows the situation.** It opens with what matters ("Neon needs you;
   the builder finished"), knows what is on screen, remembers earlier calls
   ("the migration you asked about this morning is done").
4. **Speaks first when it matters, otherwise silent.** It interrupts only for
   what the person would want to be interrupted for; everything else waits
   for a pause or the next call.
5. **Brief, warm, dry.** One to three spoken sentences. No reading of lists,
   ids or markdown. A consistent character and voice.
6. **Gets things done.** "Tell the builder to run the tests" happens; it says
   what it did in past tense only once it is true; it follows through and
   reports back, even after the call.
7. **Trustworthy.** It never claims what did not happen, never acts beyond
   what the person may do, and the person can always see what it did
   (the Conductor chat is the record).

## Where it stands (branch voice-live, try-out pilot-voicelive4)

- Built: GPT-Live client delegation; each request carries the call so far;
  opening status and greeting in the session's input; the training's
  four-part prompt plus a personality; a Decisions trigger correcting
  unconfirmed "done" claims; unprompted updates when agents start, finish,
  stop or need the person; "since your last call"; what is on screen;
  on-device "Hey Jarvis" wake word (openWakeWord) with a 45 s quiet hang-up.
- Alex tested on the try-out: calls work; the wake loop after hang-up and the
  over-eager claim correction are fixed; an invalid_value after 30 s is
  being traced (now logged with the field and our event).
- Still "not feeling quite right". Likely gaps, to confirm:
  - **Latency of real answers:** anything beyond status goes through a full
    Conductor turn (20-40 s). The voice only knows names and states (Sol's
    rule: status fields only to the provider), so "what did Neon say?"
    always waits.
  - **The call screen** still looks and behaves like a phone call (timer,
    hang-up button), not an ambient presence.
  - **Ending:** a woken call only ends on 45 s of silence; "thanks, that's
    all" does not end it.
  - **Voice and character:** the default voice ("marin"); persona text only.
  - **Earcons and state:** a single chime on wake; no sound for "listening",
    "working on it", "done", "going to sleep".
  - **Memory:** nothing carries across calls except state changes.

## Constraints that stay

From Sol's reviews: no spoken approvals of tool permissions in this
release; the call carries its device's authority only and is fenced on
revocation; only approved fields reach the voice provider unless Sol rules
otherwise; nothing secret in logs or frames.

## Who does what (overnight, Alex asleep, his go to do what we recommend)

- **Sol:** review voice-live against this feel and the constraints; rule on
  (a) giving the voice model the agents' recent answers (instant answers),
  (b) a spoken "go ahead" for sends the Conductor already queues today, and
  (c) anything in the current build that undermines trust.
- **Neon:** the experience on screen and in sound: an ambient call view (a
  presence, captions, what it is doing), earcons, wake-mode feedback, the
  phone. Build it on a branch off voice-live.
- **Henry2:** the hub side: ending by voice, latency (instant answers once
  Sol rules), memory across calls, voice and persona, the invalid_value
  trace. Integrates the branches.
- **Henry:** try-out deploys and log lines. **Main changes only with Alex
  awake to try it.**

## Alex's decisions (2026-12-07)

- **It acts without asking.** "If this is going to feel like a true Jarvis
  then it needs to just do shit and not be asking me for manual
  confirmation all the time." Spoken requests go to the Conductor at once;
  no browser confirmation card, no spoken "go ahead" step. This overrides
  the confirmed-drafts request in Sol's review of 41cc8bb (and repeats his
  2026-12-06 decision). What keeps it trustworthy instead: only the
  person's own words form the command; the call carries its device's
  authority and is fenced on revocation; the claim check corrects "done"
  that is not confirmed; the Conductor chat is the record of what was done.
- **Instant answers: the opt-in readout is on for Alex**
  (PAPAYA_VOICE_READOUT=<his login>, a per-person list; Sol pointed out a
  hub-wide switch would opt in every owner): the voice knows each agent's state, the first
  sentence it last said and the question it waits on (the Conductor's
  overview board, his own agents only). Off by default for anyone else.
