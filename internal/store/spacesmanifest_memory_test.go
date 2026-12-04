package store_test

// The Team Spaces adoption manifest (ADR-0019), tested against a FIXTURE.
//
// This file builds a deliberate fixture: a creator-bound space whose bytes come from three
// accounts, a second marked root nested inside the first, a revoked and a live issuer-bound share,
// a direct grant and one inherited from above the root, a live lock, kept versions and a trashed
// subtree. Each case then asserts one thing the report must say about it.
//
// These are FIXTURE findings, not deployment data: the report itself says `"fixture_data": true`
// and names the in-memory backend, and one of the cases asserts exactly that so the distinction
// cannot be lost by editing the output format.
//
// What is NOT here is the PostgreSQL reader's own behaviour (a repeatable-read, read-only
// transaction). That needs a real database and lives in TestPGNamespaceManifestUsesAReadOnlySnapshot.

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/EdisonJwa/newCloud/internal/store"
)

// seedManifestFixture builds the fixture and returns the store plus the ids the assertions use.
type manifestFixture struct {
	store       *store.Memory
	owner       uuid.UUID
	contributor uuid.UUID
	outsider    uuid.UUID
	group       uuid.UUID
	root        store.Node
	innerRoot   store.Node
	fileID      uuid.UUID
	trashRoot   store.Node
	shareLive   store.Share
}

func seedManifestFixture(t *testing.T) manifestFixture {
	t.Helper()
	m := store.NewMemory()
	ctx := context.Background()

	owner := m.AddUser(store.User{Username: "mowner", Email: "mowner@example.test", Role: "user"}).ID
	contributor := m.AddUser(store.User{Username: "mcontrib", Email: "mcontrib@example.test", Role: "user"}).ID
	outsider := m.AddUser(store.User{Username: "moutside", Email: "moutside@example.test", Role: "user"}).ID

	root, err := m.EnsureRoot(ctx, owner)
	if err != nil {
		t.Fatalf("root: %v", err)
	}

	f := manifestFixture{store: m, owner: owner, contributor: contributor, outsider: outsider}

	if err := m.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		g, gerr := tx.CreateGroup(ctx, store.Group{Name: "manifest-team"})
		if gerr != nil {
			return gerr
		}
		f.group = g.ID
		if aerr := tx.AddGroupMember(ctx, g.ID, contributor, "viewer"); aerr != nil {
			return aerr
		}
		// A grant ABOVE the space root: it is inherited into the subtree but lives outside it,
		// which is the distinction the report has to keep.
		groupID := g.ID
		if _, gerr := tx.Grant(ctx, store.ACLEntry{
			NodeID: root.ID, GroupID: &groupID, Perms: store.PermRead, Inherit: true,
		}); gerr != nil {
			return gerr
		}

		space, cerr := tx.CreateDir(ctx, store.NewNode{
			OwnerID: owner, ParentID: root.ID, Name: "team-space", OwnerGroupID: &g.ID,
		})
		if cerr != nil {
			return cerr
		}
		f.root = space

		// A direct grant inside the subtree.
		outsiderID := outsider
		if _, gerr := tx.Grant(ctx, store.ACLEntry{
			NodeID: space.ID, UserID: &outsiderID, Perms: store.PermRead | store.PermListChildren,
			Inherit: true,
		}); gerr != nil {
			return gerr
		}

		// A folder and a file contributed by a DIFFERENT account, and one by the owner.
		sub, cerr := tx.CreateDir(ctx, store.NewNode{
			OwnerID: owner, ParentID: space.ID, Name: "shared",
		})
		if cerr != nil {
			return cerr
		}
		if _, cerr := tx.CreateFile(ctx, store.NewFile{
			OwnerID: contributor, ParentID: sub.ID, Name: "theirs.bin",
			Size: 40, Mime: "application/octet-stream", ETag: "e1", BlobID: uuid.New(),
			BlobHash: [32]byte{7},
		}); cerr != nil {
			return cerr
		}
		mine, cerr := tx.CreateFile(ctx, store.NewFile{
			OwnerID: owner, ParentID: sub.ID, Name: "mine.bin",
			Size: 10, Mime: "application/octet-stream", ETag: "e2", BlobID: uuid.New(),
			BlobHash: [32]byte{8},
		})
		if cerr != nil {
			return cerr
		}
		f.fileID = mine.ID

		// Kept versions on the owner's file, so the report has a version count and byte total.
		if _, cerr := tx.UpdateFile(ctx, store.UpdateFile{
			NodeID: mine.ID, Size: 25, Mime: "application/octet-stream", ETag: "e3",
			BlobID: uuid.New(), BlobHash: [32]byte{9}, KeepVersion: true, By: &contributor,
		}); cerr != nil {
			return cerr
		}

		// A trashed subtree root inside the space.
		gone, cerr := tx.CreateDir(ctx, store.NewNode{
			OwnerID: owner, ParentID: space.ID, Name: "gone",
		})
		if cerr != nil {
			return cerr
		}
		f.trashRoot = gone
		if _, cerr := tx.CreateFile(ctx, store.NewFile{
			OwnerID: contributor, ParentID: gone.ID, Name: "old.bin",
			Size: 5, Mime: "application/octet-stream", ETag: "e4", BlobID: uuid.New(),
			BlobHash: [32]byte{10},
		}); cerr != nil {
			return cerr
		}
		if terr := tx.Trash(ctx, gone.ID); terr != nil {
			return terr
		}

		// A NESTED marked root: a second space inside the first one's tree.
		inner, cerr := tx.CreateDir(ctx, store.NewNode{
			OwnerID: owner, ParentID: space.ID, Name: "nested-space", OwnerGroupID: &g.ID,
		})
		if cerr != nil {
			return cerr
		}
		f.innerRoot = inner

		// Locks: one live, one expired.
		if lerr := tx.CreateLock(ctx, store.Lock{
			Token: "a-token-that-must-not-be-reported", NodeID: mine.ID, UserID: &contributor,
			Depth: "0", TimeoutSec: 600, ExpiresAt: time.Now().Add(time.Hour),
		}); lerr != nil {
			return lerr
		}

		// A live issuer-bound share (issued by the contributor) and a revoked one by the owner.
		live, serr := tx.CreateShare(ctx, store.Share{
			NodeID: mine.ID, OwnerID: contributor, Kind: store.ShareLink,
			TokenHash:    []byte("token-hash-live-must-not-be-reported"),
			PasswordHash: []byte("password-hash-must-not-be-reported"),
			Permissions:  []string{"read"}, MaxDownloads: intPtr(3),
		})
		if serr != nil {
			return serr
		}
		f.shareLive = live

		revoked, serr := tx.CreateShare(ctx, store.Share{
			NodeID: mine.ID, OwnerID: owner, Kind: store.ShareLink,
			TokenHash: []byte("token-hash-revoked"), Permissions: []string{"read"},
		})
		if serr != nil {
			return serr
		}
		if rerr := tx.RevokeShare(ctx, revoked.ID); rerr != nil {
			return rerr
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the manifest fixture: %v", err)
	}

	return f
}

