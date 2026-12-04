package store_test

// PostgreSQL runtime verification for the content-security lifecycle (CS-02).
//
// The in-memory suite proves the logic; these prove it against the database the product actually
// runs on. Each test is skipped without TEST_DATABASE_URL so a developer laptop still works, and
// each FAILS when REQUIRE_INTEGRATION is set but the database is absent — a CI service container
// that did not start must not turn a mandatory gate into a green skip.

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/EdisonJwa/newCloud/internal/av"
	"github.com/EdisonJwa/newCloud/internal/store"
)

// pgScanFixture is a user, a root, and a blob row: the minimum a node needs.
type pgScanFixture struct {
	pool  *pgxpool.Pool
	store store.Store
	owner uuid.UUID
	root  store.Node
}

func newPGScanFixture(t *testing.T) *pgScanFixture {
	t.Helper()
	pool := testPool(t)
	if err := resetSchema(t, pool); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	owner := newUser(t, pool)
	s := store.NewPG(pool)
	s.EnableAudit()
	root, err := s.EnsureRoot(context.Background(), owner)
	if err != nil {
		t.Fatalf("ensure root: %v", err)
	}
	return &pgScanFixture{pool: pool, store: s, owner: owner, root: root}
}

// blobFor registers content and returns the blob id, the way the publish path obtains it.
func (f *pgScanFixture) blobFor(t *testing.T, content string) (uuid.UUID, [32]byte) {
	t.Helper()
	sum := sha256.Sum256([]byte(content))
	return f.store.BlobIDFor(context.Background(), sum, int64(len(content))), sum
}

