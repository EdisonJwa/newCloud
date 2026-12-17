package store

import (
	"context"
	"errors"
	"sort"

	"github.com/google/uuid"
)

// In-memory implementation of NamespaceTx (ADR-0019 prototype).
//
// It enforces the same structural rules as the schema — one live root per namespace, no parentage
// across namespaces, an account only on a personal namespace — because the shared conformance
// suite runs both backends against the same cases. A rule enforced by a PostgreSQL index and not
// here would mean the suite proves the in-memory behaviour and says nothing about production,
// which is the exact failure mode that suite exists to prevent.

func (t *memTx) CreateNamespace(ctx context.Context, n NewNamespace) (Namespace, NamespaceDir, error) {
	if err := validateNewNamespace(n); err != nil {
		return Namespace{}, NamespaceDir{}, err
	}
	if n.PersonalAccountID != nil {
		// The schema has a foreign key here; the in-memory store has the users map. A personal
		// namespace naming a nonexistent account would resolve to nobody and hold content no
		// account could reach, so both backends refuse it.
		if _, ok := t.m.users[*n.PersonalAccountID]; !ok {
			return Namespace{}, NamespaceDir{}, ErrNotFound
		}
		for _, existing := range t.m.namespaces {
			if existing.PersonalAccountID != nil && *existing.PersonalAccountID == *n.PersonalAccountID {
				return Namespace{}, NamespaceDir{}, ErrConflict
			}
		}
	}
	if n.ID == uuid.Nil {
		n.ID = newID()
	}
	if _, taken := t.m.namespaces[n.ID]; taken {
		return Namespace{}, NamespaceDir{}, ErrConflict
	}

	now := t.m.now()
	ns := Namespace{
		ID: n.ID, Kind: n.Kind, DisplayName: n.DisplayName, State: NamespaceActive,
		PersonalAccountID: n.PersonalAccountID, CreatedAt: now, UpdatedAt: now,
	}
	// A personal namespace's account reference is copied so the caller's pointer cannot be used
	// to mutate stored state after the fact.
	if n.PersonalAccountID != nil {
		acct := *n.PersonalAccountID
		ns.PersonalAccountID = &acct
	}

	root := NamespaceDir{
		NamespaceID: ns.ID, ID: newID(), ParentID: nil, Name: "",
		CreatedAt: now, ModifiedAt: now,
	}
	if t.m.namespaces == nil {
		t.m.namespaces = map[uuid.UUID]*Namespace{}
	}
	if t.m.namespaceDirs == nil {
		t.m.namespaceDirs = map[[2]uuid.UUID]*NamespaceDir{}
	}
	t.m.namespaces[ns.ID] = &ns
	t.m.namespaceDirs[[2]uuid.UUID{ns.ID, root.ID}] = &root
	return ns, root, nil
}

func (t *memTx) NamespaceByID(ctx context.Context, id uuid.UUID) (Namespace, error) {
	ns, ok := t.m.namespaces[id]
	if !ok {
		return Namespace{}, ErrNotFound
	}
	return *ns, nil
}

func (t *memTx) NamespacesForAccount(ctx context.Context, accountID uuid.UUID) ([]Namespace, error) {
	var out []Namespace
	for _, ns := range t.m.namespaces {
		// Only personal namespaces. A team namespace is entered through membership, which this
		// prototype does not model; listing one here would be an access rule invented by a
		// listing — see the interface comment.
		if ns.Kind != NamespacePersonal || ns.PersonalAccountID == nil {
			continue
		}
		if *ns.PersonalAccountID == accountID {
			out = append(out, *ns)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID.String() < out[j].ID.String()
	})
	return out, nil
}

func (t *memTx) SetNamespaceState(ctx context.Context, id uuid.UUID, state NamespaceState) (Namespace, error) {
	if !state.valid() {
		return Namespace{}, ErrInvalidState
	}
	ns, ok := t.m.namespaces[id]
	if !ok {
		return Namespace{}, ErrNotFound
	}
	ns.State = state
	ns.UpdatedAt = t.m.now()
	return *ns, nil
}

func (t *memTx) NamespaceRoot(ctx context.Context, namespaceID uuid.UUID) (NamespaceDir, error) {
	var found *NamespaceDir
	for _, d := range t.m.namespaceDirs {
		if d.NamespaceID != namespaceID || d.ParentID != nil || d.TrashedAt != nil {
			continue
		}
		// One live root per namespace is a uniqueness rule; picking the lowest id makes the answer
		// deterministic even if a corrupted store somehow held two.
		if found == nil || d.ID.String() < found.ID.String() {
			found = d
		}
	}
	if found == nil {
		return NamespaceDir{}, ErrNotFound
	}
	return *found, nil
}

func (t *memTx) CreateNamespaceDir(ctx context.Context, in NewNamespaceDir) (NamespaceDir, error) {
	if _, ok := t.m.namespaces[in.NamespaceID]; !ok {
		return NamespaceDir{}, ErrNotFound
	}
	if err := validateNewNamespaceDir(in); err != nil {
		return NamespaceDir{}, err
	}
	if in.ParentID == nil {
		if _, err := t.NamespaceRoot(ctx, in.NamespaceID); err == nil {
			return NamespaceDir{}, ErrConflict
		} else if !errors.Is(err, ErrNotFound) {
			return NamespaceDir{}, err
		}
	} else {
		parent, ok := t.m.namespaceDirs[[2]uuid.UUID{in.NamespaceID, *in.ParentID}]
		if !ok || parent.TrashedAt != nil {
			// Cross-namespace parentage lands here as well: the (namespace, id) pair that names
			// the parent does not exist in THIS namespace, which is the honest answer.
			return NamespaceDir{}, ErrNotFound
		}
	}
	if in.ID == uuid.Nil {
		in.ID = newID()
	}
	if _, taken := t.m.namespaceDirs[[2]uuid.UUID{in.NamespaceID, in.ID}]; taken {
		return NamespaceDir{}, ErrConflict
	}

	now := t.m.now()
	d := NamespaceDir{
		NamespaceID: in.NamespaceID, ID: in.ID, Name: in.Name,
		CreatedAt: now, ModifiedAt: now,
	}
	if in.ParentID != nil {
		parent := *in.ParentID
		d.ParentID = &parent
	}
	if t.m.namespaceDirs == nil {
		t.m.namespaceDirs = map[[2]uuid.UUID]*NamespaceDir{}
	}
	t.m.namespaceDirs[[2]uuid.UUID{d.NamespaceID, d.ID}] = &d
	return d, nil
}

func (t *memTx) TrashNamespaceDir(ctx context.Context, namespaceID, id uuid.UUID) error {
	rec, ok := t.m.namespaceDirs[[2]uuid.UUID{namespaceID, id}]
	if !ok || rec.TrashedAt != nil {
		return ErrNotFound
	}
	now := t.m.now()
	// The subtree is marked the way nodes.Trash does it, and the depth bound is a safety valve
	// against a corrupted parent chain rather than a product limit.
	var walk func(parent uuid.UUID, depth int) error
	walk = func(parent uuid.UUID, depth int) error {
		if depth > 10_000 {
			return ErrCycle
		}
		for _, child := range t.m.namespaceDirs {
			if child.NamespaceID != namespaceID || child.TrashedAt != nil {
				continue
			}
			if child.ParentID == nil || *child.ParentID != parent {
				continue
			}
			at := now
			child.TrashedAt = &at
			if err := walk(child.ID, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	at := now
	rec.TrashedAt = &at
	return walk(id, 0)
}

var _ NamespaceTx = (*memTx)(nil)
