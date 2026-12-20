package threads

// Drivers (Alex, 2026-12-19: "the Papaya session is its own chat, and you
// add whatever model you want to interact with it"). A chat's loaded engine
// is its Agent, Account, Model and Effort; its default driver is Home* when
// set, else the loaded engine. A message may ask for another driver for
// itself alone (UserMessage.Driver): when its run starts, the engine is
// brought to that driver (a live model change, or a switch of agent or
// account through the switch machinery, switch.go, with the conversation
// handed over), and the next run without one brings it back to the
// default. thread.set still changes the default ("from now on").

import (
	"fmt"

	"github.com/martoast/papaya/internal/agent"
)

// engine is a thread's loaded engine as a driver.
func engine(t agent.Thread) agent.Driver {
	return agent.Driver{Agent: t.Agent, Account: t.Account, Model: t.Model, Effort: t.Effort}
}

// homeOf is the thread's default driver.
func homeOf(t agent.Thread) agent.Driver {
	if t.HomeAgent != "" {
		return agent.Driver{Agent: t.HomeAgent, Account: t.HomeAccount, Model: t.HomeModel, Effort: t.HomeEffort}
	}
	return engine(t)
}

func sameEngine(a, b agent.Driver) bool {
	return a.Agent == b.Agent && a.Account == b.Account && a.Model == b.Model && a.Effort == b.Effort
}

// keepHome records the default before the loaded engine leaves it.
func keepHome(t *agent.Thread) {
	if t.HomeAgent == "" {
		t.HomeAgent, t.HomeAccount, t.HomeModel, t.HomeEffort = t.Agent, t.Account, t.Model, t.Effort
	}
}

// settleHome forgets the default once the loaded engine is it again.
func settleHome(t *agent.Thread) {
	if t.HomeAgent != "" && sameEngine(engine(*t), homeOf(*t)) {
		t.HomeAgent, t.HomeAccount, t.HomeModel, t.HomeEffort = "", "", "", ""
	}
}

// checkDriver is the driver a message asked for, completed from the chat's
// default and judged the way a switch is (DriverCheck): nil when it is the
// default. Only the person chooses one; an agent's or a linked hub's
// message runs on the chat's default.
func (a *actor) checkDriver(c cmdMsg, b *batch, d agent.Driver) (*agent.Driver, *agent.Ack) {
	cmd := c.cmd
	// The person, or a teammate the chat is shared with on this same
	// Papaya (a collaborator, who may bring their own account): never an
	// agent, nor anyone on a linked Papaya.
	collaborator := c.caller.Linked != nil && c.caller.Linked.Person && c.caller.Linked.Link == "local"
	if (c.caller.AgentOf != "" && !collaborator) || (c.caller.Linked != nil && !collaborator) || c.caller.TeamMessage {
		ack := nack(cmd, CodeForbidden, "only a person chooses the model a message is answered with")
		return nil, &ack
	}
	home := homeOf(b.t)
	tgt := home
	if d.Agent != "" && d.Agent != home.Agent {
		tgt = agent.Driver{Agent: d.Agent}
	}
	if d.Account != "" {
		tgt.Account = d.Account
		if d.Account == agent.AccountMachine {
			tgt.Account = ""
		}
	}
	if d.Model != "" {
		tgt.Model = d.Model
	}
	if d.Effort != "" {
		tgt.Effort = d.Effort
	}
	ad, ok := a.m.cfg.Adapters[tgt.Agent]
	if !ok {
		ack := nack(cmd, CodeInvalid, fmt.Sprintf("there is no %q agent on this hub", tgt.Agent))
		return nil, &ack
	}
	if msg := modeRefusal(ad, tgt.Agent, b.t.PermMode); msg != "" {
		ack := nack(cmd, CodeInvalid, msg)
		return nil, &ack
	}
	payer := b.t.Owner
	if check := a.m.cfg.DriverCheck; check != nil {
		p, msg := check(a.ctx, c.caller, b.t, tgt)
		if msg != "" {
			ack := nack(cmd, CodeForbidden, msg)
			return nil, &ack
		}
		payer = p
	} else if loaded := engine(b.t); tgt.Agent != loaded.Agent || tgt.Account != loaded.Account {
		if check := a.m.cfg.SwitchCheck; check != nil {
			if msg := check(a.ctx, c.caller, b.t, tgt.Agent, tgt.Account); msg != "" {
				ack := nack(cmd, CodeForbidden, msg)
				return nil, &ack
			}
		}
	}
	if sameEngine(tgt, home) && (payer == "" || payer == b.t.Owner) {
		return nil, nil
	}
	tgt.Payer = payer
	return &tgt, nil
}