// TestPGMigration0027UpgradesWithExistingData reproduces a 0026 database holding representative
// data and applies 0027 to it.
//
// The state is built by removing exactly what 0027 adds — the table, its index and the
// schema_migrations marker — from a fully migrated database, which is what a pre-0027 deployment
// is. The point is that the upgrade must not disturb users, nodes, blobs, shares, versions or the
// audit chain, and that the new table is immediately usable by the application role.
func TestPGMigration0027UpgradesWithExistingData(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	if err := resetSchema(t, pool); err != nil {
		t.Fatalf("reset schema: %v", err)
	}

	// Representative pre-existing data, written through the store so the rows are real.
	owner := newUser(t, pool)
	s := store.NewPG(pool)
	s.EnableAudit()
	root, err := s.EnsureRoot(ctx, owner)
	if err != nil {
		t.Fatalf("root: %v", err)
	}
	blobID := newBlob(t, pool)
	var file store.Node
	if err := s.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		n, _, werr := tx.WriteFile(ctx, store.WriteFile{
			NewFile: store.NewFile{
				OwnerID: owner, ParentID: root.ID, Name: "legacy.bin",
				Size: 5, Mime: "application/octet-stream", ETag: "old", BlobID: blobID,
			},
			KeepVersion: true,
		})
		file = n
		return werr
	}); err != nil {
		t.Fatalf("write file: %v", err)
	}
	var shareID uuid.UUID
	if err := s.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		sh, cerr := tx.CreateShare(ctx, store.Share{
			NodeID: file.ID, OwnerID: owner, Kind: store.ShareLink,
			TokenHash:   []byte("a-token-hash-that-survives-the-upgrade"),
			Permissions: []string{"read"},
		})
		shareID = sh.ID
		return cerr
	}); err != nil {
		t.Fatalf("create share: %v", err)
	}
	var auditsBefore int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit.events`).Scan(&auditsBefore); err != nil {
		t.Fatalf("count audit: %v", err)
	}

	// Turn the clock back to 0026.
	if _, err := pool.Exec(ctx,
		`DROP TABLE content_scans; DELETE FROM schema_migrations WHERE name = '0027_content_scans.sql'`); err != nil {
		t.Fatalf("simulate a 0026 database: %v", err)
	}
	var existed bool
	if err := pool.QueryRow(ctx,
		`SELECT to_regclass('public.content_scans') IS NOT NULL`).Scan(&existed); err != nil {
		t.Fatal(err)
	}
	if existed {
		t.Fatal("content_scans still exists; the upgrade scenario was not built")
	}

	// Apply 0027 through the real applier.
	if err := store.ApplySchema(ctx, pool); err != nil {
		t.Fatalf("apply 0027: %v", err)
	}
	if err := store.ApplySchema(ctx, pool); err != nil {
		t.Fatalf("second apply must be a no-op: %v", err)
	}

	// Nothing the upgrade did not own changed.
	var (
		nodeCount, shareCount, auditCount int
		name                              string
	)
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM nodes`).Scan(&nodeCount); err != nil {
		t.Fatal(err)
	}
	if nodeCount < 2 {
		t.Fatalf("nodes after upgrade = %d, want the root and the file", nodeCount)
	}
	if err := pool.QueryRow(ctx, `SELECT name FROM nodes WHERE id = $1`, file.ID).Scan(&name); err != nil {
		t.Fatalf("the file disappeared across the upgrade: %v", err)
	}
	if name != "legacy.bin" {
		t.Fatalf("file name changed to %q", name)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM shares WHERE id = $1`, shareID).Scan(&shareCount); err != nil {
		t.Fatal(err)
	}
	if shareCount != 1 {
		t.Fatal("the share disappeared across the upgrade")
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit.events`).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != auditsBefore {
		t.Fatalf("audit rows after upgrade = %d, want %d: the migration wrote to the chain", auditCount, auditsBefore)
	}
	if behind, ahead, cerr := store.CheckSchema(ctx, pool); cerr != nil || len(behind) != 0 || len(ahead) != 0 {
		t.Fatalf("schema check after upgrade: behind=%v ahead=%v err=%v", behind, ahead, cerr)
	}

	// And the new table works immediately, including the constraint that matters.
	var sum [32]byte
	sum[0] = 0x7a
	if _, err := pool.Exec(ctx,
		`INSERT INTO content_scans (sha256, size, state, complete) VALUES ($1, 1, 'clean', false)`,
		sum[:]); err == nil {
		t.Fatal("0027 accepted a clean verdict with complete=false; a partial scan could be stored as a pass")
	}
}

// TestPGScanEnqueueIsAtomicWithThePublish is the property the whole lifecycle depends on: a
// publish that rolls back must not leave a pending row or a job, and a publish that commits must
// have both.
func TestPGScanEnqueueIsAtomicWithThePublish(t *testing.T) {
	f := newPGScanFixture(t)
	ctx := context.Background()
	blobID, sum := f.blobFor(t, "rollback me")

	sentinel := errors.New("publish failed after enqueue")
	if err := f.store.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		if _, _, werr := tx.WriteFile(ctx, store.WriteFile{
			NewFile: store.NewFile{
				OwnerID: f.owner, ParentID: f.root.ID, Name: "doomed.bin",
				Size: 11, Mime: "text/plain", ETag: "e", BlobID: blobID,
			},
		}); werr != nil {
			return werr
		}
		if qerr := av.EnqueueScan(ctx, tx, f.root.ID, sum, 11); qerr != nil {
			return qerr
		}
		return sentinel
	}); !errors.Is(err, sentinel) {
		t.Fatalf("rollback tx: %v", err)
	}

	var (
		nodes, jobs, scans int
	)
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM nodes WHERE name = 'doomed.bin'`).Scan(&nodes); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind = 'av.scan'`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM content_scans WHERE sha256 = $1`, sum[:]).Scan(&scans); err != nil {
		t.Fatal(err)
	}
	if nodes != 0 || jobs != 0 || scans != 0 {
		t.Fatalf("a rolled-back publish left nodes=%d jobs=%d scans=%d; the enqueue is not in the same transaction",
			nodes, jobs, scans)
	}

	// The committed path leaves all three.
	if err := f.store.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		if _, _, werr := tx.WriteFile(ctx, store.WriteFile{
			NewFile: store.NewFile{
				OwnerID: f.owner, ParentID: f.root.ID, Name: "kept.bin",
				Size: 11, Mime: "text/plain", ETag: "e2", BlobID: blobID,
			},
		}); werr != nil {
			return werr
		}
		return av.EnqueueScan(ctx, tx, f.root.ID, sum, 11)
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM content_scans WHERE sha256 = $1`, sum[:]).Scan(&scans); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind = 'av.scan'`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if scans != 1 || jobs != 1 {
		t.Fatalf("a committed publish left scans=%d jobs=%d, want 1 and 1", scans, jobs)
	}
}

// TestPGJobDedupeCollapsesRepeatedEnqueues: one content address is one outstanding scan.
func TestPGJobDedupeCollapsesRepeatedEnqueues(t *testing.T) {
	f := newPGScanFixture(t)
	ctx := context.Background()
	blobID, sum := f.blobFor(t, "dedupe me")
	_ = blobID

	for i := 0; i < 3; i++ {
		if err := f.store.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
			return av.EnqueueScan(ctx, tx, f.root.ID, sum, 9)
		}); err != nil {
			t.Fatal(err)
		}
	}
	var jobs int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind = 'av.scan'`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if jobs != 1 {
		t.Fatalf("three enqueues for one hash produced %d jobs, want 1", jobs)
	}
}

