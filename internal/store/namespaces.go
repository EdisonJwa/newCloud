package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Team Spaces: the namespace registry (ADR-0019).
//
// A namespace is the unit a space's content, lifecycle, quota and audit attribution belong to.
// Today a "space" is a folder inside one account's tree: it cannot outlive its creator, and a
// collaborator's account deletion can trash files that sit inside somebody else's space. The
// registry makes the space an identity of its own; the prototype topology in `namespace_dirs`
// proves the two structural rules that make that possible — one live root per namespace and no
// parentage across namespaces — before any content is adopted.
//
// This is a PROTOTYPE surface. No request path calls it, no legacy table references it, and it
// does not model files, grants, shares, locks or versions: those stay in the legacy tables until
// the cutover ADR-0019 describes. `NamespacesForAccount` is the one read that answers "which
// namespaces may this account enter", and until membership exists it answers for PERSONAL
// namespaces only. A team namespace is therefore reachable through this API by nobody, which is
// the honest state of a registry with no membership model rather than a grant nobody audited.

// NamespaceKind separates the two lifecycle models.
type NamespaceKind string

const (
	// NamespacePersonal holds one account's content and follows that account's lifecycle.
	NamespacePersonal NamespaceKind = "personal"
	// NamespaceTeam owns its tree. It outlives every account and every group that contributes
	// access to it; deleting either removes an access contribution, not the space.
	NamespaceTeam NamespaceKind = "team"
)

// valid reports whether the kind is one this schema knows.
func (k NamespaceKind) valid() bool {
	return k == NamespacePersonal || k == NamespaceTeam
}

// NamespaceState is the lifecycle state.
type NamespaceState string

const (
	// NamespaceActive is readable and writable by its authorised principals.
	NamespaceActive NamespaceState = "active"
	// NamespaceArchived is reversible and keeps every storage reference. Writes are refused;
	// reads and purge of already-trashed content remain possible.
	NamespaceArchived NamespaceState = "archived"
	// NamespaceDeletionPending records that a purge has been DECIDED. It is not a deletion:
	// purge is a separate privileged operation with its own checks, and this state exists so
	// "decided" is visible and reversible before it is irreversible.
	NamespaceDeletionPending NamespaceState = "deletion-pending"
	// NamespaceManagerless is where a team namespace is left when its last effective manager is
	// removed by forced deprovisioning (account deletion, group deletion). Reads continue for
	// principals who already hold them, writes and delegation freeze, purge pauses, and an
	// operator can reassign a manager without gaining content rights.
	//
	// Reaching this state is not a failure. Refusing the deprovisioning instead would make
	// offboarding impossible, and auto-promoting a successor would be a governance decision taken
	// by the software.
	NamespaceManagerless NamespaceState = "managerless"
)

// valid reports whether the state is one this schema knows.
func (s NamespaceState) valid() bool {
	switch s {
	case NamespaceActive, NamespaceArchived, NamespaceDeletionPending, NamespaceManagerless:
		return true
	}
	return false
}

