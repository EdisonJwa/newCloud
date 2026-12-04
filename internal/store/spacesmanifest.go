package store

// The Team Spaces adoption manifest (ADR-0019, "Migration").
//
// The Project Owner's instruction is that no destructive migration starts before an ADR is
// approved, and the design doc's first step is a READ-ONLY manifest on a consistent copy. This
// file is that step: it inventories every creator-bound space the current schema can express — a
// node carrying `owner_group_id` — and reports what a conversion would have to decide.
//
// What the marker CANNOT express is as important as what it can. `owner_group_id` is
// ON DELETE SET NULL, so a space whose group was deleted has already become an ordinary folder and
// is invisible here. There is no way to detect those rows after the fact, and pretending otherwise
// would make the manifest report "nothing to review" for a deployment that has them. The Notes
// section of the report says so explicitly.
//
// Nothing here writes. The PostgreSQL implementation runs its queries inside a
// `REPEATABLE READ READ ONLY` transaction, so the database itself refuses a write; the in-memory
// implementation copies what it needs under the store's read lock and then analyses the copy. Both
// produce the same report shape from the same analysis function, which is what lets the fixture
// cases in the shared conformance suite mean something.

import (
	"context"
	"sort"
	"time"

	"github.com/google/uuid"
)

// ManifestSource is implemented by the backends that can produce the adoption manifest.
//
// It is deliberately NOT part of Store: the manifest is an operator tool, not a request-path
// capability, and putting it on Store would require every implementation — including test doubles
// — to answer a deployment-wide inventory question it has no reason to know about.
type ManifestSource interface {
	// SpacesManifest inventories the creator-bound spaces. It is read-only.
	SpacesManifest(ctx context.Context) (SpacesManifestReport, error)
}

// SpacesManifestReport is the whole manifest.
type SpacesManifestReport struct {
	GeneratedAt time.Time `json:"generated_at"`
	// Source names the backend the data came from. It is the field an operator reads first,
	// because the two possible answers mean different things: "postgres" is deployment data and
	// "memory" is a process-local fixture whose contents prove nothing about any deployment.
	Source string `json:"source"`
	// FixtureData is true when the reported rows are test/development fixtures rather than a
	// deployment's data. It is redundant with Source on purpose: a consumer that only reads this
	// field still cannot mistake a fixture for evidence.
	FixtureData bool `json:"fixture_data"`
	// ReadOnly is always true and states the guarantee rather than leaving it to a comment.
	ReadOnly bool `json:"read_only"`
	// Snapshot names the isolation the reading used, so "the numbers agree with each other" is
	// checkable rather than assumed.
	Snapshot   string               `json:"snapshot"`
	Candidates []SpaceCandidate     `json:"candidates"`
	Totals     SpacesManifestTotals `json:"totals"`
	Notes      []string             `json:"notes,omitempty"`
}

// SpacesManifestTotals is the deployment-wide summary.
type SpacesManifestTotals struct {
	Candidates   int   `json:"candidates"`
	TrashedRoots int   `json:"trashed_roots"`
	Overlapping  int   `json:"overlapping_candidates"`
	LiveBytes    int64 `json:"live_bytes"`
	TrashedBytes int64 `json:"trashed_bytes"`
}

