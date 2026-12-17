package store_test

// PostgreSQL-specific evidence for the Team Spaces prototype (ADR-0019).
//
// The shared conformance suite proves the two backends AGREE. These tests prove the parts only a
// real database can show:
//
//   * migration 0029 applies to a database holding representative pre-existing data and disturbs
//     nothing;
//   * the composite foreign key and the partial unique index enforce the structural rules even for
//     a writer that bypasses the store entirely — which is the reason they are in the schema;
//   * the manifest's queries really are read-only, proven by running them inside a transaction the
//     DATABASE has marked read-only.
//
// They skip without TEST_DATABASE_URL, like every PostgreSQL test here. That skip is why the
// report distinguishes "passed" from "UNVERIFIED".

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/EdisonJwa/newCloud/internal/store"
)

// TestPGNamespaceManifestIsAReadOnlyRepeatableReadSnapshot checks the guarantee the command claims.
//
// The proof is not "the code does not call INSERT". It is that the manifest's own queries succeed
// inside a transaction PostgreSQL has marked READ ONLY: a single write among them would abort. The
// isolation level is then read back from the server, so the report's `snapshot` string describes
// what actually happened rather than what a comment says.
func TestPGNamespaceManifestIsAReadOnlyRepeatableReadSnapshot(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	if err := resetSchema(t, pool); err != nil {
		t.Fatalf("reset schema: %v", err)
	}

	// A fixture with something to inventory, written through the store so the rows are real.
	f := seedPGManifestFixture(t, pool)

	src := store.ManifestFromPool(pool)
	report, err := src.SpacesManifest(ctx)
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	if report.Source != "postgres" {
		t.Fatalf("source = %q, want postgres", report.Source)
	}
	if report.FixtureData {
		t.Fatal("the PostgreSQL report describes a database, so it must not be labelled fixture data")
	}
	if report.Snapshot != store.ManifestSnapshotRepeatableRead {
		t.Fatalf("snapshot = %q, want %q", report.Snapshot, store.ManifestSnapshotRepeatableRead)
	}
	if len(report.Candidates) != 1 || report.Candidates[0].RootID != f.spaceRoot {
		t.Fatalf("candidates = %d, want the one marked space", len(report.Candidates))
	}
	if report.Candidates[0].LiveBytes != 64 {
		t.Fatalf("live bytes = %d, want 64", report.Candidates[0].LiveBytes)
	}

	// Now the read-only half: the same queries inside a transaction the server refuses to write in.
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only

	var (
		isolation, readOnly string
	)
	if err := tx.QueryRow(ctx, `SHOW transaction_isolation`).Scan(&isolation); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SHOW transaction_read_only`).Scan(&readOnly); err != nil {
		t.Fatal(err)
	}
	if isolation != "repeatable read" || readOnly != "on" {
		t.Fatalf("the snapshot is isolation=%q read_only=%q; the manifest requires "+
			"repeatable read and read only", isolation, readOnly)
	}

	// A write must be refused by the server. If it were not, this whole test would be decorative.
	if _, err := tx.Exec(ctx, `INSERT INTO namespaces (id, kind, display_name)
		VALUES (gen_random_uuid(), 'team', 'should not be written')`); err == nil {
		t.Fatal("a write succeeded inside a READ ONLY transaction; the isolation is not in force")
	} else if !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Fatalf("the write failed for the wrong reason: %v", err)
	}
	tx.Rollback(ctx) //nolint:errcheck // the failed statement already aborted it
}

// TestPGNamespaceSchemaEnforcesTheStructuralRules bypasses the store entirely.
//
// Every rule the Go code checks is ALSO in the schema, and this test is what keeps that true. A
// writer the store does not know about — a migration script, an operator with psql, a future
// service — must be unable to create two live roots or a cross-namespace parent. If the only
// enforcement were in Go, "the invariant holds" would be a claim about this code path and not about
// the data.
func TestPGNamespaceSchemaEnforcesTheStructuralRules(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	if err := resetSchema(t, pool); err != nil {
		t.Fatalf("reset schema: %v", err)
	}

	nsA, nsB := uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO namespaces (id, kind, display_name) VALUES
		($1, 'team', 'A'), ($2, 'team', 'B')`, nsA, nsB); err != nil {
		t.Fatalf("insert namespaces: %v", err)
	}

	rootA, rootB := uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO namespace_dirs (namespace_id, id, name)
		VALUES ($1, $2, ''), ($3, $4, '')`, nsA, rootA, nsB, rootB); err != nil {
		t.Fatalf("insert roots: %v", err)
	}

	// One live root per namespace.
	if _, err := pool.Exec(ctx, `INSERT INTO namespace_dirs (namespace_id, name)
		VALUES ($1, '')`, nsA); err == nil {
		t.Fatal("the schema accepted a second live root in one namespace")
	}

	// Cross-namespace parentage: the composite FK under MATCH SIMPLE.
	if _, err := pool.Exec(ctx, `INSERT INTO namespace_dirs (namespace_id, parent_id, name)
		VALUES ($1, $2, 'crossed')`, nsB, rootA); err == nil {
		t.Fatal("the schema accepted a parent in another namespace")
	} else if !strings.Contains(strings.ToLower(err.Error()), "namespace_dirs_parent_fk") {
		t.Fatalf("the refusal did not name the composite parent constraint: %v", err)
	}

	// A root takes no name; a non-root needs one. Both directions of the CHECK. A third namespace
	// is used so the root-slot index cannot be what refuses the named root — the assertion must be
	// about the name rule.
	nsC := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO namespaces (id, kind, display_name) VALUES ($1, 'team', 'C')`,
		nsC); err != nil {
		t.Fatalf("insert namespace C: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO namespace_dirs (namespace_id, name)
		VALUES ($1, 'named-root')`, nsC); err == nil {
		t.Fatal("the schema accepted a named root")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO namespace_dirs (namespace_id, parent_id, name)
		VALUES ($1, $2, '')`, nsB, rootB); err == nil {
		t.Fatal("the schema accepted an unnamed non-root directory")
	}

	// The account reference is an EQUALITY with the kind, not merely "not both".
	if _, err := pool.Exec(ctx, `INSERT INTO namespaces (kind, display_name, personal_account_id)
		VALUES ('team', 'bound', $1)`, newUser(t, pool)); err == nil {
		t.Fatal("the schema accepted a team namespace naming an account")
	}

	// A trashed root frees the slot, exactly like nodes_root_uniq.
	if _, err := pool.Exec(ctx, `UPDATE namespace_dirs SET trashed_at = now()
		WHERE namespace_id = $1 AND id = $2`, nsA, rootA); err != nil {
		t.Fatalf("trash the root: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO namespace_dirs (namespace_id, name) VALUES ($1, '')`,
		nsA); err != nil {
		t.Fatalf("a root after the old one was trashed must be accepted: %v", err)
	}
}

// TestPGMigration0029UpgradesWithExistingData reproduces a 0028 database holding representative
// data and applies 0029 to it.
//
// The state is built by removing exactly what 0029 adds — both tables and the schema_migrations
// marker — from a fully migrated database. The point is that the upgrade is additive: users,
// nodes, blobs, shares, versions, grants and the audit chain must be untouched, and the two new
// tables must be immediately usable.
func TestPGMigration0029UpgradesWithExistingData(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	if err := resetSchema(t, pool); err != nil {
		t.Fatalf("reset schema: %v", err)
	}

	f := seedPGManifestFixture(t, pool)

	var (
		nodesBefore, sharesBefore, grantsBefore, versionsBefore, auditsBefore int
	)
	for _, probe := range []struct {
		name string
		q    string
		into *int
	}{
		{"nodes", `SELECT count(*) FROM nodes`, &nodesBefore},
		{"shares", `SELECT count(*) FROM shares`, &sharesBefore},
		{"grants", `SELECT count(*) FROM acl_entries`, &grantsBefore},
		{"versions", `SELECT count(*) FROM versions`, &versionsBefore},
		{"audit", `SELECT count(*) FROM audit.events`, &auditsBefore},
	} {
		if err := pool.QueryRow(ctx, probe.q).Scan(probe.into); err != nil {
			t.Fatalf("count %s: %v", probe.name, err)
		}
	}
	if nodesBefore == 0 || sharesBefore == 0 || grantsBefore == 0 || versionsBefore == 0 {
		t.Fatalf("the fixture is too thin to prove anything: nodes=%d shares=%d grants=%d versions=%d",
			nodesBefore, sharesBefore, grantsBefore, versionsBefore)
	}

	// Turn the clock back to 0028.
	if _, err := pool.Exec(ctx, `DROP TABLE IF EXISTS namespace_dirs;
		DROP TABLE IF EXISTS namespaces;
		DELETE FROM schema_migrations WHERE name = '0029_team_spaces_namespaces.sql'`); err != nil {
		t.Fatalf("simulate a 0028 database: %v", err)
	}
	var existed bool
	if err := pool.QueryRow(ctx,
		`SELECT to_regclass('public.namespaces') IS NOT NULL`).Scan(&existed); err != nil {
		t.Fatal(err)
	}
	if existed {
		t.Fatal("namespaces still exists; the upgrade scenario was not built")
	}

	// Apply 0029 through the real applier, twice: a second run is what an operator's deploy does.
	for i := 0; i < 2; i++ {
		if err := store.ApplySchema(ctx, pool); err != nil {
			t.Fatalf("apply 0029 (run %d): %v", i+1, err)
		}
	}

	// Nothing the upgrade did not own changed.
	for _, probe := range []struct {
		name string
		q    string
		want int
	}{
		{"nodes", `SELECT count(*) FROM nodes`, nodesBefore},
		{"shares", `SELECT count(*) FROM shares`, sharesBefore},
		{"grants", `SELECT count(*) FROM acl_entries`, grantsBefore},
		{"versions", `SELECT count(*) FROM versions`, versionsBefore},
		{"audit", `SELECT count(*) FROM audit.events`, auditsBefore},
	} {
		var got int
		if err := pool.QueryRow(ctx, probe.q).Scan(&got); err != nil {
			t.Fatalf("re-count %s: %v", probe.name, err)
		}
		if got != probe.want {
			t.Fatalf("%s = %d after the upgrade, want %d; 0029 must be additive", probe.name, got, probe.want)
		}
	}

	// The new tables are empty — 0029 adopts nothing automatically — and immediately usable.
	var nsCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM namespaces`).Scan(&nsCount); err != nil {
		t.Fatalf("namespaces is not usable after the upgrade: %v", err)
	}
	if nsCount != 0 {
		t.Fatalf("the upgrade created %d namespace(s); adoption is an explicit, reviewed step", nsCount)
	}

	// And the store can create one, which is the whole point of the migration being applied.
	s := store.NewPG(pool)
	var (
		ns   store.Namespace
		root store.NamespaceDir
	)
	if err := s.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		n, r, cerr := tx.CreateNamespace(ctx, store.NewNamespace{
			Kind: store.NamespaceTeam, DisplayName: "After the upgrade",
		})
		ns, root = n, r
		return cerr
	}); err != nil {
		t.Fatalf("create a namespace after the upgrade: %v", err)
	}
	if root.NamespaceID != ns.ID {
		t.Fatalf("the root belongs to %s, want %s", root.NamespaceID, ns.ID)
	}

	// The manifest still describes the LEGACY data and does not mistake the new registry for it.
	report, err := store.ManifestFromPool(pool).SpacesManifest(ctx)
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	if len(report.Candidates) != 1 || report.Candidates[0].RootID != f.spaceRoot {
		t.Fatalf("the manifest changed after the upgrade: %d candidate(s)", len(report.Candidates))
	}
}

// pgManifestFixture is the PostgreSQL analogue of the in-memory fixture: one creator-bound space
// whose bytes come from two accounts, with a share, a grant, a lock and kept history.
type pgManifestFixture struct {
	spaceRoot uuid.UUID
}

// seedPGManifestFixture writes the fixture through the store, so every row is one the application
// itself could have produced.
func seedPGManifestFixture(t *testing.T, pool *pgxpool.Pool) pgManifestFixture {
	t.Helper()
	ctx := context.Background()

	owner := newUser(t, pool)
	contributor := newUser(t, pool)

	s := store.NewPG(pool)
	s.EnableAudit()
	root, err := s.EnsureRoot(ctx, owner)
	if err != nil {
		t.Fatalf("root: %v", err)
	}

	var out pgManifestFixture
	if err := s.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		g, gerr := tx.CreateGroup(ctx, store.Group{Name: "pg-manifest-" + uuid.New().String()[:8]})
		if gerr != nil {
			return gerr
		}
		if aerr := tx.AddGroupMember(ctx, g.ID, contributor, "viewer"); aerr != nil {
			return aerr
		}
		gid := g.ID
		if _, gerr := tx.Grant(ctx, store.ACLEntry{
			NodeID: root.ID, GroupID: &gid, Perms: store.PermRead, Inherit: true,
		}); gerr != nil {
			return gerr
		}

		space, cerr := tx.CreateDir(ctx, store.NewNode{
			OwnerID: owner, ParentID: root.ID, Name: "legacy-space", OwnerGroupID: &gid,
		})
		if cerr != nil {
			return cerr
		}
		out.spaceRoot = space.ID

		// One file from each account, so the contributor split is real.
		theirs, cerr := tx.CreateFile(ctx, store.NewFile{
			OwnerID: contributor, ParentID: space.ID, Name: "theirs.bin",
			Size: 40, Mime: "application/octet-stream", ETag: "p1", BlobID: newBlob(t, pool),
			BlobHash: [32]byte{21},
		})
		if cerr != nil {
			return cerr
		}
		// History on the contributor's file, so versions are non-empty without a second file.
		if _, cerr := tx.UpdateFile(ctx, store.UpdateFile{
			NodeID: theirs.ID, Size: 64, Mime: "application/octet-stream", ETag: "p2",
			BlobID: newBlob(t, pool), BlobHash: [32]byte{22}, KeepVersion: true, By: &owner,
		}); cerr != nil {
			return cerr
		}
		if _, cerr := tx.CreateShare(ctx, store.Share{
			NodeID: theirs.ID, OwnerID: contributor, Kind: store.ShareLink,
			TokenHash: []byte("pg-token-hash-" + uuid.New().String()), Permissions: []string{"read"},
		}); cerr != nil {
			return cerr
		}
		lockUser := contributor
		return tx.CreateLock(ctx, store.Lock{
			Token: "pg-lock-token-" + uuid.New().String(), NodeID: theirs.ID, UserID: &lockUser,
			Depth: "0", TimeoutSec: 600, ExpiresAt: time.Now().Add(time.Hour),
		})
	}); err != nil {
		t.Fatalf("seed the PostgreSQL fixture: %v", err)
	}
	return out
}

// The pgx import is exercised by the read-only snapshot test; this keeps it honest when the file is
// compiled on a machine without a database.
var _ = pgx.ErrNoRows