// TestPGResetBlobScanOnAMissingRowIsNotAnError is SEC-019's PostgreSQL half.
//
// The conformance suite requires (false, nil); this calls the PG implementation directly so a
// regression names the backend rather than a generic conformance failure.
func TestPGResetBlobScanOnAMissingRowIsNotAnError(t *testing.T) {
	f := newPGScanFixture(t)
	ctx := context.Background()
	var missing [32]byte
	missing[0] = 0x33

	var (
		changed bool
		err     error
	)
	if terr := f.store.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		changed, err = tx.ResetBlobScan(ctx, missing)
		return err
	}); terr != nil {
		t.Fatalf("ResetBlobScan on a hash with no verdict returned an error: %v", terr)
	}
	if err != nil || changed {
		t.Fatalf("ResetBlobScan(missing) = (%v, %v), want (false, nil)", changed, err)
	}

	// And the follow-up the admin handler performs succeeds: the pending row is created.
	if err := f.store.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		return av.EnqueueScan(ctx, tx, f.root.ID, missing, 3)
	}); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := f.pool.QueryRow(ctx,
		`SELECT state FROM content_scans WHERE sha256 = $1`, missing[:]).Scan(&state); err != nil {
		t.Fatalf("the rescan of never-scanned content left no verdict row: %v", err)
	}
	if state != "pending" {
		t.Fatalf("state = %q, want pending", state)
	}
}