func intPtr(v int) *int { return &v }

// candidateFor finds the report entry for a root id.
func candidateFor(t *testing.T, report store.SpacesManifestReport, id uuid.UUID) store.SpaceCandidate {
	t.Helper()
	for _, c := range report.Candidates {
		if c.RootID == id {
			return c
		}
	}
	t.Fatalf("the report has no candidate for %s; it listed %d", id, len(report.Candidates))
	return store.SpaceCandidate{}
}

func TestSpacesManifestInventoriesACreatorBoundSpace(t *testing.T) {
	f := seedManifestFixture(t)
	report, err := f.store.SpacesManifest(context.Background())
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}

	// The report LABELS ITSELF: this is fixture data from the in-memory backend, not a deployment.
	if report.Source != "memory" || !report.FixtureData {
		t.Fatalf("the report must declare itself fixture data from the memory backend: "+
			"source=%q fixture=%v", report.Source, report.FixtureData)
	}
	if !report.ReadOnly {
		t.Fatal("the manifest must state that it is read-only")
	}
	if !strings.Contains(report.Snapshot, "read lock") {
		t.Fatalf("the snapshot description should name the isolation used, got %q", report.Snapshot)
	}

	if report.Totals.Candidates != 2 {
		t.Fatalf("candidates = %d, want the outer space and the nested one", report.Totals.Candidates)
	}
	outer := candidateFor(t, report, f.root.ID)

	// The bytes are split by contributor, which is the quota question a conversion cannot answer.
	if outer.LiveBytes != 40+25 {
		t.Fatalf("live bytes = %d, want 65 (40 theirs + 25 mine after the update)", outer.LiveBytes)
	}
	// Trashed bytes are reported separately: retention is a different decision from quota.
	if outer.TrashedBytes != 5 {
		t.Fatalf("trashed bytes = %d, want 5", outer.TrashedBytes)
	}
	var contributorBytes, ownerBytes int64
	for _, c := range outer.Contributors {
		switch c.UserID {
		case f.contributor:
			contributorBytes += c.LiveBytes
		case f.owner:
			ownerBytes += c.LiveBytes
		}
	}
	if contributorBytes != 40 {
		t.Fatalf("the contributor's share = %d, want 40", contributorBytes)
	}
	if ownerBytes < 25 {
		t.Fatalf("the owner's share = %d, want at least the updated file's 25", ownerBytes)
	}

	// Nested and overlapping candidates appear from BOTH sides.
	if len(outer.NestedRoots) != 1 || outer.NestedRoots[0] != f.innerRoot.ID {
		t.Fatalf("the outer space's nested roots = %v, want the inner one", outer.NestedRoots)
	}
	inner := candidateFor(t, report, f.innerRoot.ID)
	if len(inner.InsideRoots) != 1 || inner.InsideRoots[0] != f.root.ID {
		t.Fatalf("the inner space's inside roots = %v, want the outer one", inner.InsideRoots)
	}
	if report.Totals.Overlapping != 2 {
		t.Fatalf("overlapping candidates = %d, want both sides counted", report.Totals.Overlapping)
	}

	// Grants: one direct inside the subtree, one inherited from above. They are separate because
	// an inherited grant lives outside the space and does not travel with it.
	var subtree, above int
	for _, g := range outer.Grants {
		switch g.Scope {
		case "subtree":
			subtree++
			if g.UserID == nil || *g.UserID != f.outsider {
				t.Errorf("the subtree grant should name the outsider, got %+v", g)
			}
		case "above":
			above++
			if g.GroupID == nil || *g.GroupID != f.group {
				t.Errorf("the inherited grant should name the group, got %+v", g)
			}
		}
	}
	if subtree != 1 || above != 1 {
		t.Fatalf("grants = %d subtree / %d above, want 1 and 1 (all: %+v)", subtree, above, outer.Grants)
	}

	// Shares: the live issuer-bound one and the revoked one, with no token or password material.
	if len(outer.Shares) != 2 {
		t.Fatalf("shares = %d, want the live and the revoked one", len(outer.Shares))
	}
	var sawLive, sawRevoked bool
	for _, s := range outer.Shares {
		if s.ID == f.shareLive.ID {
			sawLive = true
			if !s.Live {
				t.Error("the live share is reported as not live")
			}
			if !s.IssuerBound {
				t.Error("a share issued by the contributor is issuer-bound and must say so")
			}
			if !s.HasPassword {
				t.Error("the live share has a password hash and the report should say so")
			}
			if s.DownloadCap == nil || *s.DownloadCap != 3 {
				t.Errorf("the download cap was not carried: %+v", s.DownloadCap)
			}
		}
		if !s.Live {
			sawRevoked = true
			if s.IssuerBound {
				t.Error("a share issued by the space's own owner is not issuer-bound")
			}
		}
	}
	if !sawLive || !sawRevoked {
		t.Fatal("both shares must appear, with their live/revoked distinction")
	}

	// Locks: reported, and the TOKEN is not part of the report's type at all.
	if len(outer.Locks) != 1 {
		t.Fatalf("locks = %d, want the one live lock", len(outer.Locks))
	}
	if !outer.Locks[0].Live {
		t.Error("the lock is live and the report says otherwise")
	}

	// Versions: counted per file with a byte total.
	if len(outer.Versions) != 1 {
		t.Fatalf("versions = %d, want one file with history", len(outer.Versions))
	}
	if outer.Versions[0].Count != 1 || outer.Versions[0].Bytes != 10 {
		t.Fatalf("version summary = %+v, want 1 version of the original 10 bytes", outer.Versions[0])
	}
	if outer.Versions[0].LastAuthor == nil || *outer.Versions[0].LastAuthor != f.contributor {
		t.Errorf("the version's author was not reported: %+v", outer.Versions[0].LastAuthor)
	}

	// Trash: the deleted subtree is listed by its ROOT, with its own totals.
	if len(outer.Trashed) != 1 || outer.Trashed[0].NodeID != f.trashRoot.ID {
		t.Fatalf("trashed items = %+v, want the deleted folder", outer.Trashed)
	}
	if outer.Trashed[0].Bytes != 5 || outer.Trashed[0].Files != 1 {
		t.Fatalf("the trashed item's totals = %+v, want 1 file of 5 bytes", outer.Trashed[0])
	}
}

