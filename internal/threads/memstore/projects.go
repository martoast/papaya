package memstore

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// CreateProject implements store.Store.
func (s *Store) CreateProject(_ context.Context, p agent.Project) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.projects == nil {
		s.projects = map[string]agent.Project{}
	}
	if _, ok := s.projects[p.ID]; ok {
		return fmt.Errorf("%w: project %q exists", store.ErrConflict, p.ID)
	}
	if err := s.checkProjectName(p); err != nil {
		return err
	}
	s.projects[p.ID] = p
	return nil
}

func (s *Store) checkProjectName(p agent.Project) error {
	for _, o := range s.projects {
		if o.ID != p.ID && o.Owner == p.Owner && strings.EqualFold(o.Name, p.Name) {
			return fmt.Errorf("%w: a project named %q exists", store.ErrConflict, o.Name)
		}
	}
	return nil
}

// GetProject implements store.Store.
func (s *Store) GetProject(_ context.Context, id string) (agent.Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.projects[id]
	if !ok {
		return agent.Project{}, notFound("project", id)
	}
	return p, nil
}

// ListProjects implements store.Store: by name.
func (s *Store) ListProjects(_ context.Context, owner string) ([]agent.Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []agent.Project{}
	for _, p := range s.projects {
		if p.Owner == owner {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// UpdateProject implements store.Store.
func (s *Store) UpdateProject(_ context.Context, p agent.Project) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.projects[p.ID]
	if !ok {
		return notFound("project", p.ID)
	}
	p.Owner, p.CreatedAt = cur.Owner, cur.CreatedAt
	if err := s.checkProjectName(p); err != nil {
		return err
	}
	s.projects[p.ID] = p
	return nil
}

// DeleteProject implements store.Store.
func (s *Store) DeleteProject(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.projects[id]; !ok {
		return notFound("project", id)
	}
	delete(s.projects, id)
	return nil
}

// AddShare implements store.Store.
func (s *Store) AddShare(_ context.Context, sh agent.Share) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.shares {
		if o.ID == sh.ID || (o.Kind == sh.Kind && o.TargetID == sh.TargetID && o.LinkID == sh.LinkID && strings.EqualFold(o.Login, sh.Login)) {
			return fmt.Errorf("%w: already shared", store.ErrConflict)
		}
	}
	s.shares = append(s.shares, sh)
	return nil
}

// ListShares implements store.Store.
func (s *Store) ListShares(_ context.Context, owner string) ([]agent.Share, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []agent.Share{}
	for _, sh := range s.shares {
		if owner == "" || sh.Owner == owner {
			out = append(out, sh)
		}
	}
	return out, nil
}

// DeleteShare implements store.Store.
func (s *Store) DeleteShare(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, sh := range s.shares {
		if sh.ID == id {
			s.shares = append(s.shares[:i], s.shares[i+1:]...)
			return nil
		}
	}
	return notFound("share", id)
}

// SetShareSeatConsent implements store.Store.
func (s *Store) SetShareSeatConsent(_ context.Context, id string, consent bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.shares {
		if s.shares[i].ID == id {
			s.shares[i].SeatConsent = consent
			return nil
		}
	}
	return notFound("share", id)
}