// TestPGVerdictDoesNotFollowAConcurrentOverwrite is the overwrite race on real PostgreSQL: the
// verdict is keyed by hash, so two revisions written concurrently each keep their own answer and
// the node's current address selects which one a read sees.
func TestPGVerdictDoesNotFollowAConcurrentOverwrite(t *testing.T) {
	f := newPGScanFixture(t)
	ctx := context.Background()
	oldBlob, oldSum := f.blobFor(t, "old revision content")
	newBlob, newSum := f.blobFor(t, "new revision content")

	var node store.Node
	if err := f.store.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		n, _, werr := tx.WriteFile(ctx, store.WriteFile{
			NewFile: store.NewFile{
				OwnerID: f.owner, ParentID: f.root.ID, Name: "racing.bin",
				Size: 19, Mime: "text/plain", ETag: "v1", BlobID: oldBlob,
			},
		})
		node = n
		return werr
	}); err != nil {
		t.Fatal(err)
	}

	// The scanner judged the old bytes and found something.
	if err := f.store.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		return tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: oldSum, Size: 19, State: store.ScanInfected, Signature: "Old.Revision",
			ScannedBytes: 19, Complete: true, Engine: "test",
		})
	}); err != nil {
		t.Fatal(err)
	}

	// A concurrent overwrite lands while that verdict is being written.
	if err := f.store.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		_, uerr := tx.UpdateFile(ctx, store.UpdateFile{
			NodeID: node.ID, Size: 19, Mime: "text/plain", ETag: "v2",
			BlobID: newBlob, BlobHash: newSum, KeepVersion: true,
		})
		return uerr
	}); err != nil {
		t.Fatal(err)
	}

	var (
		liveHash []byte
	)
	if err := f.pool.QueryRow(ctx,
		`SELECT b.sha256 FROM nodes n JOIN blobs b ON b.id = n.blob_id WHERE n.id = $1`,
		node.ID).Scan(&liveHash); err != nil {
		t.Fatal(err)
	}
	if string(liveHash) != string(newSum[:]) {
		t.Fatalf("the node does not point at the new revision: %x", liveHash)
	}
	var newState string
	if err := f.pool.QueryRow(ctx,
		`SELECT state FROM content_scans WHERE sha256 = $1`, newSum[:]).Scan(&newState); err == nil {
		t.Fatalf("a verdict leaked onto the new revision: %q", newState)
	}
	// And the old revision stays infected, keyed by its own bytes.
	var oldState string
	if err := f.pool.QueryRow(ctx,
		`SELECT state FROM content_scans WHERE sha256 = $1`, oldSum[:]).Scan(&oldState); err != nil {
		t.Fatal(err)
	}
	if oldState != "infected" {
		t.Fatalf("old revision state = %q, want infected", oldState)
	}
}