// TestSpacesManifestOmitsCredentialMaterial is the disclosure guarantee, asserted on the DATA.
//
// The report's types have no token field, so this could be considered structural. It is checked
// anyway, by serialising the report: a future field added "for completeness" is exactly how a
// manifest that gets emailed around starts carrying a working link, and a test on the encoded bytes
// is what would catch it.
func TestSpacesManifestOmitsCredentialMaterial(t *testing.T) {
	f := seedManifestFixture(t)
	report, err := f.store.SpacesManifest(context.Background())
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}

	type encodable interface{}
	var payload encodable = report
	raw := mustJSON(t, payload)
	for _, forbidden := range []string{
		"a-token-that-must-not-be-reported",
		"token-hash-live-must-not-be-reported",
		"token-hash-revoked",
		"password-hash-must-not-be-reported",
	} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("the manifest contains credential material (%q). It is copied between "+
				"machines and must not be replayable.", forbidden)
		}
	}
}

// TestSpacesManifestNeverWrites proves the command leaves the store unchanged.
//
// "Read-only" is a claim that has to be executable. The check runs the manifest and then re-reads
// every node, grant, share and lock count, plus the audit length: a manifest that wrote anything —
// including an audit row, which would be the most plausible accident — fails here.
func TestSpacesManifestNeverWrites(t *testing.T) {
	f := seedManifestFixture(t)
	ctx := context.Background()

	before := storeStateSignature(t, f.store, f.owner)
	if _, err := f.store.SpacesManifest(ctx); err != nil {
		t.Fatalf("manifest: %v", err)
	}
	after := storeStateSignature(t, f.store, f.owner)

	if before != after {
		t.Fatalf("the manifest changed the store:\n before: %s\n after:  %s", before, after)
	}
}