// Namespace is one registry row.
type Namespace struct {
	ID uuid.UUID
	// Kind decides which lifecycle applies and, therefore, whether PersonalAccountID is set.
	Kind NamespaceKind
	// DisplayName is mutable. It is not an address: the id is.
	DisplayName string
	State       NamespaceState
	// PersonalAccountID names the account a personal namespace holds content for.
	//
	// It is permitted ONLY for a personal namespace, and the schema enforces that as an equality
	// rather than as "not both": a team namespace that also named an account would be bound to
	// that account's lifecycle, which is exactly the creator-bound coupling this design removes.
	PersonalAccountID *uuid.UUID
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// NamespaceDir is one directory in a namespace's prototype topology.
//
// The identity is (NamespaceID, ID): a directory id is only meaningful inside its namespace, so
// the same UUID may name different directories in two namespaces without those rows being the same
// object.
type NamespaceDir struct {
	NamespaceID uuid.UUID
	ID          uuid.UUID
	// ParentID is nil for the namespace root. A non-nil parent must be a directory in the SAME
	// namespace; that is a composite foreign key, not an application rule.
	ParentID   *uuid.UUID
	Name       string
	TrashedAt  *time.Time
	CreatedAt  time.Time
	ModifiedAt time.Time
}

// NewNamespace is the input for creating a registry row and its root together.
type NewNamespace struct {
	// ID is optional. A caller that supplies one makes the create retry-safe; a zero id means
	// "generate one", which is what every caller does today.
	ID          uuid.UUID
	Kind        NamespaceKind
	DisplayName string
	// PersonalAccountID is required for NamespacePersonal and refused for NamespaceTeam.
	PersonalAccountID *uuid.UUID
}

// NewNamespaceDir is the input for creating one prototype directory.
type NewNamespaceDir struct {
	NamespaceID uuid.UUID
	// ParentID nil creates a ROOT. At most one live root per namespace exists, enforced by a
	// partial unique index, so a second one is ErrConflict.
	ParentID *uuid.UUID
	Name     string
	// ID is optional, for a retry-safe create.
	ID uuid.UUID
}

// NamespaceTx is the namespace surface (ADR-0019 prototype).
//
// Every method takes plain ids and returns plain rows, like the rest of this package: the store
// never decides authorization, so it cannot be asked "may this actor enter this namespace".
type NamespaceTx interface {
	// CreateNamespace creates the registry row AND its root directory in one transaction.
	//
	// Both rows or neither: a namespace without a root has nowhere to put content, and a root
	// without a namespace is an orphan no listing can attribute. They are returned together so a
	// caller never has to re-read to find the root it just made.
	//
	// The root is name "" and no parent, mirroring nodes.root. Errors: ErrConflict when the id is
	// taken or the account already has a personal namespace; ErrNotFound when the named account
	// does not exist; ErrInvalidName for an illegal kind, display name or account/kind pairing.
	CreateNamespace(ctx context.Context, n NewNamespace) (Namespace, NamespaceDir, error)

	// NamespaceByID returns one registry row, in any lifecycle state.
	//
	// Lifecycle state is part of the answer rather than part of the filter: an archived or
	// managerless namespace still resolves, and it is the caller's job to decide what that state
	// permits. A filter here would turn "this space is archived" into "this space never existed",
	// which is how a client silently loses content it is still entitled to read.
	NamespaceByID(ctx context.Context, id uuid.UUID) (Namespace, error)

	// NamespacesForAccount lists the namespaces this account may enter.
	//
	// It answers for PERSONAL namespaces only. Team namespaces are entered through membership,
	// and no membership table exists yet — returning them here on the strength of "the account
	// contributes content" would be an access rule invented by a listing rather than granted by a
	// manager, and audited nowhere.
	NamespacesForAccount(ctx context.Context, accountID uuid.UUID) ([]Namespace, error)

	// SetNamespaceState moves a namespace to another lifecycle state and returns the new row.
	//
	// Every defined state is reachable from every other in this prototype: the transition graph is
	// a governance decision (which states a manager may set, which need an operator), and encoding
	// a guess here would make the later decision a migration instead of a rule. An unknown state
	// is ErrInvalidState, and a missing namespace is ErrNotFound.
	SetNamespaceState(ctx context.Context, id uuid.UUID, state NamespaceState) (Namespace, error)

	// NamespaceRoot returns the namespace's live root directory.
	//
	// ErrNotFound means the namespace has no live root — it was trashed, or it was never created.
	NamespaceRoot(ctx context.Context, namespaceID uuid.UUID) (NamespaceDir, error)

	// CreateNamespaceDir creates one directory inside a namespace.
	//
	// A nil ParentID creates a root and is refused with ErrConflict when one already exists. A
	// parent in a DIFFERENT namespace is ErrNotFound: from this namespace's point of view that
	// parent does not exist, and saying so is better than a conflict a caller would retry.
	CreateNamespaceDir(ctx context.Context, d NewNamespaceDir) (NamespaceDir, error)

	// TrashNamespaceDir soft-deletes a directory and its subtree inside one namespace.
	//
	// It exists so the trash column has a writer and the partial root index has a case that can
	// actually happen: a trashed root no longer occupies the root slot, which is what lets a space
	// be rebuilt. Already-trashed or unknown directories answer ErrNotFound, like Trash does for a
	// node whose row is gone.
	TrashNamespaceDir(ctx context.Context, namespaceID, id uuid.UUID) error
}

// validateNewNamespace applies the registry's rules in Go so both backends accept and refuse the
// same inputs with the same sentinel. The schema carries the same rules as a backstop; a check
// violation there would surface as ErrInvalidName and say nothing about WHICH rule fired.
func validateNewNamespace(n NewNamespace) error {
	if !n.Kind.valid() {
		return fmt.Errorf("%w: namespace kind %q", ErrInvalidName, n.Kind)
	}
	if len(n.DisplayName) == 0 || len(n.DisplayName) > 255 {
		return fmt.Errorf("%w: namespace display name must be 1..255 bytes", ErrInvalidName)
	}
	if n.Kind == NamespacePersonal && n.PersonalAccountID == nil {
		return fmt.Errorf("%w: a personal namespace must name its account", ErrInvalidName)
	}
	if n.Kind == NamespaceTeam && n.PersonalAccountID != nil {
		return fmt.Errorf("%w: a team namespace must not name an account; "+
			"that is the creator-bound coupling the registry exists to remove", ErrInvalidName)
	}
	return nil
}

// validateNewNamespaceDir applies the topology's name rule the same way, for both backends.
//
// A root takes no name and every other directory needs a legal one, which is the same shape as
// nodes: expressing it here rather than only in the CHECK means the two backends answer the same
// sentinel instead of one relying on a constraint whose violation translates to the same class
// for a different reason.
func validateNewNamespaceDir(d NewNamespaceDir) error {
	if d.ParentID == nil {
		if d.Name != "" {
			return fmt.Errorf("%w: a namespace root has no name", ErrInvalidName)
		}
		return nil
	}
	return validateName(d.Name)
}