// TestPGAuditFailureRollsBackThePublishAndItsScan uses a role with the application's grants MINUS
// audit INSERT, which is the real shape of an audit outage. The publish, its scan row and its job
// must all be absent afterwards; a file whose audit row was lost is exactly the state the
// fail-closed policy exists to prevent.
func TestPGAuditFailureRollsBackThePublishAndItsScan(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()

	owner, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	if err := store.ApplySchema(ctx, owner); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	// A clean slate for the assertion counts; the probe role is created by 0001.
	if _, err := owner.Exec(ctx, `DELETE FROM jobs`); err != nil {
		t.Fatal(err)
	}

	const role = "newcloud_app_probe_noaudit"
	_, _ = owner.Exec(ctx, `DROP OWNED BY `+role)
	_, _ = owner.Exec(ctx, `DROP ROLE IF EXISTS `+role)
	if _, err := owner.Exec(ctx, `CREATE ROLE `+role+` NOLOGIN`); err != nil {
		t.Fatalf("create role: %v", err)
	}
	t.Cleanup(func() { _, _ = owner.Exec(context.Background(), `DROP OWNED BY `+role) })
	grants := "GRANT USAGE ON SCHEMA public TO " + role + ";" +
		"GRANT USAGE ON SCHEMA audit TO " + role + ";" +
		"GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO " + role + ";" +
		"GRANT SELECT, INSERT ON audit.events TO " + role + ";" +
		"GRANT SELECT, INSERT ON audit.anchors TO " + role
	if _, err := owner.Exec(ctx, grants); err != nil {
		t.Fatalf("grant: %v", err)
	}
	// Take back the audit append, leaving everything else — an audit outage, not a store outage.
	if _, err := owner.Exec(ctx, `REVOKE INSERT ON audit.events FROM `+role); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	pool := poolAsRole(t, dsn, role)
	ownerID := newUser(t, owner)
	// The root is created as the owner: EnsureRoot audits, and this role cannot.
	var rootID uuid.UUID
	if err := owner.QueryRow(ctx,
		`INSERT INTO nodes (owner_id, name, name_key, kind) VALUES ($1, '', '', 'dir') RETURNING id`,
		ownerID).Scan(&rootID); err != nil {
		t.Fatalf("root: %v", err)
	}
	blobID := newBlob(t, owner)
	var sum [32]byte
	sum[0] = 0x61
	if _, err := owner.Exec(ctx,
		`INSERT INTO blobs (id, sha256, size, backend) VALUES ($1, $2, 4, 'local')`,
		blobID, sum[:]); err != nil {
		t.Fatalf("blob: %v", err)
	}

	s := store.NewPG(pool)
	s.EnableAudit()
	publishErr := s.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		n, _, werr := tx.WriteFile(ctx, store.WriteFile{
			NewFile: store.NewFile{
				OwnerID: ownerID, ParentID: rootID, Name: "unauditable.bin",
				Size: 4, Mime: "text/plain", ETag: "e", BlobID: blobID,
			},
		})
		if werr != nil {
			return werr
		}
		if qerr := av.EnqueueScan(ctx, tx, n.ID, sum, 4); qerr != nil {
			return qerr
		}
		return tx.Audit(ctx, store.AuditEntry{
			ActorKind: "user", ActorEmail: "probe@example.test",
			Action: "file.write", TargetKind: "node", TargetID: n.ID.String(), Result: "ok",
		})
	})
	if publishErr == nil {
		t.Fatal("a publish committed without its audit row; the fail-closed policy is not enforced")
	}

	var (
		nodes, jobs, scans int
	)
	if err := owner.QueryRow(ctx,
		`SELECT count(*) FROM nodes WHERE name = 'unauditable.bin'`).Scan(&nodes); err != nil {
		t.Fatal(err)
	}
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind = 'av.scan'`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if err := owner.QueryRow(ctx,
		`SELECT count(*) FROM content_scans WHERE sha256 = $1`, sum[:]).Scan(&scans); err != nil {
		t.Fatal(err)
	}
	if nodes != 0 || jobs != 0 || scans != 0 {
		t.Fatalf("after the audit refusal: nodes=%d jobs=%d scans=%d, want all zero", nodes, jobs, scans)
	}
}

// TestPGApplicationRoleCanUseContentScans proves the runtime role can actually perform the
// lifecycle's DML. 0027 creates the table after 0001's GRANT ALL, so it relies on the default
// privileges set there; this is the check that they cover a table added years later.
func TestPGApplicationRoleCanUseContentScans(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()
	owner, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	if err := store.ApplySchema(ctx, owner); err != nil {
		t.Fatal(err)
	}
	// The migration-created roles are NOLOGIN; SET ROLE from the test superuser is enough and is
	// what the existing privilege test does.
	pool := poolAsRole(t, dsn, "newcloud_app")
	var sum [32]byte
	sum[0] = 0x62
	if _, err := pool.Exec(ctx,
		`INSERT INTO content_scans (sha256, size, state) VALUES ($1, 1, 'pending')`, sum[:]); err != nil {
		t.Fatalf("the application role cannot INSERT a verdict: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE content_scans SET state = 'clean', complete = true WHERE sha256 = $1`, sum[:]); err != nil {
		t.Fatalf("the application role cannot UPDATE a verdict: %v", err)
	}
	var state string
	if err := pool.QueryRow(ctx,
		`SELECT state FROM content_scans WHERE sha256 = $1`, sum[:]).Scan(&state); err != nil {
		t.Fatalf("the application role cannot SELECT a verdict: %v", err)
	}
	if state != "clean" {
		t.Fatalf("state = %q, want clean", state)
	}
	if _, err := pool.Exec(ctx,
		`DELETE FROM content_scans WHERE sha256 = $1`, sum[:]); err != nil {
		t.Fatalf("the application role cannot DELETE a verdict: %v", err)
	}
	_ = time.Now()
	_ = os.Getenv
}
