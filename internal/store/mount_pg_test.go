package store_test

// PostgreSQL verification for migration 0028 (SFTP host-key pinning), per the Project Owner
// directive: upgrade with existing mounts, application-role permissions, existing unpinned mounts,
// host-key rotation, and that the pin survives a data round trip in the format a dump uses.

import (
	"bytes"
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/EdisonJwa/newCloud/internal/store"
)

func TestPGMigration0028HostKeyUpgrade(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	if err := resetSchema(t, pool); err != nil {
		t.Fatalf("reset schema: %v", err)
	}

	// A deployment that existed before 0028: a user, a mount point, and an SFTP mount with no pin.
	owner := newUser(t, pool)
	s := store.NewPG(pool)
	root, err := s.EnsureRoot(ctx, owner)
	if err != nil {
		t.Fatalf("root: %v", err)
	}
	var mountID uuid.UUID
	if err := s.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		node, nerr := tx.CreateDir(ctx, store.NewNode{
			OwnerID: owner, ParentID: root.ID, Name: "legacy-sftp",
		})
		if nerr != nil {
			return nerr
		}
		m, merr := tx.CreateMount(ctx, store.NewMount{
			ID: uuid.New(), NodeID: node.ID, OwnerID: owner, Name: "legacy-sftp",
			Scheme: "sftp", Endpoint: "sftp://legacy.example.test:22",
			Username: "svc", SecretEnc: []byte("ciphertext"), CreatedBy: owner,
			// No HostKey: this row predates the column.
		})
		mountID = m.ID
		return merr
	}); err != nil {
		t.Fatalf("create legacy mount: %v", err)
	}

	// Turn the schema back into a 0027 deployment.
	if _, err := pool.Exec(ctx, `ALTER TABLE mounts DROP COLUMN host_key`); err != nil {
		t.Fatalf("simulate 0027: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`DELETE FROM schema_migrations WHERE name LIKE '0028%'`); err != nil {
		t.Fatalf("remove 0028 marker: %v", err)
	}

	// Apply 0028 through the real applier, twice (idempotent).
	if err := store.ApplySchema(ctx, pool); err != nil {
		t.Fatalf("apply 0028: %v", err)
	}
	if err := store.ApplySchema(ctx, pool); err != nil {
		t.Fatalf("second apply must be a no-op: %v", err)
	}

	// The existing row survived, unpinned, with its node and credential intact.
	var got store.Mount
	if err := s.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		var merr error
		got, merr = tx.MountByID(ctx, mountID)
		return merr
	}); err != nil {
		t.Fatalf("mount after upgrade: %v", err)
	}
	if got.HostKey != "" {
		t.Fatalf("an upgraded mount gained a pin it never had: %q", got.HostKey)
	}
	if got.Scheme != "sftp" || got.Endpoint != "sftp://legacy.example.test:22" {
		t.Fatalf("mount fields changed across the upgrade: %+v", got)
	}
	if !bytes.Equal(got.SecretEnc, []byte("ciphertext")) {
		t.Fatal("the encrypted credential changed across the upgrade")
	}
	var nodeCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM nodes WHERE id = $1`, got.NodeID).Scan(&nodeCount); err != nil {
		t.Fatal(err)
	}
	if nodeCount != 1 {
		t.Fatal("the mount-point node disappeared across the upgrade")
	}

	// The application role can read and update the pin. 0028 creates a column on a table that
	// existed long before it, so this is the check that the grant still covers it.
	app := poolAsRole(t, testDSN(t), "newcloud_app")
	const pin = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	if _, err := app.Exec(ctx, `UPDATE mounts SET host_key = $2 WHERE id = $1`, mountID, pin); err != nil {
		t.Fatalf("the application role cannot update host_key: %v", err)
	}
	var appRead string
	if err := app.QueryRow(ctx, `SELECT host_key FROM mounts WHERE id = $1`, mountID).Scan(&appRead); err != nil {
		t.Fatalf("the application role cannot read host_key: %v", err)
	}
	if appRead != pin {
		t.Fatalf("application role read %q, want %q", appRead, pin)
	}

	// Rotation through the store contract, then read back.
	const rotated = "SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	if err := s.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		return tx.SetMountHostKey(ctx, mountID, rotated)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		got, err := tx.MountByID(ctx, mountID)
		if err != nil {
			return err
		}
		if got.HostKey != rotated {
			t.Fatalf("rotated pin = %q, want %q", got.HostKey, rotated)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// A data round trip in PostgreSQL's COPY text format — the format pg_dump emits — carries the
	// pin. This proves the backup stream includes it and that it can be reloaded; the full
	// dump/restore drill is the separate `newcloud drill` tool.
	assertCopyRoundTripCarriesHostKey(t, pool, mountID, rotated)
}

// assertCopyRoundTripCarriesHostKey copies the mounts table out in COPY text format and back into a
// temp table, then compares the pin.
func assertCopyRoundTripCarriesHostKey(t *testing.T, pool *pgxpool.Pool, id uuid.UUID, want string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()

	var dump bytes.Buffer
	if _, err := conn.Conn().PgConn().CopyTo(ctx, &dump,
		`COPY (SELECT id, host_key FROM mounts WHERE id = '`+id.String()+`') TO STDOUT`); err != nil {
		t.Fatalf("copy out: %v", err)
	}
	if !bytes.Contains(dump.Bytes(), []byte(want)) {
		t.Fatalf("the dump stream does not contain the pin %q:\n%s", want, dump.String())
	}
	if _, err := conn.Exec(ctx,
		`CREATE TEMP TABLE mounts_hostkey_roundtrip (id uuid, host_key text)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Conn().PgConn().CopyFrom(ctx, bytes.NewReader(dump.Bytes()),
		`COPY mounts_hostkey_roundtrip (id, host_key) FROM STDIN`); err != nil {
		t.Fatalf("copy in: %v", err)
	}
	var got string
	if err := conn.QueryRow(ctx,
		`SELECT host_key FROM mounts_hostkey_roundtrip WHERE id = $1`, id).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("restored pin = %q, want %q", got, want)
	}
}
