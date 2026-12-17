package store

// The Team Spaces adoption manifest, in-memory reader (ADR-0019).
//
// The memory backend has no snapshot machinery and no isolation levels. What it does have is a
// read lock that a transaction's commit takes exclusively, so copying the rows under RLock gives
// the same property the PostgreSQL reader gets from REPEATABLE READ: every row in the report
// describes one moment. The copy is what makes that true — analysing while holding RLock would
// hold the lock for the length of the analysis and would still be correct, but this keeps the lock
// window to the copy itself.
//
// The report says `FixtureData: true`, and that is the honest classification: this backend holds
// process-local state, so its findings describe whatever a test or a development server put in it
// and never a deployment.

import (
	"context"
	"strings"
)

var _ ManifestSource = (*Memory)(nil)

// SpacesManifest inventories the creator-bound spaces in this store. Read-only.
func (m *Memory) SpacesManifest(ctx context.Context) (SpacesManifestReport, error) {
	m.mu.RLock()
	raw := m.manifestRowsLocked()
	now := m.now()
	m.mu.RUnlock()

	return analyseManifest(raw, "memory", ManifestSnapshotMemoryLock, true, now), nil
}

// manifestRowsLocked copies the rows the analysis needs. The caller holds mu.
func (m *Memory) manifestRowsLocked() manifestRaw {
	var raw manifestRaw

	raw.nodes = make([]manifestNode, 0, len(m.nodes))
	for _, rec := range m.nodes {
		n := rec.node
		raw.nodes = append(raw.nodes, manifestNode{
			ID: n.ID, ParentID: n.ParentID, OwnerID: n.OwnerID, OwnerGroupID: n.OwnerGroupID,
			Name: n.Name, Kind: n.Kind, Size: n.Size, TrashedAt: n.TrashedAt,
		})
		for _, v := range rec.versions {
			raw.versions = append(raw.versions, manifestVersion{
				NodeID: n.ID, VersionNo: v.VersionNo, Size: v.Size, CreatedBy: v.CreatedBy,
			})
		}
	}

	for nodeID, entries := range m.acl {
		for _, e := range entries {
			raw.grants = append(raw.grants, manifestGrant{
				NodeID: nodeID, UserID: e.UserID, GroupID: e.GroupID,
				// The stored name list rather than a bitmap: it is the vocabulary an operator
				// reads in the table, so both backends report a grant the same way.
				Perms: strings.Join(EncodePerms(e.Perms), ","), Inherit: e.Inherit,
			})
		}
	}
	for _, s := range m.shares {
		raw.shares = append(raw.shares, manifestShare{
			ID: s.ID, NodeID: s.NodeID, OwnerID: s.OwnerID, Kind: string(s.Kind),
			Permissions: append([]string(nil), s.Permissions...),
			HasPassword: len(s.PasswordHash) > 0,
			DownloadCap: s.MaxDownloads, DownloadCount: s.DownloadCount,
			UploadCap: s.MaxUploads, UploadCount: s.UploadCount,
			ExpiresAt: s.ExpiresAt, RevokedAt: s.RevokedAt,
		})
	}
	for _, l := range m.locks {
		raw.locks = append(raw.locks, manifestLock{
			NodeID: l.NodeID, UserID: l.UserID, Depth: l.Depth,
			TimeoutSec: l.TimeoutSec, ExpiresAt: l.ExpiresAt,
		})
	}
	for _, g := range m.groups {
		raw.groups = append(raw.groups, manifestGroup{ID: g.ID, Name: g.Name})
	}
	return raw
}
