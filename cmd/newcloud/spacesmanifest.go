package main

// `newcloud spaces manifest` — the read-only adoption inventory for Team Spaces (ADR-0019).
//
// The design document's migration sequence starts with "a read-only manifest on a consistent
// copy", and this command IS that step rather than a procedure described in prose. It inventories
// every creator-bound space the current schema can express — a node carrying `owner_group_id`,
// live or trashed — and reports what a conversion would have to decide:
//
//   - nested and overlapping candidates, so two marked roots in one tree are visible from both
//     sides;
//   - bytes by contributor, which is the quota question a conversion cannot answer itself;
//   - grants inside the subtree AND inherited from above, kept separate because an inherited grant
//     lives outside the space and does not travel with it;
//   - issuer-bound shares, meaning a live link whose authority is an account other than the
//     space's owner row;
//   - locks, versions and trashed subtree roots.
//
// It writes nothing. Against PostgreSQL it runs its queries in one `REPEATABLE READ READ ONLY`
// transaction, so the numbers describe a single snapshot and a write would be a database error
// rather than a convention. Against the in-memory backend (no DATABASE_URL) it copies under the
// store's read lock and marks the report `fixture_data: true`, because process-local state is a
// fixture and must never be read as deployment evidence.
//
// Share tokens, password hashes and lock tokens are not selected by any query here: the output is
// meant to be copied between machines and reviewed, and it must not be replayable.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/EdisonJwa/newCloud/internal/store"
)

func spacesCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("spaces: expected a subcommand (manifest); run `newcloud help`")
	}
	switch args[0] {
	case "manifest":
		return spacesManifestCommand(args[1:])
	case "-h", "--help", "help":
		fmt.Print(`usage: newcloud spaces manifest [--out FILE]

Inventories the existing creator-bound spaces (nodes.owner_group_id) for the Team Spaces
adoption (ADR-0019). Read-only: the PostgreSQL reader holds a REPEATABLE READ READ ONLY
transaction and no query selects a share token, password hash or lock token.

The report is JSON on stdout, or written to --out when given. Set DATABASE_URL to read a
deployment; without it the command reads the in-memory backend, which holds no deployment
data, and the report then says "fixture_data": true.
`)
		return nil
	default:
		return fmt.Errorf("spaces: unknown subcommand %q (want manifest)", args[0])
	}
}

func spacesManifestCommand(args []string) error {
	flags := flag.NewFlagSet("spaces manifest", flag.ContinueOnError)
	out := flags.String("out", "", "write the JSON report to this file instead of stdout")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	var source store.ManifestSource
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		// No database: the in-memory backend, which is empty in a fresh process. Saying so is the
		// point — the report labels itself a fixture rather than reporting "0 candidates" as though
		// it had looked at a deployment and found nothing.
		source = store.NewMemory()
	} else {
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			return fmt.Errorf("spaces manifest: connect: %w", err)
		}
		defer pool.Close()
		if err := pool.Ping(ctx); err != nil {
			return fmt.Errorf("spaces manifest: ping: %w", err)
		}
		source = store.ManifestFromPool(pool)
	}

	report, err := source.SpacesManifest(ctx)
	if err != nil {
		return fmt.Errorf("spaces manifest: %w", err)
	}

	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("spaces manifest: encode: %w", err)
	}
	raw = append(raw, '\n')

	if *out == "" {
		_, werr := os.Stdout.Write(raw)
		return werr
	}
	// 0600: the report names accounts, grants and space contents. It is not a secret in the way a
	// token is, but it is a map of who can reach what, and it has no business being world-readable.
	if err := os.WriteFile(*out, raw, 0o600); err != nil {
		return fmt.Errorf("spaces manifest: write %s: %w", *out, err)
	}
	return nil
}