// runTarget is the driver run's message asked for, or the default; once
// says it is not the default.
func runTarget(t agent.Thread, um agent.UserMessage) (agent.Driver, bool) {
	home := homeOf(t)
	if um.Driver == nil {
		return home, false
	}
	d := *um.Driver
	if d.Payer == t.Owner {
		d.Payer = ""
	}
	return d, !sameEngine(d, home) || d.Payer != ""
}

// bringEngine brings the loaded engine to the driver run's message asks
// for, before its turn is written. A change of agent or account is a switch
// (switch.go): the run is held (errSwitchHeld) until the old process is
// closed. A change of model or effort alone is made here: told to a live
// process that can change model (setModel), else stored for the launch or
// for the turn (TurnInput.Model).
func (b *batch) bringEngine(run agent.Run, um agent.UserMessage) (setModel string, err error) {
	tgt, once := runTarget(b.t, um)
	if tgt.Payer != "" {
		// A teammate's own account (P1): judged again for them at every
		// start, so a share withdrawn or a consent taken back since stops
		// their next turn even in a process already open.
		if msg := b.a.seatRefusal(b.t, tgt); msg != "" {
			return "", errDriverRefused{msg}
		}
	}
	if tgt.Agent != b.t.Agent || tgt.Account != b.t.Account || tgt.Payer != b.t.Payer {
		if once {
			keepHome(&b.t)
			b.t.SwitchFor = run.ID
		} else {
			b.t.SwitchFor = ""
		}
		b.t.SwitchAgent, b.t.SwitchAccount, b.t.SwitchModel, b.t.SwitchEffort = tgt.Agent, tgt.Account, tgt.Model, tgt.Effort
		return "", errSwitchHeld
	}
	if tgt.Model != b.t.Model || tgt.Effort != b.t.Effort {
		if once {
			keepHome(&b.t)
		}
		live := b.a.proc != "" && !b.a.retiredRunning()
		// Gemini takes the model with every turn (TurnInput.Model); Claude
		// Code is told (set_model, "" back to its default).
		if live && b.t.Agent == agent.KindClaude && b.a.adapter.Capabilities().LiveModelSwitch && tgt.Model != b.t.Model {
			setModel = tgt.Model
			if setModel == "" {
				setModel = "default"
			}
		}
		b.t.Model, b.t.Effort = tgt.Model, tgt.Effort
	}
	if !once {
		settleHome(&b.t)
	}
	return setModel, nil
}

// errDriverRefused: a run's own driver may no longer be used; the run is
// cancelled with the reason (never answered on someone else's quota).
type errDriverRefused struct{ why string }

func (e errDriverRefused) Error() string { return "threads: the message's own model: " + e.why }

// seatRefusal judges driver d (a teammate's own account) for its payer now.
func (a *actor) seatRefusal(t agent.Thread, d agent.Driver) string {
	check := a.m.cfg.DriverCheck
	if check == nil {
		return ""
	}
	caller := agent.Caller{Login: "linked:local:" + d.Payer, AgentOf: "fed:local:share:" + d.Payer, Linked: &agent.LinkedSender{Link: "local", Owner: d.Payer, Person: true}}
	p, msg := check(a.ctx, caller, t, agent.Driver{Agent: d.Agent, Account: d.Account, Model: d.Model, Effort: d.Effort})
	if msg != "" {
		return msg
	}
	if p != d.Payer {
		return "the account is no longer theirs"
	}
	return ""
}