// SpaceCandidate is one creator-bound space, with everything a conversion decision needs.
type SpaceCandidate struct {
	RootID   uuid.UUID `json:"root_id"`
	RootName string    `json:"root_name"`
	// RootState is "live" or "trashed". A trashed space root is still a candidate: its bytes and
	// grants exist, and a conversion that skipped it would strand the subtree.
	RootState string `json:"root_state"`
	// OwnerID is the account the root row names today — the creator. It is exactly the coupling
	// the registry removes: deleting this account trashes the whole subtree.
	OwnerID      uuid.UUID `json:"owner_id"`
	OwnerGroupID uuid.UUID `json:"owner_group_id"`
	// GroupName is empty when the group row is gone, which cannot happen while the marker is set
	// (ON DELETE SET NULL clears it first) but is reported rather than assumed.
	GroupName    string `json:"group_name,omitempty"`
	Nodes        int    `json:"nodes"`
	TrashedNodes int    `json:"trashed_nodes"`
	Files        int    `json:"files"`
	LiveBytes    int64  `json:"live_bytes"`
	TrashedBytes int64  `json:"trashed_bytes"`
	// DirBytes is the accounted size of the directory rows, which is zero today and is reported
	// so a conversion cannot silently add a non-zero count to the space's usage.
	DirBytes int64 `json:"dir_bytes"`
	// Contributors is the usage split by the account that owns each node. A space whose bytes are
	// authored by several accounts is the case where "move the folder to a team namespace" changes
	// whose quota is charged, and the split is what makes that decision explicit.
	Contributors []SpaceContributor `json:"contributors"`
	// NestedRoots lists other marked roots INSIDE this subtree. Two marked roots in one tree is
	// the "nested/overlapping candidate" the design doc names: converting the outer one would
	// swallow the inner one's identity, and converting them independently needs an order.
	NestedRoots []uuid.UUID `json:"nested_roots,omitempty"`
	// InsideRoots lists marked roots this one lives inside. Together with NestedRoots it makes
	// every overlap appear from both sides, so a reviewer reading one candidate cannot miss one.
	InsideRoots  []uuid.UUID    `json:"inside_roots,omitempty"`
	Grants       []SpaceGrant   `json:"grants"`
	Shares       []SpaceShare   `json:"shares"`
	Locks        []SpaceLock    `json:"locks"`
	Versions     []SpaceVersion `json:"versions"`
	VersionBytes int64          `json:"version_bytes"`
	// Trashed lists the roots of trashed subtrees inside the space, so retention decisions have a
	// concrete list rather than a count.
	Trashed        []SpaceTrashedItem `json:"trashed,omitempty"`
	TrashTruncated bool               `json:"trash_truncated,omitempty"`
}

// SpaceContributor is one account's contribution to a space.
type SpaceContributor struct {
	UserID       uuid.UUID `json:"user_id"`
	Files        int       `json:"files"`
	LiveBytes    int64     `json:"live_bytes"`
	TrashedBytes int64     `json:"trashed_bytes"`
}

// SpaceGrant is one ACL entry that reaches the subtree.
type SpaceGrant struct {
	// FromNodeID is the node the grant is attached to: inside the subtree, or an ancestor.
	FromNodeID uuid.UUID  `json:"from_node_id"`
	UserID     *uuid.UUID `json:"user_id,omitempty"`
	GroupID    *uuid.UUID `json:"group_id,omitempty"`
	Perms      string     `json:"perms"`
	Inherit    bool       `json:"inherit"`
	// Scope is "subtree" for a direct grant and "above" for one inherited from an ancestor of the
	// root. The distinction is the migration question: an inherited grant lives outside the space,
	// so converting the space does not automatically carry it.
	Scope string `json:"scope"`
}

