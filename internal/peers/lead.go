package peers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/martoast/papaya/internal/agent"
)

// A project's lead chat (agent.Thread.ProjectLead; Alex, 2026-12-19): the
// session the person makes a project with. Talking with the person it sets
// the project's brief, and it runs the project's other chats like a
// Conductor for one project: it starts chats in it, adds and removes the
// person's chats, and sets their goals. The person's Conductor still runs
// everything across projects.

// LeadBackend is the hub side of the lead's own tools.
type LeadBackend interface {
	SetProjectBrief(ctx context.Context, me agent.Thread, brief string) (string, error)
	ProjectMember(ctx context.Context, me agent.Thread, name string, add bool) (string, error)
}

const leadInstructions = " You are the LEAD of one of your person's projects: the session they made the project with (whoami shows which). " +
	"First establish with the person what the project is for: its goal, scope, constraints, who and what it involves, what done looks like. " +
	"Write that down with set_project_brief as soon as it is clear, and keep it current as it changes: every chat in the project reads the brief at its next turn, so write it for them (plain, complete, under 8000 characters). " +
	"Then run the project's work through its chats: start_chat creates a chat inside your project; add_to_project brings one of the person's chats that is in no project into it, remove_from_project takes one out; set_goal sets what a project chat works toward; " +
	"send_message, wait_for_agent, read_agent and interrupt_agent work on them as on any agent. You may do work yourself too, but split real work to the project's chats and keep the person informed. " +
	"The person's Conductor runs all their chats across projects and may also talk to you and your chats."

func leadTools() []any {
	always := map[string]any{"anthropic/alwaysLoad": true}
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	obj := func(props map[string]any, req ...string) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": req, "additionalProperties": false}
	}
	return []any{
		map[string]any{"name": "set_project_brief", "_meta": always,
			"description": "Only for a project's LEAD chat (whoami shows project lead). Write your project's brief: what it is for, its scope, constraints and what done looks like, as you established it with the person. It replaces the brief; every chat in the project reads it at its next turn. Markdown, at most 8000 characters.",
			"inputSchema": obj(map[string]any{"brief": str("The whole brief.")}, "brief")},
		map[string]any{"name": "add_to_project", "_meta": always,
			"description": "Only for a project's LEAD chat. Bring one of the person's chats that is in no project into your project (it reads the brief at its next turn).",
			"inputSchema": obj(map[string]any{"name": str("The chat's exact name.")}, "name")},
		map[string]any{"name": "remove_from_project", "_meta": always,
			"description": "Only for a project's LEAD chat. Take one of your project's chats out of it.",
			"inputSchema": obj(map[string]any{"name": str("The chat's exact name.")}, "name")},
	}
}

func (s *Server) leadCall(ctx context.Context, me agent.Thread, name string, raw json.RawMessage) (string, error) {
	lb, ok := s.B.(LeadBackend)
	if !ok {
		return "", errors.New("project tools are not available on this hub")
	}
	switch name {
	case "set_project_brief":
		var a struct {
			Brief string `json:"brief"`
		}
		if err := strictArgs(raw, &a); err != nil {
			return "", err
		}
		return lb.SetProjectBrief(ctx, me, a.Brief)
	default:
		var a struct {
			Name string `json:"name"`
		}
		if err := strictArgs(raw, &a); err != nil {
			return "", err
		}
		if strings.TrimSpace(a.Name) == "" {
			return "", errors.New("name is required")
		}
		return lb.ProjectMember(ctx, me, a.Name, name == "add_to_project")
	}
}
