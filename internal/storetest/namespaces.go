package storetest

// The Team Spaces namespace registry and prototype topology (ADR-0019).
//
// These cases run against BOTH backends because every rule here is enforced twice — once in the
// schema (a partial unique index for "one live root", a composite foreign key for same-namespace
// parentage, a CHECK for the account reference) and once in each implementation. Two enforcement
// points that disagree are worse than one: the shared suite passing would then say nothing about
// production, which is precisely the failure the suite exists to prevent.
//
// The five properties are the acceptance criteria the prototype can actually prove today:
//
//  1. Creation is atomic — a namespace and its root appear together or not at all.
//  2. A second live root in the same namespace is refused.
//  3. A parent in a different namespace is refused.
//  4. A listing is scoped to the account that asked, and a team namespace is not discovered by
//     an account merely because it exists.
//  5. A rolled-back creation leaves nothing behind.

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/EdisonJwa/newCloud/internal/store"
)

// namespaceSuite runs the registry cases.
func namespaceSuite(t *testing.T, factory Factory) {
	t.Helper()

	// createPersonal makes a personal namespace for the factory's owner and returns it with its
	// root. It goes through the transaction so the caller sees exactly what a real caller would.
	createPersonal := func(t *testing.T, s store.Store, owner uuid.UUID) (store.Namespace, store.NamespaceDir) {
		t.Helper()
		var (
			ns   store.Namespace
			root store.NamespaceDir
		)
		err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			n, r, cerr := tx.CreateNamespace(ctx, store.NewNamespace{
				Kind: store.NamespacePersonal, DisplayName: "Personal",
				PersonalAccountID: &owner,
			})
			ns, root = n, r
			return cerr
		})
		if err != nil {
			t.Fatalf("create personal namespace: %v", err)
		}
		return ns, root
	}

	t.Run("APersonalNamespaceNeedsARealAccount", func(t *testing.T) {
		s, _ := factory(t)
		missing := uuid.New()
		err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			_, _, cerr := tx.CreateNamespace(ctx, store.NewNamespace{
				Kind: store.NamespacePersonal, DisplayName: "Nobody", PersonalAccountID: &missing,
			})
			return cerr
		})
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a personal namespace naming a nonexistent account: want ErrNotFound, got %v", err)
		}
	})

	t.Run("ADirectoryInAMissingNamespaceIsRefused", func(t *testing.T) {
		s, _ := factory(t)
		err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			_, cerr := tx.CreateNamespaceDir(ctx, store.NewNamespaceDir{
				NamespaceID: uuid.New(), Name: "orphan",
			})
			return cerr
		})
		// The answer must be the SAME on both backends. PostgreSQL would otherwise report a
		// foreign-key violation and translate() would leave it wrapped, because a dangling
		// reference it cannot recognise as parentage is damage rather than an absence.
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a directory in a nonexistent namespace: want ErrNotFound, got %v", err)
		}

		// And a root in a namespace that does exist is accepted, so the check above is about the
		// namespace and not about roots being refused in general.
		var ns store.Namespace
		if cerr := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			n, _, xerr := tx.CreateNamespace(ctx, store.NewNamespace{
				Kind: store.NamespaceTeam, DisplayName: "Has a namespace",
			})
			ns = n
			return xerr
		}); cerr != nil {
			t.Fatalf("create namespace: %v", cerr)
		}
		// The create already made a root; a root with no name is what a second one would be, so
		// this asserts the refusal is the root rule rather than the namespace rule.
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			_, cerr := tx.CreateNamespaceDir(ctx, store.NewNamespaceDir{NamespaceID: ns.ID})
			return cerr
		}); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a second root in a real namespace: want ErrConflict, got %v", err)
		}

		// When BOTH the namespace is missing and the name is bad, the missing namespace wins. Each
		// answer is defensible alone, but an ordering that differs between backends is still a
		// divergence — and this one would only ever surface on the backend nobody ran locally.
		anyParent := uuid.New()
		err = s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			_, cerr := tx.CreateNamespaceDir(ctx, store.NewNamespaceDir{
				NamespaceID: uuid.New(), ParentID: &anyParent, Name: "a/b",
			})
			return cerr
		})
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a missing namespace with an illegal name: want ErrNotFound (the namespace "+
				"answer first), got %v", err)
		}
	})

	t.Run("ANamespaceIsCreatedWithItsRoot", func(t *testing.T) {
		s, owner := factory(t)
		ns, root := createPersonal(t, s, owner)

		if ns.ID == uuid.Nil {
			t.Fatal("the namespace has no id")
		}
		if ns.Kind != store.NamespacePersonal {
			t.Fatalf("kind = %q", ns.Kind)
		}
		if ns.State != store.NamespaceActive {
			t.Fatalf("a new namespace must start active, got %q", ns.State)
		}
		if ns.PersonalAccountID == nil || *ns.PersonalAccountID != owner {
			t.Fatalf("the account reference was not recorded: %+v", ns.PersonalAccountID)
		}
		if root.NamespaceID != ns.ID {
			t.Fatalf("the root belongs to namespace %s, want %s", root.NamespaceID, ns.ID)
		}
		if root.ParentID != nil || root.Name != "" {
			t.Fatalf("the root must be parentless and unnamed: %+v", root)
		}
		if root.TrashedAt != nil {
			t.Fatal("a fresh root must not be trashed")
		}
		if ns.CreatedAt.IsZero() || root.CreatedAt.IsZero() {
			t.Fatal("creation timestamps were not stamped")
		}

		// Both rows are readable back, which is the half of "atomic" a create alone cannot show.
		var (
			readNS   store.Namespace
			readRoot store.NamespaceDir
		)
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			var rerr error
			readNS, rerr = tx.NamespaceByID(ctx, ns.ID)
			if rerr != nil {
				return rerr
			}
			readRoot, rerr = tx.NamespaceRoot(ctx, ns.ID)
			return rerr
		}); err != nil {
			t.Fatalf("read back: %v", err)
		}
		if readRoot.ID != root.ID {
			t.Fatalf("NamespaceRoot returned %s, want the root just created (%s)", readRoot.ID, root.ID)
		}
		if readNS.DisplayName != "Personal" {
			t.Fatalf("display name = %q", readNS.DisplayName)
		}
	})

	t.Run("ATeamNamespaceCarriesNoAccount", func(t *testing.T) {
		s, _ := factory(t)
		var team store.Namespace
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			n, _, cerr := tx.CreateNamespace(ctx, store.NewNamespace{
				Kind: store.NamespaceTeam, DisplayName: "Finance",
			})
			team = n
			return cerr
		}); err != nil {
			t.Fatalf("create team namespace: %v", err)
		}
		if team.PersonalAccountID != nil {
			t.Fatalf("a team namespace named an account: %+v", team.PersonalAccountID)
		}

		// The pairing is refused in both directions rather than only where the schema happens to
		// notice, so the message names the rule instead of a constraint.
		owner := uuid.New()
		err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			_, _, cerr := tx.CreateNamespace(ctx, store.NewNamespace{
				Kind: store.NamespaceTeam, DisplayName: "Bound", PersonalAccountID: &owner,
			})
			return cerr
		})
		if !errors.Is(err, store.ErrInvalidName) {
			t.Fatalf("a team namespace with an account: want ErrInvalidName, got %v", err)
		}

		err = s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			_, _, cerr := tx.CreateNamespace(ctx, store.NewNamespace{
				Kind: store.NamespacePersonal, DisplayName: "Anonymous",
			})
			return cerr
		})
		if !errors.Is(err, store.ErrInvalidName) {
			t.Fatalf("a personal namespace with no account: want ErrInvalidName, got %v", err)
		}
	})

	t.Run("ASecondLiveRootIsRefused", func(t *testing.T) {
		s, owner := factory(t)
		ns, root := createPersonal(t, s, owner)

		err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			_, cerr := tx.CreateNamespaceDir(ctx, store.NewNamespaceDir{NamespaceID: ns.ID})
			return cerr
		})
		if !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a second live root: want ErrConflict, got %v", err)
		}

		// And the original root is untouched, so the refusal did not replace it.
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			got, rerr := tx.NamespaceRoot(ctx, ns.ID)
			if rerr != nil {
				return rerr
			}
			if got.ID != root.ID {
				t.Fatalf("the root changed to %s; a refused insert must not replace it", got.ID)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		// A trashed root frees the slot: the index is partial, exactly like nodes_root_uniq, so a
		// space whose root was deleted can be rebuilt rather than being permanently rootless.
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			return tx.TrashNamespaceDir(ctx, ns.ID, root.ID)
		}); err != nil {
			t.Fatalf("trash the root: %v", err)
		}
		var rebuilt store.NamespaceDir
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			r, cerr := tx.CreateNamespaceDir(ctx, store.NewNamespaceDir{NamespaceID: ns.ID})
			rebuilt = r
			return cerr
		}); err != nil {
			t.Fatalf("a root after the old one was trashed must be allowed: %v", err)
		}
		if rebuilt.ID == root.ID {
			t.Fatal("the rebuilt root reused the trashed row's id")
		}
	})

	t.Run("AParentInAnotherNamespaceIsRefused", func(t *testing.T) {
		s, owner := factory(t)
		first, firstRoot := createPersonal(t, s, owner)

		var second store.Namespace
		var secondRoot store.NamespaceDir
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			n, r, cerr := tx.CreateNamespace(ctx, store.NewNamespace{
				Kind: store.NamespaceTeam, DisplayName: "Second",
			})
			second, secondRoot = n, r
			return cerr
		}); err != nil {
			t.Fatalf("create the second namespace: %v", err)
		}

		// The parent exists — in the OTHER namespace. From the second namespace's point of view it
		// does not, and the composite foreign key is what says so.
		err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			_, cerr := tx.CreateNamespaceDir(ctx, store.NewNamespaceDir{
				NamespaceID: second.ID, ParentID: &firstRoot.ID, Name: "imported",
			})
			return cerr
		})
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a cross-namespace parent: want ErrNotFound, got %v", err)
		}

		// The same id used as a CHILD id is fine: identity is (namespace, id), so the two
		// namespaces do not collide on a UUID.
		var child store.NamespaceDir
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			d, cerr := tx.CreateNamespaceDir(ctx, store.NewNamespaceDir{
				NamespaceID: second.ID, ParentID: &secondRoot.ID, Name: "real",
				ID: firstRoot.ID,
			})
			child = d
			return cerr
		}); err != nil {
			t.Fatalf("the same directory id in a different namespace must be allowed: %v", err)
		}
		if child.NamespaceID != second.ID || child.ID != firstRoot.ID {
			t.Fatalf("child = %+v", child)
		}

		// The first namespace still has exactly the root: nothing was created there by the refusal.
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			got, rerr := tx.NamespaceRoot(ctx, first.ID)
			if rerr != nil {
				return rerr
			}
			if got.ID != firstRoot.ID {
				t.Fatalf("the first namespace's root changed to %s", got.ID)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("AListingIsScopedToTheAccount", func(t *testing.T) {
		s, owner := factory(t)
		mine, _ := createPersonal(t, s, owner)

		other := addUser(t, s, "namespace-other")
		theirs, _ := createPersonal(t, s, other.ID)

		// A team namespace exists purely so the listing has one it must NOT return.
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			_, _, cerr := tx.CreateNamespace(ctx, store.NewNamespace{
				Kind: store.NamespaceTeam, DisplayName: "Shared",
			})
			return cerr
		}); err != nil {
			t.Fatalf("create team namespace: %v", err)
		}

		read := func(id uuid.UUID) []store.Namespace {
			var out []store.Namespace
			if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
				list, lerr := tx.NamespacesForAccount(ctx, id)
				out = list
				return lerr
			}); err != nil {
				t.Fatalf("NamespacesForAccount: %v", err)
			}
			return out
		}

		got := read(owner)
		if len(got) != 1 || got[0].ID != mine.ID {
			t.Fatalf("the owner sees %d namespace(s), want exactly its own", len(got))
		}
		if otherList := read(other.ID); len(otherList) != 1 || otherList[0].ID != theirs.ID {
			t.Fatalf("the other account sees %d namespace(s), want exactly its own", len(otherList))
		}
		// An account with no namespace is not an error, it is an empty list: the caller has simply
		// not been provisioned yet.
		if list := read(uuid.New()); len(list) != 0 {
			t.Fatalf("an unrelated account sees %d namespace(s)", len(list))
		}

		// A team namespace is not discovered by anybody through this read. It becomes reachable
		// when membership exists, and until then "it exists" must not mean "you may enter it".
		for _, ns := range got {
			if ns.Kind != store.NamespacePersonal {
				t.Fatalf("the listing returned a %q namespace", ns.Kind)
			}
		}
	})

	t.Run("LifecycleStatesRoundTripAndRefuseTheUnknown", func(t *testing.T) {
		s, owner := factory(t)
		ns, _ := createPersonal(t, s, owner)

		for _, want := range []store.NamespaceState{
			store.NamespaceArchived,
			store.NamespaceManagerless,
			store.NamespaceDeletionPending,
			store.NamespaceActive,
		} {
			var got store.Namespace
			if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
				n, serr := tx.SetNamespaceState(ctx, ns.ID, want)
				got = n
				return serr
			}); err != nil {
				t.Fatalf("state -> %q: %v", want, err)
			}
			if got.State != want {
				t.Fatalf("state = %q, want %q", got.State, want)
			}
			// And it persists, rather than being applied to a workspace that is discarded.
			if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
				n, rerr := tx.NamespaceByID(ctx, ns.ID)
				if rerr != nil {
					return rerr
				}
				if n.State != want {
					t.Fatalf("after re-reading, state = %q, want %q", n.State, want)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}

		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			_, serr := tx.SetNamespaceState(ctx, ns.ID, store.NamespaceState("purged"))
			return serr
		}); !errors.Is(err, store.ErrInvalidState) {
			t.Fatalf("an unknown state: want ErrInvalidState, got %v", err)
		}
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			_, serr := tx.SetNamespaceState(ctx, uuid.New(), store.NamespaceArchived)
			return serr
		}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a missing namespace: want ErrNotFound, got %v", err)
		}
	})

	t.Run("ARolledBackCreationLeavesNothingBehind", func(t *testing.T) {
		s, owner := factory(t)
		nsID := uuid.New()
		boom := errors.New("deliberate")

		err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			if _, _, cerr := tx.CreateNamespace(ctx, store.NewNamespace{
				ID: nsID, Kind: store.NamespacePersonal, DisplayName: "Rolled back",
				PersonalAccountID: &owner,
			}); cerr != nil {
				return cerr
			}
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("want the injected failure, got %v", err)
		}

		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			if _, nerr := tx.NamespaceByID(ctx, nsID); !errors.Is(nerr, store.ErrNotFound) {
				t.Errorf("the rolled-back namespace still resolves: %v", nerr)
			}
			// The root went with it. This is the half that would fail if the two inserts lived in
			// separate transactions, which is the shape this case exists to forbid.
			if _, rerr := tx.NamespaceRoot(ctx, nsID); !errors.Is(rerr, store.ErrNotFound) {
				t.Errorf("the rolled-back namespace still has a root: %v", rerr)
			}
			// And the account has no namespace, so the uniqueness slot was not consumed either.
			list, lerr := tx.NamespacesForAccount(ctx, owner)
			if lerr != nil {
				return lerr
			}
			if len(list) != 0 {
				t.Errorf("the rolled-back creation left %d namespace(s) for the account", len(list))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		// The id is reusable afterwards: a rollback that left a taken id would make a retry
		// impossible, and a create is exactly the operation clients retry.
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			_, _, cerr := tx.CreateNamespace(ctx, store.NewNamespace{
				ID: nsID, Kind: store.NamespacePersonal, DisplayName: "Retried",
				PersonalAccountID: &owner,
			})
			return cerr
		}); err != nil {
			t.Fatalf("retrying the rolled-back id: %v", err)
		}
	})

	t.Run("ADirectoryNameIsValidatedAndTheSubtreeTrashes", func(t *testing.T) {
		s, owner := factory(t)
		ns, root := createPersonal(t, s, owner)

		var docs, sub store.NamespaceDir
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			d, cerr := tx.CreateNamespaceDir(ctx, store.NewNamespaceDir{
				NamespaceID: ns.ID, ParentID: &root.ID, Name: "docs",
			})
			if cerr != nil {
				return cerr
			}
			docs = d
			sub, cerr = tx.CreateNamespaceDir(ctx, store.NewNamespaceDir{
				NamespaceID: ns.ID, ParentID: &d.ID, Name: "sub",
			})
			return cerr
		}); err != nil {
			t.Fatalf("create directories: %v", err)
		}
		if docs.ParentID == nil || *docs.ParentID != root.ID {
			t.Fatalf("docs = %+v", docs)
		}
		if sub.ParentID == nil || *sub.ParentID != docs.ID {
			t.Fatalf("sub = %+v", sub)
		}

		for _, bad := range []string{"", "a/b", "..", "trailing."} {
			err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
				_, cerr := tx.CreateNamespaceDir(ctx, store.NewNamespaceDir{
					NamespaceID: ns.ID, ParentID: &root.ID, Name: bad,
				})
				return cerr
			})
			if !errors.Is(err, store.ErrInvalidName) {
				t.Fatalf("name %q: want ErrInvalidName, got %v", bad, err)
			}
		}

		// Trashing the parent takes the subtree, and the root survives: trashing a directory is not
		// trashing the namespace.
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			return tx.TrashNamespaceDir(ctx, ns.ID, docs.ID)
		}); err != nil {
			t.Fatalf("trash docs: %v", err)
		}
		if err := s.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			if _, terr := tx.NamespaceRoot(ctx, ns.ID); terr != nil {
				t.Errorf("the root must survive a child's deletion: %v", terr)
			}
			// A trashed directory cannot be trashed again, and its trashed child is not a parent.
			if terr := tx.TrashNamespaceDir(ctx, ns.ID, docs.ID); !errors.Is(terr, store.ErrNotFound) {
				t.Errorf("trashing twice: want ErrNotFound, got %v", terr)
			}
			_, cerr := tx.CreateNamespaceDir(ctx, store.NewNamespaceDir{
				NamespaceID: ns.ID, ParentID: &sub.ID, Name: "under-trashed",
			})
			if !errors.Is(cerr, store.ErrNotFound) {
				t.Errorf("a child of a trashed parent: want ErrNotFound, got %v", cerr)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