// SpaceShare is one share issued on a node inside the space.
//
// Token hashes and password hashes are deliberately absent. The manifest is copied between
// machines and pasted into review notes; it must not carry material that would let a dump-like
// artifact be replayed as working links.
type SpaceShare struct {
	ID       uuid.UUID `json:"id"`
	NodeID   uuid.UUID `json:"node_id"`
	IssuerID uuid.UUID `json:"issuer_id"`
	Kind     string    `json:"kind"`
	// IssuerBound is true when the share's owner is not the space's owner row. That is the case
	// the design doc calls "issuer-bound": the link's authority is an account that can be deleted
	// independently of the space, so its survival is a decision, not a default.
	IssuerBound bool       `json:"issuer_bound"`
	Permissions []string   `json:"permissions"`
	HasPassword bool       `json:"has_password"`
	DownloadCap *int       `json:"download_cap,omitempty"`
	Downloaded  int        `json:"downloaded"`
	UploadCap   *int       `json:"upload_cap,omitempty"`
	Uploaded    int        `json:"uploaded"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	Live        bool       `json:"live"`
}

// SpaceLock is one WebDAV lock on a node inside the space.
//
// The token is the secret that grants the lock, so it is omitted for the same reason share tokens
// are. The lock's existence, holder, depth and expiry are what a migration needs to know.
type SpaceLock struct {
	NodeID     uuid.UUID  `json:"node_id"`
	UserID     *uuid.UUID `json:"user_id,omitempty"`
	Depth      string     `json:"depth"`
	TimeoutSec int        `json:"timeout_sec"`
	ExpiresAt  time.Time  `json:"expires_at"`
	Live       bool       `json:"live"`
}

// SpaceVersion summarises one file's kept history.
type SpaceVersion struct {
	NodeID     uuid.UUID  `json:"node_id"`
	Count      int        `json:"count"`
	Bytes      int64      `json:"bytes"`
	LastAuthor *uuid.UUID `json:"last_author,omitempty"`
}

// SpaceTrashedItem is the root of a trashed subtree inside the space.
type SpaceTrashedItem struct {
	NodeID    uuid.UUID `json:"node_id"`
	Name      string    `json:"name"`
	Files     int       `json:"files"`
	Bytes     int64     `json:"bytes"`
	TrashedAt time.Time `json:"trashed_at"`
}

// SpaceManifestSource and check constants for the two backends, so a reader of the report can tell
// what isolation produced the numbers.
const (
	ManifestSnapshotRepeatableRead = "postgres: repeatable read, read only"
	ManifestSnapshotMemoryLock     = "memory: consistent copy under the store read lock"
)

// manifestRaw is the one consistent read both backends gather, after which the analysis is shared.
//
// Introducing this shape is what makes the two backends answer the same questions from the same
// code: the only difference between them is how the rows are read out of storage.
type manifestRaw struct {
	nodes    []manifestNode
	grants   []manifestGrant
	shares   []manifestShare
	locks    []manifestLock
	versions []manifestVersion
	groups   []manifestGroup
}

type manifestNode struct {
	ID           uuid.UUID
	ParentID     *uuid.UUID
	OwnerID      uuid.UUID
	OwnerGroupID *uuid.UUID
	Name         string
	Kind         Kind
	Size         int64
	TrashedAt    *time.Time
}

type manifestGrant struct {
	NodeID  uuid.UUID
	UserID  *uuid.UUID
	GroupID *uuid.UUID
	Perms   string
	Inherit bool
}

type manifestShare struct {
	ID            uuid.UUID
	NodeID        uuid.UUID
	OwnerID       uuid.UUID
	Kind          string
	Permissions   []string
	HasPassword   bool
	DownloadCap   *int
	DownloadCount int
	UploadCap     *int
	UploadCount   int
	ExpiresAt     *time.Time
	RevokedAt     *time.Time
}

type manifestLock struct {
	NodeID     uuid.UUID
	UserID     *uuid.UUID
	Depth      string
	TimeoutSec int
	ExpiresAt  time.Time
}

type manifestVersion struct {
	NodeID    uuid.UUID
	VersionNo int
	Size      int64
	CreatedBy *uuid.UUID
}

type manifestGroup struct {
	ID   uuid.UUID
	Name string
}

// manifestTrashListCap bounds how many trashed subtree roots one candidate lists. A deployment can
// hold thousands; the manifest's purpose is review, and a truncated list with a flag is more useful
// than a megabyte of ids nobody reads.
const manifestTrashListCap = 500

// analyseManifest turns raw rows into the report. It is pure: no storage, no clock except the
// timestamp the caller passes, which is why both backends can share it and the fixture cases can
// assert on it.
func analyseManifest(raw manifestRaw, source, snapshot string, fixture bool, now time.Time) SpacesManifestReport {
	report := SpacesManifestReport{
		GeneratedAt: now.UTC(),
		Source:      source,
		FixtureData: fixture,
		ReadOnly:    true,
		Snapshot:    snapshot,
		Candidates:  []SpaceCandidate{},
	}

	byID := make(map[uuid.UUID]manifestNode, len(raw.nodes))
	children := make(map[uuid.UUID][]uuid.UUID, len(raw.nodes))
	for _, n := range raw.nodes {
		byID[n.ID] = n
		if n.ParentID != nil {
			children[*n.ParentID] = append(children[*n.ParentID], n.ID)
		}
	}
	groupName := make(map[uuid.UUID]string, len(raw.groups))
	for _, g := range raw.groups {
		groupName[g.ID] = g.Name
	}

	grantsByNode := make(map[uuid.UUID][]manifestGrant, len(raw.grants))
	for _, g := range raw.grants {
		grantsByNode[g.NodeID] = append(grantsByNode[g.NodeID], g)
	}
	sharesByNode := make(map[uuid.UUID][]manifestShare, len(raw.shares))
	for _, s := range raw.shares {
		sharesByNode[s.NodeID] = append(sharesByNode[s.NodeID], s)
	}
	locksByNode := make(map[uuid.UUID][]manifestLock, len(raw.locks))
	for _, l := range raw.locks {
		locksByNode[l.NodeID] = append(locksByNode[l.NodeID], l)
	}
	versionsByNode := make(map[uuid.UUID][]manifestVersion, len(raw.versions))
	for _, v := range raw.versions {
		versionsByNode[v.NodeID] = append(versionsByNode[v.NodeID], v)
	}

	// The marked roots, in id order so two runs of the same data produce the same report.
	var roots []manifestNode
	for _, n := range raw.nodes {
		if n.OwnerGroupID != nil {
			roots = append(roots, n)
		}
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].ID.String() < roots[j].ID.String() })

	// Memberships are computed for every marked root first, so the "inside" relation is known by
	// the time a candidate reports its own nested set. Without it, an inner space would show the
	// outward relation and the outer one would not — an asymmetry a reviewer could read as "no
	// overlap".
	inSubtreeOf := map[uuid.UUID]map[uuid.UUID]bool{} // root -> node ids in its subtree (incl. self)
	for _, root := range roots {
		seen := map[uuid.UUID]bool{root.ID: true}
		inSubtreeOf[root.ID] = seen
		frontier := []uuid.UUID{root.ID}
		for depth := 0; len(frontier) > 0 && depth < 4096; depth++ {
			var next []uuid.UUID
			for _, parent := range frontier {
				for _, child := range children[parent] {
					if seen[child] {
						continue
					}
					seen[child] = true
					next = append(next, child)
				}
			}
			frontier = next
		}
	}

	nowUTC := now.UTC()
	for _, root := range roots {
		cand := SpaceCandidate{
			RootID:       root.ID,
			RootName:     root.Name,
			OwnerID:      root.OwnerID,
			OwnerGroupID: *root.OwnerGroupID,
			GroupName:    groupName[*root.OwnerGroupID],
			Grants:       []SpaceGrant{},
			Shares:       []SpaceShare{},
			Locks:        []SpaceLock{},
			Versions:     []SpaceVersion{},
			RootState:    "live",
		}
		if root.TrashedAt != nil {
			cand.RootState = "trashed"
		}

		contributors := map[uuid.UUID]*SpaceContributor{}
		inside := inSubtreeOf[root.ID]

		for nodeID := range inside {
			n := byID[nodeID]
			cand.Nodes++
			if n.TrashedAt != nil {
				cand.TrashedNodes++
			}
			switch n.Kind {
			case KindFile:
				cand.Files++
				contrib := contributors[n.OwnerID]
				if contrib == nil {
					contrib = &SpaceContributor{UserID: n.OwnerID}
					contributors[n.OwnerID] = contrib
				}
				if n.TrashedAt != nil {
					cand.TrashedBytes += n.Size
					contrib.TrashedBytes += n.Size
				} else {
					cand.LiveBytes += n.Size
					contrib.LiveBytes += n.Size
					contrib.Files++
				}
			case KindDir:
				// Directory rows carry size 0 today. Reported separately so a deployment where they
				// do not is visible rather than folded into the space's usage.
				cand.DirBytes += n.Size
			}

			// A marked root inside this subtree is a nested candidate. The root's own id is not one.
			if nodeID != root.ID && n.OwnerGroupID != nil {
				cand.NestedRoots = append(cand.NestedRoots, n.ID)
			}

			for _, g := range grantsByNode[nodeID] {
				cand.Grants = append(cand.Grants, manifestSpaceGrant(g, "subtree"))
			}
			for _, s := range sharesByNode[nodeID] {
				cand.Shares = append(cand.Shares, SpaceShare{
					ID: s.ID, NodeID: s.NodeID, IssuerID: s.OwnerID, Kind: s.Kind,
					// The comparison is against the space's OWNER row: an issuer who is not that
					// account holds the link's authority independently of the space.
					IssuerBound: s.OwnerID != root.OwnerID,
					Permissions: append([]string(nil), s.Permissions...),
					HasPassword: s.HasPassword,
					DownloadCap: s.DownloadCap, Downloaded: s.DownloadCount,
					UploadCap: s.UploadCap, Uploaded: s.UploadCount,
					ExpiresAt: s.ExpiresAt, RevokedAt: s.RevokedAt,
					Live: s.RevokedAt == nil && (s.ExpiresAt == nil || s.ExpiresAt.After(nowUTC)),
				})
			}
			for _, l := range locksByNode[nodeID] {
				cand.Locks = append(cand.Locks, SpaceLock{
					NodeID: l.NodeID, UserID: l.UserID, Depth: l.Depth,
					TimeoutSec: l.TimeoutSec, ExpiresAt: l.ExpiresAt,
					Live: l.ExpiresAt.After(nowUTC),
				})
			}
			if vs := versionsByNode[nodeID]; len(vs) > 0 {
				var (
					bytes  int64
					lastBy *uuid.UUID
					lastNo = -1
				)
				for _, v := range vs {
					bytes += v.Size
					if v.VersionNo > lastNo {
						lastNo = v.VersionNo
						lastBy = v.CreatedBy
					}
				}
				cand.Versions = append(cand.Versions, SpaceVersion{
					NodeID: nodeID, Count: len(vs), Bytes: bytes, LastAuthor: lastBy,
				})
				cand.VersionBytes += bytes
			}

			// Trashed items are listed by their SUBTREE ROOTS: a trashed child whose parent is
			// also trashed is part of that item, not a separate decision.
			if n.TrashedAt != nil && (n.ParentID == nil || byID[*n.ParentID].TrashedAt == nil) &&
				nodeID != root.ID {
				item := SpaceTrashedItem{
					NodeID: nodeID, Name: n.Name, TrashedAt: *n.TrashedAt,
				}
				if len(cand.Trashed) < manifestTrashListCap {
					item.Files, item.Bytes = subtreeTotals(byID, children, nodeID)
					cand.Trashed = append(cand.Trashed, item)
				} else {
					cand.TrashTruncated = true
				}
			}
		}

		// Grants inherited from ABOVE the root. They live outside the space, which is exactly why
		// they are listed separately: converting the space does not carry them, and a conversion
		// that assumed it did would silently drop access.
		if root.ParentID != nil {
			for ancestor, depth := *root.ParentID, 0; depth < 4096; depth++ {
				anc, ok := byID[ancestor]
				if !ok {
					break
				}
				for _, g := range grantsByNode[anc.ID] {
					if g.Inherit {
						cand.Grants = append(cand.Grants, manifestSpaceGrant(g, "above"))
					}
				}
				if anc.ParentID == nil {
					break
				}
				ancestor = *anc.ParentID
			}
		}

		for _, other := range roots {
			if other.ID == root.ID {
				continue
			}
			if inSubtreeOf[other.ID][root.ID] {
				cand.InsideRoots = append(cand.InsideRoots, other.ID)
			}
		}

		for _, c := range contributors {
			cand.Contributors = append(cand.Contributors, *c)
		}
		sort.Slice(cand.Contributors, func(i, j int) bool {
			return cand.Contributors[i].UserID.String() < cand.Contributors[j].UserID.String()
		})
		sort.Slice(cand.NestedRoots, func(i, j int) bool {
			return cand.NestedRoots[i].String() < cand.NestedRoots[j].String()
		})
		sort.Slice(cand.InsideRoots, func(i, j int) bool {
			return cand.InsideRoots[i].String() < cand.InsideRoots[j].String()
		})
		sortGrants(cand.Grants)
		sort.Slice(cand.Shares, func(i, j int) bool {
			if cand.Shares[i].NodeID != cand.Shares[j].NodeID {
				return cand.Shares[i].NodeID.String() < cand.Shares[j].NodeID.String()
			}
			return cand.Shares[i].ID.String() < cand.Shares[j].ID.String()
		})
		sort.Slice(cand.Locks, func(i, j int) bool {
			return cand.Locks[i].NodeID.String() < cand.Locks[j].NodeID.String()
		})
		sort.Slice(cand.Versions, func(i, j int) bool {
			return cand.Versions[i].NodeID.String() < cand.Versions[j].NodeID.String()
		})
		sort.Slice(cand.Trashed, func(i, j int) bool {
			return cand.Trashed[i].NodeID.String() < cand.Trashed[j].NodeID.String()
		})

		report.Candidates = append(report.Candidates, cand)
		report.Totals.Candidates++
		report.Totals.LiveBytes += cand.LiveBytes
		report.Totals.TrashedBytes += cand.TrashedBytes
		if cand.RootState == "trashed" {
			report.Totals.TrashedRoots++
		}
		if len(cand.NestedRoots) > 0 || len(cand.InsideRoots) > 0 {
			report.Totals.Overlapping++
		}
	}

	report.Notes = []string{
		"The marker inventoried here is nodes.owner_group_id. A space whose group was deleted no " +
			"longer carries it (ON DELETE SET NULL), so this manifest cannot list those rows; they " +
			"must be resolved from operator knowledge before a conversion is planned.",
		"Token hashes, password hashes and lock tokens are deliberately omitted: the manifest is " +
			"copied between machines and must not be replayable.",
		"This command never writes. The PostgreSQL reader holds a REPEATABLE READ READ ONLY " +
			"transaction, and the in-memory reader copies under the store's read lock.",
	}
	if fixture {
		report.Notes = append(report.Notes,
			"SOURCE IS THE IN-MEMORY BACKEND: these findings describe process-local fixtures, "+
				"not a deployment. Run the same command against DATABASE_URL to inventory real data.")
	}
	return report
}

// manifestSpaceGrant projects one raw grant.
func manifestSpaceGrant(g manifestGrant, scope string) SpaceGrant {
	return SpaceGrant{
		FromNodeID: g.NodeID, UserID: g.UserID, GroupID: g.GroupID,
		Perms: g.Perms, Inherit: g.Inherit, Scope: scope,
	}
}

// sortGrants orders grants deterministically: subtree before above, then by node, subject and
// permission string. A report whose ordering depended on map iteration would differ between two
// runs of the same data, and a reviewer comparing them would see a change that is not one.
func sortGrants(grants []SpaceGrant) {
	sort.Slice(grants, func(i, j int) bool {
		a, b := grants[i], grants[j]
		if a.Scope != b.Scope {
			return a.Scope == "subtree"
		}
		if a.FromNodeID != b.FromNodeID {
			return a.FromNodeID.String() < b.FromNodeID.String()
		}
		as, bs := a.UserID, b.UserID
		switch {
		case as != nil && bs != nil && *as != *bs:
			return as.String() < bs.String()
		case (as != nil) != (bs != nil):
			return as != nil
		}
		ag, bg := a.GroupID, b.GroupID
		switch {
		case ag != nil && bg != nil && *ag != *bg:
			return ag.String() < bg.String()
		case (ag != nil) != (bg != nil):
			return ag != nil
		}
		return a.Perms < b.Perms
	})
}

// subtreeTotals counts the files and bytes below (and including) id.
func subtreeTotals(byID map[uuid.UUID]manifestNode,
	children map[uuid.UUID][]uuid.UUID, id uuid.UUID) (files int, bytes int64) {

	seen := map[uuid.UUID]bool{id: true}
	frontier := []uuid.UUID{id}
	for depth := 0; len(frontier) > 0 && depth < 4096; depth++ {
		var next []uuid.UUID
		for _, parent := range frontier {
			for _, child := range children[parent] {
				if seen[child] {
					continue
				}
				seen[child] = true
				next = append(next, child)
			}
		}
		frontier = next
	}
	for nodeID := range seen {
		n := byID[nodeID]
		if n.Kind != KindFile {
			continue
		}
		files++
		bytes += n.Size
	}
	return files, bytes
}