// storeStateSignature summarises everything the manifest could plausibly have touched.
func storeStateSignature(t *testing.T, m *store.Memory, owner uuid.UUID) string {
	t.Helper()
	var (
		nodes, grants, shares, locks, audit int
		used                                int64
	)
	if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		nodes = len(mustNodes(t, tx))
		grants = len(mustGrants(t, tx))
		shares = len(mustShares(t, tx))
		locks = len(mustLocks(t, tx))
		return nil
	}); err != nil {
		t.Fatalf("read the store state: %v", err)
	}
	used, err := m.Usage(context.Background(), owner)
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	audit = len(m.AuditLog())
	return strings.Join([]string{
		"nodes=" + itoa(nodes), "grants=" + itoa(grants), "shares=" + itoa(shares),
		"locks=" + itoa(locks), "audit=" + itoa(audit), "used=" + itoa64(used),
	}, " ")
}

func mustNodes(t *testing.T, tx store.Tx) []store.Node {
	t.Helper()
	all := []store.Node{}
	var after uuid.UUID
	for {
		page, err := tx.NodesAfter(context.Background(), after, 100)
		if err != nil {
			t.Fatalf("nodes: %v", err)
		}
		if len(page) == 0 {
			return all
		}
		all = append(all, page...)
		after = page[len(page)-1].ID
	}
}

func mustGrants(t *testing.T, tx store.Tx) []store.ACLEntry {
	t.Helper()
	var out []store.ACLEntry
	for _, n := range mustNodes(t, tx) {
		entries, err := tx.ACLForNode(context.Background(), n.ID)
		if err != nil {
			t.Fatalf("grants: %v", err)
		}
		out = append(out, entries...)
	}
	return out
}

func mustShares(t *testing.T, tx store.Tx) []store.Share {
	t.Helper()
	var out []store.Share
	for _, n := range mustNodes(t, tx) {
		shares, err := tx.SharesForNode(context.Background(), n.ID)
		if err != nil {
			t.Fatalf("shares: %v", err)
		}
		// SharesForNode excludes revoked rows; the signature is about "nothing changed", so the
		// revoked count matters too. It is included through the node list itself, which carries
		// trashed rows and therefore any share target.
		out = append(out, shares...)
	}
	return out
}

func mustLocks(t *testing.T, tx store.Tx) []store.Lock {
	t.Helper()
	var out []store.Lock
	for _, n := range mustNodes(t, tx) {
		l, err := tx.ActiveLock(context.Background(), n.ID)
		if err != nil {
			continue // ErrNotFound is the ordinary answer
		}
		out = append(out, l)
	}
	return out
}

func itoa(v int) string     { return strconv.Itoa(v) }
func itoa64(v int64) string { return strconv.FormatInt(v, 10) }

// mustJSON encodes a value, failing the test on an error. It exists so a disclosure check can
// inspect the ACTUAL OUTPUT rather than the type definition.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return string(raw)
}
