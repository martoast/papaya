package threads

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// projectNote is what Papaya tells the agent at the start of a turn about
// its chat's project (agent.Project), and the Thread.ProjectSeen to record
// once told: the brief and its project teammates when the chat joined a
// project or the project changed since it was last told; that it left,
// when it did. "" when there is nothing new. A project that cannot be read
// now is told next turn.
func (a *actor) projectNote(t agent.Thread) (string, string) {
	if t.ProjectID == "" {
		if t.ProjectSeen == "" {
			return "", ""
		}
		return "[Papaya: this chat is no longer in a project; the project brief and teammates you were told of before no longer apply.]", ""
	}
	p, err := a.store().GetProject(a.ctx, t.ProjectID)
	if err != nil || p.Owner != t.Owner {
		return "", t.ProjectSeen
	}
	var mates, ids []string
	ts, err := a.store().ListThreads(a.ctx, store.ThreadFilter{Owners: []string{t.Owner}, IncludeSettled: true})
	if err != nil {
		return "", t.ProjectSeen
	}
	for _, o := range ts {
		if o.ID == t.ID || o.ArchivedAt != 0 || o.ProjectID != p.ID {
			continue
		}
		name := o.Name
		if name == "" {
			name = o.Title
		}
		if name == "" {
			name = o.ID
		}
		where := o.Agent
		if m := cmpOr(o.MachineName, o.Machine); m != "" {
			where += " on " + m
		}
		if o.ProjectLead {
			where += ", the project's lead"
		}
		mates = append(mates, fmt.Sprintf("%q (%s)", name, where))
		ids = append(ids, fmt.Sprintf("%s=%s=%v", o.ID, name, o.ProjectLead))
	}
	// Told again when the brief, the name or who is in it changes.
	sort.Strings(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, "\n")))
	seen := fmt.Sprintf("%s#%d#%x", p.ID, p.Rev, sum[:4])
	if t.ProjectLead {
		seen += "#lead"
	}
	if seen == t.ProjectSeen {
		return "", seen
	}
	team := "No other agent is in it yet."
	if len(mates) > 0 {
		team = "Your project teammates, the other agents in it: " + strings.Join(mates, ", ") +
			". Papaya's send_message reaches them by name, and a name is looked up in this project before anywhere else."
	}
	brief := strings.TrimSpace(p.Brief)
	by := "as the person wrote it"
	if p.BriefBy != "" && p.BriefBy != "you" {
		by = fmt.Sprintf("as its lead %q wrote it with the person", p.BriefBy)
	}
	if t.ProjectLead {
		if brief == "" {
			brief = "(none yet: establish it with the person, then write it with set_project_brief)"
		}
		return fmt.Sprintf("[Papaya: you are the LEAD of your person's project %q. Establish with the person what the project is for and keep its brief current with set_project_brief (every chat in it reads the brief at its next turn); "+
			"run its work through its chats: start_chat makes one inside the project, add_to_project / remove_from_project bring the person's loose chats in or take them out, set_goal sets what each works toward. The brief now, %s:\n\n%s\n\n%s]", p.Name, by, brief, team), seen
	}
	if brief == "" {
		brief = "(no brief yet)"
	}
	if strings.HasSuffix(t.ProjectSeen, "#lead") && strings.HasPrefix(t.ProjectSeen, p.ID+"#") {
		team = "You are no longer this project's lead: the person made you one of its ordinary chats; set_project_brief, add_to_project and set_goal are not yours now. " + team
	}
	return fmt.Sprintf("[Papaya: this chat is in your person's project %q. Its brief, the scope its agents share, %s:\n\n%s\n\n%s "+
		"Work within this project; Papaya tells you again when the brief, the project or its agents change (list_agents shows the project of each agent).]", p.Name, by, brief, team), seen
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
