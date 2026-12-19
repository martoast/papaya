package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/store"
)

// Projects (Alex, 2026-12-19, after T3 Code): a person groups their chats
// into projects. A project's brief is the scope its chats share: each chat
// in it is told the brief, and who its project teammates are, at its next
// turn after it joins or the brief changes (threads: projectNote). Names are
// unique within a project, and an agent's message to a name reaches the
// chat of that name in the sender's own project first (peerBackend.resolve).
// A project is its owner's alone: nobody else sees, edits or files into it.
//
//	GET    /api/projects             the caller's projects, by name
//	POST   /api/projects {name, brief}
//	PATCH  /api/projects/{id} {name?, brief?}
//	DELETE /api/projects/{id}        its chats are left in no project
//
// A chat is moved with thread.set {projectId}; POST /api/threads takes
// projectId. Changes are announced as the event {type: "projects"}.

func (s *Server) projectCaller(w http.ResponseWriter, r *http.Request) (agent.Caller, bool) {
	f, ok := factsOf(r)
	if !ok || s.chat == nil || s.chat.opts.Store == nil {
		writeError(w, http.StatusForbidden, "forbidden")
		return agent.Caller{}, false
	}
	caller, _, err := s.callerOf(r.Context(), f, sessionToken(r))
	if err != nil {
		writeError(w, http.StatusForbidden, "forbidden")
		return agent.Caller{}, false
	}
	return caller, true
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.projectCaller(w, r)
	if !ok {
		return
	}
	ps, err := s.chat.opts.Store.ListProjects(r.Context(), caller.Login)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the projects")
		return
	}
	leads := s.projectLeads(r.Context(), caller.Login)
	for i := range ps {
		ps[i].LeadID = leads[ps[i].ID]
	}
	writeJSON(w, http.StatusOK, ps)
}

type projectBody struct {
	Name  *string `json:"name"`
	Brief *string `json:"brief"`
}

func readProjectBody(w http.ResponseWriter, r *http.Request) (projectBody, bool) {
	var b projectBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: want {name, brief}")
		return b, false
	}
	if b.Name != nil {
		n := strings.TrimSpace(*b.Name)
		if n == "" || len([]rune(n)) > agent.MaxProjectName || strings.ContainsAny(n, "\x00\r\n@:") {
			writeError(w, http.StatusBadRequest, "a project needs a name of at most 60 characters, without @ or :")
			return b, false
		}
		b.Name = &n
	}
	if b.Brief != nil {
		v := strings.TrimSpace(strings.ReplaceAll(*b.Brief, "\x00", ""))
		if len([]rune(v)) > agent.MaxProjectBrief {
			writeError(w, http.StatusBadRequest, "the brief is longer than 8000 characters")
			return b, false
		}
		b.Brief = &v
	}
	return b, true
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.projectCaller(w, r)
	if !ok {
		return
	}
	b, ok := readProjectBody(w, r)
	if !ok {
		return
	}
	if b.Name == nil {
		writeError(w, http.StatusBadRequest, "a project needs a name")
		return
	}
	now := s.chat.now().UnixMilli()
	p := agent.Project{ID: "p_" + randHex(8), Owner: caller.Login, Name: *b.Name, Rev: 1, CreatedAt: now, UpdatedAt: now}
	if b.Brief != nil && *b.Brief != "" {
		p.Brief, p.BriefBy = *b.Brief, "you"
	}
	if err := s.chat.opts.Store.CreateProject(r.Context(), p); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeError(w, http.StatusConflict, "you already have a project with that name")
			return
		}
		writeError(w, http.StatusInternalServerError, "could not save the project")
		return
	}
	s.projectsChanged(caller.Login)
	writeJSON(w, http.StatusCreated, p)
}

// ownProject is the caller's project id from the path; 404 for anyone else's.
func (s *Server) ownProject(w http.ResponseWriter, r *http.Request, caller agent.Caller) (agent.Project, bool) {
	p, err := s.chat.opts.Store.GetProject(r.Context(), r.PathValue("id"))
	if err != nil || p.Owner != caller.Login {
		writeError(w, http.StatusNotFound, "no such project")
		return agent.Project{}, false
	}
	return p, true
}

func (s *Server) patchProject(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.projectCaller(w, r)
	if !ok {
		return
	}
	p, ok := s.ownProject(w, r, caller)
	if !ok {
		return
	}
	b, ok := readProjectBody(w, r)
	if !ok {
		return
	}
	changed := false
	if b.Name != nil && *b.Name != p.Name {
		p.Name, changed = *b.Name, true
	}
	if b.Brief != nil && *b.Brief != p.Brief {
		p.Brief, p.BriefBy, changed = *b.Brief, "you", true
	}
	if changed {
		p.Rev++
		p.UpdatedAt = s.chat.now().UnixMilli()
		if err := s.chat.opts.Store.UpdateProject(r.Context(), p); err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeError(w, http.StatusConflict, "you already have a project with that name")
				return
			}
			writeError(w, http.StatusInternalServerError, "could not save the project")
			return
		}
		s.projectsChanged(caller.Login)
	}
	p.LeadID = s.projectLeads(r.Context(), caller.Login)[p.ID]
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.projectCaller(w, r)
	if !ok {
		return
	}
	p, ok := s.ownProject(w, r, caller)
	if !ok {
		return
	}
	// Its chats leave it first, each through its own thread (so every
	// client sees the change); a chat that cannot leave (a name it would
	// share outside) keeps the project and the deletion is refused.
	ts, err := s.chat.opts.Store.ListThreads(r.Context(), store.ThreadFilter{Owners: []string{caller.Login}, IncludeSettled: true})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the chats")
		return
	}
	none := ""
	for _, t := range ts {
		if t.ProjectID != p.ID || t.ArchivedAt != 0 {
			continue
		}
		ack := s.chat.opts.Manager.Do(r.Context(), caller, agent.ClientCommand{
			Type: agent.CmdThreadSet, ClientID: clientID(), ThreadID: t.ID, ProjectID: &none,
		})
		if !ack.OK {
			log.Printf("chat: project %s: chat %s did not leave it: %s", p.ID, t.ID, ack.Error)
			writeError(w, http.StatusConflict, "a chat could not leave the project ("+cmpOr(ack.Error, "refused")+"); rename it or move it first")
			return
		}
	}
	if err := s.chat.opts.Store.DeleteProject(r.Context(), p.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusInternalServerError, "could not delete the project")
		return
	}
	s.projectsChanged(caller.Login)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) projectsChanged(login string) {
	if s.events != nil {
		s.events.publish(login, map[string]any{"type": "projects"})
	}
}

// projectLeads is owner's live project lead chats by project id.
func (s *Server) projectLeads(ctx context.Context, owner string) map[string]string {
	out := map[string]string{}
	ts, err := s.chat.opts.Store.ListThreads(ctx, store.ThreadFilter{Owners: []string{owner}, IncludeSettled: true})
	if err != nil {
		return out
	}
	for _, t := range ts {
		if t.ProjectLead && t.ProjectID != "" && t.ArchivedAt == 0 {
			out[t.ProjectID] = t.ID
		}
	}
	return out
}

// projectLead is project's live lead chat ("" for none).
func (s *Server) projectLead(ctx context.Context, owner, project string) (string, error) {
	ts, err := s.chat.opts.Store.ListThreads(ctx, store.ThreadFilter{Owners: []string{owner}, IncludeSettled: true})
	if err != nil {
		return "", err
	}
	for _, t := range ts {
		if t.ProjectLead && t.ProjectID == project && t.ArchivedAt == 0 {
			return t.ID, nil
		}
	}
	return "", nil
}

// SetProjectBrief is the project lead's set_project_brief: the brief of the
// project it leads, written by it (BriefBy its name); each chat in the
// project is told the new brief at its next turn.
func (b peerBackend) SetProjectBrief(ctx context.Context, me agent.Thread, brief string) (string, error) {
	if !me.ProjectLead || me.ProjectID == "" {
		return "", errors.New("only a project's lead chat sets its brief")
	}
	brief = strings.TrimSpace(strings.ReplaceAll(brief, "\x00", ""))
	if brief == "" || len([]rune(brief)) > agent.MaxProjectBrief {
		return "", errors.New("the brief must be 1 to 8000 characters")
	}
	st := b.s.chat.opts.Store
	p, err := st.GetProject(ctx, me.ProjectID)
	if err != nil || p.Owner != me.Owner {
		return "", errors.New("your project could not be read")
	}
	if p.Brief == brief {
		return "the brief is unchanged", nil
	}
	p.Brief, p.BriefBy, p.Rev, p.UpdatedAt = brief, peers.ThreadName(me), p.Rev+1, b.s.chat.now().UnixMilli()
	if err := st.UpdateProject(ctx, p); err != nil {
		return "", errors.New("could not save the brief; retry")
	}
	b.s.projectsChanged(me.Owner)
	return fmt.Sprintf("brief of %q saved (revision %d); each chat in the project reads it at its next turn", p.Name, p.Rev), nil
}

// ProjectMember is the project lead's add_to_project / remove_from_project:
// one of the person's chats in no project into the lead's project, or one
// of its chats out of it (threads checks the same).
func (b peerBackend) ProjectMember(ctx context.Context, me agent.Thread, name string, add bool) (string, error) {
	if !me.ProjectLead || me.ProjectID == "" {
		return "", errors.New("only a project's lead chat adds or removes its chats")
	}
	sc, err := b.ownerScope(me)
	if err != nil {
		return "", err
	}
	tg, err := b.resolve(ctx, sc, "chat:"+strings.TrimPrefix(strings.TrimSpace(name), "chat:"))
	if err != nil {
		return "", err
	}
	t := *tg.chat
	to := me.ProjectID
	if !add {
		to = ""
	}
	ack := b.s.chat.opts.Manager.Do(ctx, agentCaller(me, sc, agent.ModeAuto), agent.ClientCommand{
		Type: agent.CmdThreadSet, ClientID: clientID(), ThreadID: t.ID, ProjectID: &to,
	})
	if !ack.OK {
		return "", errors.New(cmpOr(ack.Error, "it was not moved"))
	}
	if add {
		return peers.ThreadName(t) + " is in your project now; it reads the brief at its next turn", nil
	}
	return peers.ThreadName(t) + " left your project", nil
}
