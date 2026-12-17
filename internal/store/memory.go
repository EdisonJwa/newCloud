package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/EdisonJwa/newCloud/internal/consistency"
)

// Memory is an in-memory Store used by tests and by the pre-database wiring.
//
// It models the same invariants PostgreSQL enforces, so a bug found here is a
// bug that would also happen in production:
//
//   - a name is unique among live siblings (the partial unique index)
//   - a file must have content, a directory must not
//   - a directory cannot be moved into its own subtree
//   - quota is enforced before the write is committed
//   - every mutation emits an audit entry in the same "transaction"
//
// It is NOT a cache: each Memory instance is the only copy of its data, which is
// exactly why it must not be shared between processes.
type Memory struct {
	// ops is the operation journal, keyed by operation id.
	ops map[uuid.UUID]Op
	// mu guards the committed state; txMu orders transactions so two of them
	// cannot publish conflicting copies.
	mu   sync.RWMutex
	txMu sync.Mutex
	// txLockTimeout overrides txLockTimeout for tests; zero uses the package value.
	txLockTimeout time.Duration
	nodes         map[uuid.UUID]*memNode
	children      map[uuid.UUID]map[string]uuid.UUID // parent -> lower(name) -> child
	roots         map[uuid.UUID]uuid.UUID
	trashSeq      []uuid.UUID
	// settings holds runtime overrides; empty means every key is at its configured default.
	settings map[string]json.RawMessage
	// trashBytes is bytes held by trashed nodes, per owner. §4.3 separates the logical quota
	// (current visible content) from RETAINED usage (trash, history), so a user who empties their
	// bin is not still told they are full.
	trashBytes map[uuid.UUID]int64

	audit []AuditEntry
	// auditTimes runs parallel to audit. The write-side entry has no timestamp by
	// design (the SQL column defaults to now()), so the memory store stamps on append.
	auditTimes   []time.Time
	jobs         []queuedJob
	nextJobID    int64
	usage        map[uuid.UUID]int64
	quota        map[uuid.UUID]int64
	users        map[uuid.UUID]*User
	sessions     map[string]*memSession
	appPasswords map[uuid.UUID]*AppPassword
	locks        map[uuid.UUID]*Lock
	deadProps    map[uuid.UUID]map[[2]string]string
	shares       map[uuid.UUID]*Share
	blobIDs      map[[32]byte]uuid.UUID
	// scans holds content-security verdicts keyed by SHA-256, the durable analogue of
	// content_scans. Keyed by content rather than node for the reasons in scan.go.
	scans map[[32]byte]ScanRecord
	// auditFault makes audit writes fail, so tests can exercise the T-16 fail-closed policy.
	auditFault            error
	recipients            map[[2]string]*ShareRecipient
	downloads             map[string]*DownloadSession
	acl                   map[uuid.UUID][]ACLEntry
	groups                []Group
	groupMembers          []GroupMember
	otpAttempts           []OTPAttempt
	shareUploadEvents     []memShareUploadEvent
	sharePasswordAttempts []memPasswordAttempt
	// mounts is the external-mount table (ADR-0014), keyed by mount id; mountByNode is
	// the unique index on node_id, so both lookups the request path makes are O(1).
	mounts      map[uuid.UUID]*Mount
	mountByNode map[uuid.UUID]uuid.UUID
	// loginFlows holds pending Nextcloud login-flow-v2 authorisations (ADR-0015), keyed
	// by id. They are short-lived rows, deleted by the poll that consumes them.
	loginFlows map[uuid.UUID]*memLoginFlow
	// The social substrate (core-scope §4, §5, §6). All four are keyed by NODE ID where they name
	// a node, never by path, so a rename cannot move a star or a discussion onto another file.
	//
	// favorites is keyed by (user, node) because a favorite is per USER: two people sharing a
	// folder star independently, which a node flag could not express.
	favorites map[[2]uuid.UUID]time.Time
	// tags holds both system tags (OwnerID nil) and per-account tags.
	tags []*Tag
	// nodeTags is keyed by (node, tag) — the primary key of the SQL table.
	nodeTags map[[2]uuid.UUID]memNodeTag
	// comments is the discussion table. Soft-deleted rows stay: the thread has to remain readable,
	// and "a comment was deleted" is a moderation fact worth keeping.
	comments []*Comment
	// notifications is the in-app inbox (M4). Appended only, except mark-read — which is why the
	// snapshot clones each row: a transaction that rolls back must not dismiss somebody's bell.
	notifications []*Notification
	// nextCommentSeq is the in-memory equivalent of the comments.seq identity column.
	//
	// It is a counter rather than a timestamp for a reason measured on this platform: two
	// consecutive time.Now() calls return the SAME value, so several comments posted in a row would
	// share created_at and the "oldest first" ordering would fall back to a random UUID — putting a
	// reply above the message it answers.
	nextCommentSeq int64
	nextVersion    int
	// broken simulates an unreachable backend, for tests of failure handling.
	broken *brokenFlag
	now    func() time.Time
	// clockOffset lets a test move time forward without sleeping. Nil means "use the
	// real clock".
	clockOffset *offsetFlag
	// ADR-0013 Phase 1 foundations. They are separate from the snapshot fields above:
	// no handler uses them yet, and the Phase 1 tests pin their contract before the
	// Phase 1R migration starts.
	journal   *consistency.MemoryJournal
	revisions map[uuid.UUID]consistency.Revision
	stagedBy  map[uuid.UUID]*uuid.UUID
	// Team Spaces (ADR-0019): the registry and its prototype directory topology.
	//
	// namespaceDirs is keyed by (namespace, id) rather than by id alone, because that pair IS the
	// identity in the schema's primary key. Keying on id would let this backend accept two rows
	// that PostgreSQL refuses, which is the divergence the shared suite exists to catch.
	namespaces    map[uuid.UUID]*Namespace
	namespaceDirs map[[2]uuid.UUID]*NamespaceDir
}

var _ Store = (*Memory)(nil)

// memSession adds revocation to the exported Session record.
type memSession struct {
	Session
	RevokedAt *time.Time
}

type memNode struct {
	node Node
	blob [32]byte
	// versions keeps historical content addresses; only the count matters for
	// the in-memory model.
	versions []Version
}

// memLoginFlow adds the two token digests to the exported row. They are lookup keys,
// never data the caller reads.
type memLoginFlow struct {
	flow      LoginFlow
	pollHash  [32]byte
	loginHash [32]byte
}

// NewMemory returns an empty metadata store.
func NewMemory() *Memory {
	m := &Memory{
		nodes:                 map[uuid.UUID]*memNode{},
		children:              map[uuid.UUID]map[string]uuid.UUID{},
		roots:                 map[uuid.UUID]uuid.UUID{},
		usage:                 map[uuid.UUID]int64{},
		quota:                 map[uuid.UUID]int64{},
		trashBytes:            map[uuid.UUID]int64{},
		users:                 map[uuid.UUID]*User{},
		sessions:              map[string]*memSession{},
		appPasswords:          map[uuid.UUID]*AppPassword{},
		locks:                 map[uuid.UUID]*Lock{},
		deadProps:             map[uuid.UUID]map[[2]string]string{},
		shares:                map[uuid.UUID]*Share{},
		blobIDs:               map[[32]byte]uuid.UUID{},
		scans:                 map[[32]byte]ScanRecord{},
		recipients:            map[[2]string]*ShareRecipient{},
		downloads:             map[string]*DownloadSession{},
		acl:                   map[uuid.UUID][]ACLEntry{},
		groups:                nil,
		groupMembers:          nil,
		otpAttempts:           nil,
		shareUploadEvents:     nil,
		sharePasswordAttempts: nil,
		mounts:                map[uuid.UUID]*Mount{},
		mountByNode:           map[uuid.UUID]uuid.UUID{},
		loginFlows:            map[uuid.UUID]*memLoginFlow{},
		favorites:             map[[2]uuid.UUID]time.Time{},
		nodeTags:              map[[2]uuid.UUID]memNodeTag{},
		now:                   time.Now,
		journal:               consistency.NewMemoryJournal(),
		revisions:             make(map[uuid.UUID]consistency.Revision),
		stagedBy:              make(map[uuid.UUID]*uuid.UUID),
		namespaces:            map[uuid.UUID]*Namespace{},
		namespaceDirs:         map[[2]uuid.UUID]*NamespaceDir{},
	}
	// Route every timestamp through the offset-aware clock, so a test can advance time
	// and have job scheduling, lease expiry and retention all move together.
	m.applyClock()
	return m
}

func lower(s string) string { return strings.ToLower(s) }

// txDepthKey marks a context that is already inside a transaction.
type txDepthKey struct{}

// txMemKey carries the active transaction so store-level methods that must write through the
// snapshot can find it.
//
// Some methods take a bare "no Tx argument" signature (BlobIDFor, for historical reasons) and are
// called from inside a WithTx callback. Without this they write to the store instead of the
// snapshot, and the snapshot then overwrites them on commit — which silently disabled blob
// deduplication. Carrying the tx explicitly is what lets those methods see the right target
// without changing their signatures at every call site.
type txMemKey struct{}

// WithTx executes fn against a private copy of the data and publishes it on
// success.
//
// Why a copy rather than locking around the callback: the callback is arbitrary
// user code and almost always calls back into the store (Resolve, Node, ??. A
// sync.Mutex is not reentrant, so holding the write lock across the callback
// deadlocks the moment a transaction reads anything through a public method ??// which the DAV handlers do constantly.
//
// The copy is cheap in the only place this implementation runs (tests and the
// pre-database wiring), and PostgreSQL gets real transactions. What matters is
// that commit is atomic: a reader sees either none of a transaction or all of it.
func (m *Memory) WithTx(ctx context.Context, fn func(ctx context.Context, tx Tx) error) error {
	if m.isBroken() {
		return ErrUnavailable
	}
	// Re-entry guard. A transaction callback that calls another Store method
	// (Resolve, Root, Usage) would otherwise start a nested transaction and
	// deadlock on txMu. PostgreSQL has no nested transactions either, so refusing
	// loudly keeps the two implementations honest instead of letting the in-memory
	// one tolerate code that would fail in production.
	if in, ok := ctx.Value(txDepthKey{}).(bool); ok && in {
		return ErrNestedTx
	}
	ctx = context.WithValue(ctx, txDepthKey{}, true)
	ctx = context.WithValue(ctx, txMemKey{}, (*memTx)(nil)) // replaced below once tx exists

	// Serialise transactions. The mutex IS held across fn — this comment used to claim it was
	// released first, and it never was. The private snapshot is what isolates concurrent callers;
	// the mutex only orders the swap, which means a second transaction cannot start until the
	// first finishes.
	//
	// That makes a nested WithTx a deadlock rather than an error whenever the nested call does not
	// carry the transaction context: the re-entry guard above cannot see it, so it blocks on this
	// mutex forever. Two hours were spent watching a test suite hang for exactly that, so the wait
	// is now bounded and the failure is named.
	if err := m.lockTx(ctx); err != nil {
		return err
	}
	defer m.txMu.Unlock()

	m.mu.RLock()
	work := m.snapshot()
	m.mu.RUnlock()

	tx := &memTx{m: work}
	ctx = context.WithValue(ctx, txMemKey{}, tx)
	if err := fn(ctx, tx); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	// Preserve counters that are not part of the snapshot (nothing today, but
	// this is where a monotonic sequence would be carried over).
	m.nodes = work.nodes
	m.children = work.children
	m.roots = work.roots
	m.usage = work.usage
	m.quota = work.quota
	m.trashBytes = work.trashBytes
	m.users = work.users
	m.sessions = work.sessions
	m.appPasswords = work.appPasswords
	m.locks = work.locks
	m.mounts = work.mounts
	m.mountByNode = work.mountByNode
	m.loginFlows = work.loginFlows
	m.deadProps = work.deadProps
	m.shares = work.shares
	m.blobIDs = work.blobIDs
	m.scans = work.scans
	m.recipients = work.recipients
	m.downloads = work.downloads
	m.acl = work.acl
	m.groups = work.groups
	m.ops = work.ops
	// The social substrate travels with the commit for the same reason every other map does: a
	// field added to snapshot() and forgotten here is written into a workspace that is thrown away,
	// and the write reports success while changing nothing.
	m.favorites = work.favorites
	m.tags = work.tags
	m.nodeTags = work.nodeTags
	m.comments = work.comments
	m.nextCommentSeq = work.nextCommentSeq
	m.notifications = work.notifications
	m.groupMembers = work.groupMembers
	m.otpAttempts = work.otpAttempts
	m.shareUploadEvents = work.shareUploadEvents
	m.sharePasswordAttempts = work.sharePasswordAttempts
	m.audit = work.audit
	// The timestamps travel with the entries. Copying one without the other is how the
	// indexes drift out of step, and an index out of range during an audit export is a
	// 500 on the one screen an operator reaches for when something has gone wrong.
	m.auditTimes = work.auditTimes
	m.jobs = work.jobs
	// The publish step has its own list, parallel to snapshot(). A field added to one and not the
	// other is written into the snapshot and dropped at commit — which is exactly what happened
	// here until the conformance suite failed on the memory backend and not on PostgreSQL.
	m.settings = work.settings
	m.nextVersion = work.nextVersion
	m.journal = work.journal
	// The namespace registry and its topology travel too, for the same reason every map above
	// does: a field cloned in snapshot() and not published here is written into a workspace that
	// is thrown away, so the create reports success and then cannot be read back — the exact
	// defect the two "clone but never copy" bugs in this file produced.
	m.namespaces = work.namespaces
	m.namespaceDirs = work.namespaceDirs
	return nil
}

// cloneComment copies a comment record, including the pointer fields a shallow copy would leave
// aliased to the committed row.
func cloneComment(c *Comment) *Comment {
	cp := *c
	if c.ParentID != nil {
		parent := *c.ParentID
		cp.ParentID = &parent
	}
	if c.EditedAt != nil {
		at := *c.EditedAt
		cp.EditedAt = &at
	}
	if c.DeletedAt != nil {
		at := *c.DeletedAt
		cp.DeletedAt = &at
	}
	if c.DeletedBy != nil {
		by := *c.DeletedBy
		cp.DeletedBy = &by
	}
	return &cp
}

// cloneTrashBytes copies the retained-usage counter.
//
// make(map, len(src)) would size the map and copy NOTHING — it looks like a copy and is an empty
// map, so the next transaction's snapshot would wipe every counter at commit. This is the second time
// that exact mistake appeared in this struct (settings, then trashBytes); both were caught by the
// shared suite failing on the memory backend while PostgreSQL passed.
func cloneTrashBytes(src map[uuid.UUID]int64) map[uuid.UUID]int64 {
	if len(src) == 0 {
		return map[uuid.UUID]int64{}
	}
	out := make(map[uuid.UUID]int64, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// cloneSettings copies the override map.
//
// make(map, len(m.settings)) would size the map and copy NOTHING, which looks like a copy and is an
// empty map: the next transaction's snapshot then wipes every override at commit. That exact bug
// shipped for ten minutes and the conformance suite caught it on the memory backend while PostgreSQL
// passed, which is the whole reason both backends run the same suite.
func cloneSettings(src map[string]json.RawMessage) map[string]json.RawMessage {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage, len(src))
	for k, v := range src {
		out[k] = append(json.RawMessage(nil), v...)
	}
	return out
}

// snapshot returns a deep copy suitable for a transaction's private workspace.
// Every mutating map is duplicated; the immutable scalars are copied by value.
func (m *Memory) snapshot() *Memory {
	work := &Memory{
		nodes:    make(map[uuid.UUID]*memNode, len(m.nodes)),
		children: make(map[uuid.UUID]map[string]uuid.UUID, len(m.children)),
		roots:    make(map[uuid.UUID]uuid.UUID, len(m.roots)),
		usage:    make(map[uuid.UUID]int64, len(m.usage)),
		quota:    make(map[uuid.UUID]int64, len(m.quota)),
		journal:  m.journal.Clone(),
		// Every map field must be listed here or a transaction writes into a snapshot that is
		// discarded at commit. Adding a field to the struct and forgetting this function loses the
		// write silently — the conformance suite catches it because both backends must round-trip.
		settings:     cloneSettings(m.settings),
		trashBytes:   cloneTrashBytes(m.trashBytes),
		users:        make(map[uuid.UUID]*User, len(m.users)),
		sessions:     make(map[string]*memSession, len(m.sessions)),
		appPasswords: make(map[uuid.UUID]*AppPassword, len(m.appPasswords)),
		locks:        make(map[uuid.UUID]*Lock, len(m.locks)),
		deadProps:    make(map[uuid.UUID]map[[2]string]string, len(m.deadProps)),
		shares:       make(map[uuid.UUID]*Share, len(m.shares)),
		blobIDs:      make(map[[32]byte]uuid.UUID, len(m.blobIDs)),
		scans:        make(map[[32]byte]ScanRecord, len(m.scans)),
		// The audit fault is configuration, not data: it must survive the snapshot or a
		// transaction would silently succeed while the store reports itself healthy.
		auditFault:            m.auditFault,
		recipients:            make(map[[2]string]*ShareRecipient, len(m.recipients)),
		downloads:             make(map[string]*DownloadSession, len(m.downloads)),
		acl:                   make(map[uuid.UUID][]ACLEntry, len(m.acl)),
		groups:                append([]Group(nil), m.groups...),
		groupMembers:          append([]GroupMember(nil), m.groupMembers...),
		otpAttempts:           append([]OTPAttempt(nil), m.otpAttempts...),
		shareUploadEvents:     append([]memShareUploadEvent(nil), m.shareUploadEvents...),
		sharePasswordAttempts: append([]memPasswordAttempt(nil), m.sharePasswordAttempts...),
		audit:                 append([]AuditEntry(nil), m.audit...),
		auditTimes:            append([]time.Time(nil), m.auditTimes...),
		jobs:                  append([]queuedJob(nil), m.jobs...),
		nextVersion:           m.nextVersion,
		ops:                   make(map[uuid.UUID]Op, len(m.ops)),
		mounts:                make(map[uuid.UUID]*Mount, len(m.mounts)),
		mountByNode:           make(map[uuid.UUID]uuid.UUID, len(m.mountByNode)),
		loginFlows:            make(map[uuid.UUID]*memLoginFlow, len(m.loginFlows)),
		favorites:             make(map[[2]uuid.UUID]time.Time, len(m.favorites)),
		nodeTags:              make(map[[2]uuid.UUID]memNodeTag, len(m.nodeTags)),
		nextCommentSeq:        m.nextCommentSeq,
		now:                   m.now,
		namespaces:            make(map[uuid.UUID]*Namespace, len(m.namespaces)),
		namespaceDirs:         make(map[[2]uuid.UUID]*NamespaceDir, len(m.namespaceDirs)),
	}
	for k, v := range m.favorites {
		work.favorites[k] = v
	}
	for k, v := range m.nodeTags {
		work.nodeTags[k] = v
	}
	for k, v := range m.scans {
		work.scans[k] = v
	}
	// Tags and comments are cloned, not shared: a rename mutates the tag record and a soft delete
	// mutates the comment, and a transaction that rolls back must not have changed the committed
	// row.
	for _, t := range m.tags {
		cp := *t
		if t.OwnerID != nil {
			owner := *t.OwnerID
			cp.OwnerID = &owner
		}
		work.tags = append(work.tags, &cp)
	}
	for _, c := range m.comments {
		work.comments = append(work.comments, cloneComment(c))
	}
	// Notifications are cloned for the same reason comments are: mark-read mutates the row.
	for _, n := range m.notifications {
		cp := *n
		if n.ReadAt != nil {
			r := *n.ReadAt
			cp.ReadAt = &r
		}
		work.notifications = append(work.notifications, &cp)
	}
	for k, v := range m.mounts {
		work.mounts[k] = v
	}
	for k, v := range m.mountByNode {
		work.mountByNode[k] = v
	}
	// Login flows are cloned, not shared: the approval mutates the record, and a
	// transaction that rolls back must not have changed the committed row.
	for k, v := range m.loginFlows {
		cp := *v
		work.loginFlows[k] = &cp
	}
	for k, v := range m.ops {
		work.ops[k] = v
	}
	for k, v := range m.nodes {
		cp := *v
		cp.versions = append([]Version(nil), v.versions...)
		work.nodes[k] = &cp
	}
	for k, v := range m.children {
		cp := make(map[string]uuid.UUID, len(v))
		for nk, nv := range v {
			cp[nk] = nv
		}
		work.children[k] = cp
	}
	for k, v := range m.roots {
		work.roots[k] = v
	}
	// The dedup index has to travel with the snapshot.
	//
	// Everything else in this function copies its map by hand; blobIDs was declared in the clone
	// but never filled, so every transaction began with an empty index and commit replaced the
	// real one with it. The visible bug: two files with identical content received different blob
	// ids, so the blob layout silently stopped deduplicating and every upload consumed full size.
	// It only shows up across transactions — within one, the map works.
	for k, v := range m.blobIDs {
		work.blobIDs[k] = v
	}
	for k, v := range m.usage {
		work.usage[k] = v
	}
	for k, v := range m.quota {
		work.quota[k] = v
	}
	for k, v := range m.users {
		cp := *v
		work.users[k] = &cp
	}
	for k, v := range m.sessions {
		cp := *v
		work.sessions[k] = &cp
	}
	for k, v := range m.appPasswords {
		cp := *v
		cp.TokenHash = append([]byte(nil), v.TokenHash...)
		work.appPasswords[k] = &cp
	}
	for k, v := range m.locks {
		cp := *v
		work.locks[k] = &cp
	}
	for k, v := range m.deadProps {
		cp := make(map[[2]string]string, len(v))
		for nk, nv := range v {
			cp[nk] = nv
		}
		work.deadProps[k] = cp
	}
	for k, v := range m.shares {
		cp := *v
		cp.TokenHash = append([]byte(nil), v.TokenHash...)
		cp.PasswordHash = append([]byte(nil), v.PasswordHash...)
		work.shares[k] = &cp
	}
	for k, v := range m.recipients {
		cp := *v
		work.recipients[k] = &cp
	}
	for k, v := range m.downloads {
		cp := *v
		cp.GrantHash = append([]byte(nil), v.GrantHash...)
		work.downloads[k] = &cp
	}
	for k, v := range m.acl {
		work.acl[k] = append([]ACLEntry(nil), v...)
	}
	// The namespaces are cloned rather than shared. SetNamespaceState mutates the stored row and
	// TrashNamespaceDir mutates its timestamp, so a transaction that rolls back must not have
	// changed what the committed row says — the same reason login flows and notifications are
	// cloned above.
	for k, v := range m.namespaces {
		cp := *v
		if v.PersonalAccountID != nil {
			acct := *v.PersonalAccountID
			cp.PersonalAccountID = &acct
		}
		work.namespaces[k] = &cp
	}
	for k, v := range m.namespaceDirs {
		cp := *v
		if v.ParentID != nil {
			parent := *v.ParentID
			cp.ParentID = &parent
		}
		if v.TrashedAt != nil {
			at := *v.TrashedAt
			cp.TrashedAt = &at
		}
		work.namespaceDirs[k] = &cp
	}
	return work
}

type memTx struct {
	// m is this transaction's private workspace, published by WithTx on success.
	m *Memory
}

var _ Tx = (*memTx)(nil)

func (t *memTx) Node(ctx context.Context, id uuid.UUID) (Node, error) {
	rec, ok := t.m.nodes[id]
	if !ok || rec.node.TrashedAt != nil {
		return Node{}, ErrNotFound
	}
	return rec.node, nil
}

// NodeIncludingTrashed returns a node in any state, for the restore flow.
func (t *memTx) NodeIncludingTrashed(ctx context.Context, id uuid.UUID) (Node, error) {
	rec, ok := t.m.nodes[id]
	if !ok {
		return Node{}, ErrNotFound
	}
	return rec.node, nil
}

func (t *memTx) Children(ctx context.Context, parentID uuid.UUID, limit int) ([]Node, error) {
	if _, ok := t.m.nodes[parentID]; !ok {
		// No such collection, therefore no children — which is what PostgreSQL answers (no
		// rows). Returning ErrNotFound here made the two backends disagree on a case every
		// listing resolves before it gets this far (M19).
		return nil, nil
	}
	out := make([]Node, 0, len(t.m.children[parentID]))
	for _, childID := range t.m.children[parentID] {
		rec := t.m.nodes[childID]
		if rec.node.TrashedAt != nil {
			continue
		}
		out = append(out, rec.node)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ChildrenAfter implements keyset pagination, mirroring the SQL predicate.
func (t *memTx) ChildrenAfter(ctx context.Context, parentID uuid.UUID, after string, limit int) ([]Node, error) {
	all, err := t.Children(ctx, parentID, 0)
	if err != nil {
		return nil, err
	}
	out := make([]Node, 0, len(all))
	for _, n := range all {
		// Strictly greater-than, and byte-wise like PostgreSQL's default
		// collation: a locale-aware comparison here would make the two backends
		// paginate in different orders, which is the kind of divergence the shared
		// suite exists to catch.
		if n.Name > after {
			out = append(out, n)
		}
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (t *memTx) ChildByName(ctx context.Context, parentID uuid.UUID, name string) (Node, error) {
	childID, ok := t.m.children[parentID][nameKey(name)]
	if !ok {
		return Node{}, ErrNotFound
	}
	rec := t.m.nodes[childID]
	if rec.node.TrashedAt != nil {
		return Node{}, ErrNotFound
	}
	// The key already folded case and normalisation, so two spellings of one name reach the same
	// node on purpose (T-12). Comparing the raw bytes here would undo that.
	return rec.node, nil
}

// checkName enforces the sibling-uniqueness rule that the partial unique index
// provides in PostgreSQL: a trashed sibling does not block a new name.
func (t *memTx) checkName(parentID uuid.UUID, name string) error {
	if err := validateName(name); err != nil {
		return err
	}
	if _, ok := t.m.nodes[parentID]; !ok {
		return ErrNotFound
	}
	if childID, exists := t.m.children[parentID][nameKey(name)]; exists {
		if t.m.nodes[childID].node.TrashedAt == nil {
			return ErrConflict
		}
	}
	return nil
}

func (t *memTx) attach(parentID uuid.UUID, node Node) {
	if t.m.children[parentID] == nil {
		t.m.children[parentID] = map[string]uuid.UUID{}
	}
	t.m.children[parentID][nameKey(node.Name)] = node.ID
}

func (t *memTx) CreateDir(ctx context.Context, n NewNode) (Node, error) {
	if err := t.checkName(n.ParentID, n.Name); err != nil {
		return Node{}, err
	}
	parent := n.ParentID
	now := t.m.now()
	node := Node{
		ID: newID(), ParentID: &parent, OwnerID: n.OwnerID, OwnerGroupID: n.OwnerGroupID,
		Name: n.Name, Kind: KindDir, CreatedAt: now, ModifiedAt: now,
	}
	t.m.nodes[node.ID] = &memNode{node: node}
	t.attach(n.ParentID, node)
	if err := t.bumpDirAndUp(ctx, n.ParentID); err != nil {
		return Node{}, err
	}
	return node, nil
}

func (t *memTx) CreateFile(ctx context.Context, n NewFile) (Node, error) {
	if err := t.checkName(n.ParentID, n.Name); err != nil {
		return Node{}, err
	}
	if err := t.checkQuota(n.OwnerID, n.Size); err != nil {
		return Node{}, err
	}
	parent := n.ParentID
	blobID := n.BlobID
	now := t.m.now()
	modified := now
	if n.ModifiedAt != nil {
		modified = *n.ModifiedAt
	}
	node := Node{
		ID: newID(), ParentID: &parent, OwnerID: n.OwnerID, OwnerGroupID: n.OwnerGroupID,
		Name: n.Name, Kind: KindFile, Size: n.Size, Mime: n.Mime, ETag: n.ETag,
		BlobID: &blobID, CreatedAt: now, ModifiedAt: modified, RetainUntil: n.RetainUntil,
	}
	t.m.nodes[node.ID] = &memNode{node: node, blob: n.BlobHash}
	t.attach(n.ParentID, node)
	t.m.usage[n.OwnerID] += n.Size
	if err := t.bumpDirAndUp(ctx, n.ParentID); err != nil {
		return Node{}, err
	}
	return node, nil
}

func (t *memTx) UpdateFile(ctx context.Context, u UpdateFile) (Node, error) {
	rec, ok := t.m.nodes[u.NodeID]
	if !ok || rec.node.TrashedAt != nil {
		return Node{}, ErrNotFound
	}
	if rec.node.Kind != KindFile {
		return Node{}, fmt.Errorf("%w: not a file", ErrInvalidName)
	}
	if !u.Expect.Matches(rec.node.ETag, true) {
		return Node{}, ErrPrecondition
	}

	// Quota accounting is on the delta, not the new size: re-uploading a file
	// with the same content must not consume quota twice.
	delta := u.Size - rec.node.Size
	if err := t.checkQuota(rec.node.OwnerID, delta); err != nil {
		return Node{}, err
	}

	// Keep a version only when the content actually differs. A retried upload of
	// the same bytes should not fill the history with identical copies, which is
	// what the PostgreSQL implementation decides too.
	if u.KeepVersion && rec.node.BlobID != nil && *rec.node.BlobID != u.BlobID {
		rec.versions = append(rec.versions, Version{
			ID: newID(), NodeID: rec.node.ID,
			VersionNo: nextVersionNo(rec.versions),
			BlobID:    *rec.node.BlobID,
			Size:      rec.node.Size,
			// The checksum travels with the version (§8.1 内容校验信息). PostgreSQL joins it
			// from blobs; here the blob address is already in hand, so it is stored directly.
			SHA256:    append([]byte(nil), rec.blob[:]...),
			CreatedAt: rec.node.ModifiedAt,
			// §8.1 操作者引用: who made this version. PostgreSQL recorded NULL here always;
			// the in-memory store now matches the column it is standing in for.
			CreatedBy: u.By,
		})
		if u.MaxVersions > 0 && len(rec.versions) > u.MaxVersions {
			rec.versions = rec.versions[len(rec.versions)-u.MaxVersions:]
		}
	}

	blobID := u.BlobID
	rec.node.Size = u.Size
	rec.node.Mime = u.Mime
	rec.node.ETag = u.ETag
	rec.node.BlobID = &blobID
	if u.ModifiedAt != nil {
		rec.node.ModifiedAt = *u.ModifiedAt
	} else {
		rec.node.ModifiedAt = t.m.now()
	}
	rec.blob = u.BlobHash
	t.m.usage[rec.node.OwnerID] += delta
	if rec.node.ParentID != nil {
		if err := t.bumpDirAndUp(ctx, *rec.node.ParentID); err != nil {
			return Node{}, err
		}
	}
	return rec.node, nil
}

// WriteFile implements the shared upsert-with-precondition path.
func (t *memTx) WriteFile(ctx context.Context, w WriteFile) (Node, bool, error) {
	existing, err := t.ChildByName(ctx, w.ParentID, w.Name)
	switch {
	case err == nil:
		// A fold-collision is a conflict, not an update: see the PostgreSQL twin for the
		// reasoning. Both backends must agree, or the shared suite proves nothing.
		if existing.Name != w.Name {
			return Node{}, false, ErrConflict
		}
		if !w.Expect.Matches(existing.ETag, true) {
			return Node{}, false, ErrPrecondition
		}
		n, uerr := t.UpdateFile(ctx, UpdateFile{
			NodeID: existing.ID, Size: w.Size, Mime: w.Mime, ETag: w.ETag,
			BlobID: w.BlobID, BlobHash: w.BlobHash,
			KeepVersion: w.KeepVersion, MaxVersions: w.MaxVersions,
			By: w.By, ModifiedAt: w.ModifiedAt,
		})
		if uerr != nil {
			return Node{}, false, uerr
		}
		return n, false, nil
	case errors.Is(err, ErrNotFound):
		if !w.Expect.Matches("", false) {
			return Node{}, false, ErrPrecondition
		}
		n, cerr := t.CreateFile(ctx, w.NewFile)
		if cerr != nil {
			return Node{}, false, cerr
		}
		return n, true, nil
	default:
		return Node{}, false, err
	}
}

func (t *memTx) checkQuota(ownerID uuid.UUID, delta int64) error {
	limit, ok := t.m.quota[ownerID]
	if !ok || limit <= 0 {
		return nil
	}
	if t.m.usage[ownerID]+delta > limit {
		return ErrQuota
	}
	return nil
}

func (t *memTx) Rename(ctx context.Context, id uuid.UUID, name string) (Node, error) {
	rec, ok := t.m.nodes[id]
	if !ok || rec.node.TrashedAt != nil {
		return Node{}, ErrNotFound
	}
	if rec.node.ParentID == nil {
		return Node{}, fmt.Errorf("%w: cannot rename a root", ErrInvalidName)
	}
	parentID := *rec.node.ParentID
	// Renaming to the name it already has is a no-op, not a collision.
	//
	// checkName sees the node's own entry, so this used to fail with ErrConflict while
	// PostgreSQL accepted it — the UPDATE there rewrites the same values and the unique index does
	// not conflict with the row itself. A caller that renames defensively (restoring a failed
	// move, replaying an idempotent operation) therefore worked on one backend and failed on the
	// other. The conformance suite never covered it; a compensation path written elsewhere did.
	if nameKey(rec.node.Name) != nameKey(name) {
		if err := t.checkName(parentID, name); err != nil {
			return Node{}, err
		}
	}
	delete(t.m.children[parentID], nameKey(rec.node.Name))
	rec.node.Name = name
	rec.node.ModifiedAt = t.m.now()
	t.m.children[parentID][nameKey(name)] = id
	if err := t.bumpDirAndUp(ctx, parentID); err != nil {
		return Node{}, err
	}
	return rec.node, nil
}

func (t *memTx) Move(ctx context.Context, id, newParent uuid.UUID) (Node, error) {
	rec, ok := t.m.nodes[id]
	if !ok || rec.node.TrashedAt != nil {
		return Node{}, ErrNotFound
	}
	if rec.node.ParentID == nil {
		return Node{}, fmt.Errorf("%w: cannot move a root", ErrInvalidName)
	}

	// A directory cannot become its own descendant: the move would detach the
	// subtree from the root and create an unreachable cycle.
	if rec.node.Kind == KindDir {
		for p := newParent; ; {
			if p == id {
				return Node{}, ErrCycle
			}
			parent, ok := t.m.nodes[p]
			if !ok {
				return Node{}, ErrNotFound
			}
			if parent.node.ParentID == nil {
				break
			}
			p = *parent.node.ParentID
		}
	}

	if err := t.checkName(newParent, rec.node.Name); err != nil {
		return Node{}, err
	}

	oldParent := *rec.node.ParentID
	delete(t.m.children[*rec.node.ParentID], nameKey(rec.node.Name))
	parent := newParent
	rec.node.ParentID = &parent
	rec.node.ModifiedAt = t.m.now()
	t.attach(newParent, rec.node)
	// Both chains change (M1): the directory that lost the entry, the one that gained it.
	if err := t.bumpDirAndUp(ctx, oldParent); err != nil {
		return Node{}, err
	}
	if err := t.bumpDirAndUp(ctx, newParent); err != nil {
		return Node{}, err
	}
	return rec.node, nil
}

func (t *memTx) Trash(ctx context.Context, id uuid.UUID) error {
	if _, ok := t.m.nodes[id]; !ok {
		return ErrNotFound
	}
	// The chain the entry leaves behind gets its token (M1) before the marking: after
	// trashRecursive, walking up from id still reaches the live parent, but capturing
	// first mirrors the PostgreSQL hook's shape.
	if rec, ok := t.m.nodes[id]; ok && rec.node.TrashedAt == nil && rec.node.ParentID != nil {
		if err := t.bumpDirAndUp(ctx, *rec.node.ParentID); err != nil {
			return err
		}
	}
	return t.trashRecursive(id, 0)
}

// TrashCappedExpect is TrashCapped with a precondition on the node's current state.
//
// The memory backend serialises transactions, so evaluating the precondition here is
// already atomic with the write — the same reason its lock and quota checks never needed
// the database's predicate tricks. The requirement is that it AGREES with PostgreSQL, which
// is what the shared conformance suite tests.
func (t *memTx) TrashCappedExpect(ctx context.Context, id uuid.UUID, maxRetainedBytes int64,
	expect *Precondition) error {
	rec, ok := t.m.nodes[id]
	if !ok {
		return ErrNotFound
	}
	if rec.node.TrashedAt != nil {
		return ErrNotFound
	}
	if !expect.Matches(rec.node.ETag, true) {
		return ErrPrecondition
	}
	return t.TrashCapped(ctx, id, maxRetainedBytes)
}

// trashRecursive marks the subtree. The depth guard turns a corrupted parent
// chain into an error instead of a stack overflow.
func (t *memTx) trashRecursive(id uuid.UUID, depth int) error {
	if depth > 10_000 {
		return ErrCycle
	}
	rec, ok := t.m.nodes[id]
	if !ok || rec.node.TrashedAt != nil {
		return nil
	}
	at := t.m.now()
	rec.node.TrashedAt = &at
	if rec.node.Kind == KindFile {
		// Trashing moves bytes from the logical quota to retained usage. A user who deletes a file
		// must not still be told their quota is full — that was the behaviour, in both backends,
		// because neither touched the counter on trash.
		t.m.usage[rec.node.OwnerID] -= rec.node.Size
		if t.m.usage[rec.node.OwnerID] < 0 {
			t.m.usage[rec.node.OwnerID] = 0
		}
		if t.m.trashBytes == nil {
			t.m.trashBytes = map[uuid.UUID]int64{}
		}
		t.m.trashBytes[rec.node.OwnerID] += rec.node.Size
	}
	if rec.node.Kind == KindDir {
		for _, childID := range t.m.children[id] {
			if err := t.trashRecursive(childID, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// Trashed lists trashed nodes that are the roots of their deleted subtree, as far as THIS
// owner is concerned.
//
// The parent check mirrors the PostgreSQL query: an item the user deleted is trashed while its
// parent is not (or its trashed parent belongs to a different account), whereas a child that
// was deleted along with its own owner's folder has a trashed parent of the same owner and
// must not appear as a separate entry. The ownership clause is what keeps account deletion
// from stranding other users' files: a foreign file binned with a deleted account's folder has
// a trashed parent it can never be reached through, and the listing is the only place its
// owner can still find it.
func (t *memTx) Trashed(ctx context.Context, ownerID uuid.UUID, limit int) ([]Node, error) {
	return t.TrashedAfter(ctx, ownerID, "", limit)
}

// TrashedAfter pages the trash, newest first, strictly after cursor.
//
// The comparison is (trashed_at, id) in both directions, matching the SQL keyset: two items trashed
// in the same instant are otherwise indistinguishable, and a page boundary that cannot break the tie
// either repeats a row or loses one.
func (t *memTx) TrashedAfter(ctx context.Context, ownerID uuid.UUID, cursor string, limit int) ([]Node, error) {
	var (
		afterAt time.Time
		afterID uuid.UUID
		have    bool
	)
	if cursor != "" {
		at, id, err := ParseTrashCursor(cursor)
		if err != nil {
			return nil, err
		}
		afterAt, afterID, have = at, id, true
	}

	type entry struct {
		node Node
		at   time.Time
	}
	var found []entry

	for _, rec := range t.m.nodes {
		n := rec.node
		if n.OwnerID != ownerID || n.TrashedAt == nil {
			continue
		}
		// Skip descendants of a trashed ancestor of the SAME owner: those are children that
		// went along with their own subtree, and the subtree root is their listing entry. A
		// trashed ancestor under a DIFFERENT owner is not that — the file was binned with
		// someone else's folder, and this listing is where its owner must find it.
		if n.ParentID != nil {
			if parent, ok := t.m.nodes[*n.ParentID]; ok && parent.node.TrashedAt != nil && parent.node.OwnerID == n.OwnerID {
				continue
			}
		}
		if have {
			// Strictly older than the cursor, with the id as the tiebreaker.
			if n.TrashedAt.After(afterAt) {
				continue
			}
			if n.TrashedAt.Equal(afterAt) && bytes.Compare(n.ID[:], afterID[:]) >= 0 {
				continue
			}
		}
		found = append(found, entry{node: n, at: *n.TrashedAt})
	}

	// Newest first, matching the query's ORDER BY trashed_at DESC, n.id DESC. The id breaks ties so
	// that paging is stable when several items were trashed in the same instant.
	sort.Slice(found, func(i, j int) bool {
		if found[i].at.Equal(found[j].at) {
			return bytes.Compare(found[i].node.ID[:], found[j].node.ID[:]) > 0
		}
		return found[i].at.After(found[j].at)
	})
	if limit > 0 && len(found) > limit {
		found = found[:limit]
	}

	out := make([]Node, 0, len(found))
	for _, e := range found {
		out = append(out, e.node)
	}
	return out, nil
}
func (t *memTx) Restore(ctx context.Context, id uuid.UUID) (Node, error) {
	rec, ok := t.m.nodes[id]
	if !ok {
		return Node{}, ErrNotFound
	}
	if rec.node.TrashedAt == nil {
		return Node{}, fmt.Errorf("%w: not in trash", ErrNotFound)
	}
	// Restore the whole subtree. Restoring only the directory would bring back an
	// empty folder while its children stayed invisible ??they were never removed
	// from the parent's child list, so no trash listing would show them either,
	// making them unreachable forever.
	if err := t.restoreRecursive(id, 0); err != nil {
		return Node{}, err
	}
	// The entry returned to its parent directory (M1).
	if rec.node.ParentID != nil {
		if err := t.bumpDirAndUp(ctx, *rec.node.ParentID); err != nil {
			return Node{}, err
		}
	}
	return t.m.nodes[id].node, nil
}

func (t *memTx) restoreRecursive(id uuid.UUID, depth int) error {
	if depth > 10_000 {
		return ErrCycle
	}
	rec, ok := t.m.nodes[id]
	if !ok {
		return nil
	}
	if rec.node.TrashedAt == nil {
		// A descendant trashed independently before its ancestor stays in the
		// trash: restoring an ancestor must not resurrect something the user
		// deleted on purpose.
		return nil
	}

	// The name index is not a copy of the row: it maps (parent, folded name) to an id, and a trashed
	// node's entry can be taken over while it sits in the bin — checkName deliberately tolerates a
	// trashed occupant, and attach() overwrites the entry when a sibling is created or renamed onto
	// the name. Restoring without rebinding therefore produced a node that exists, is not trashed, and
	// cannot be resolved by any path: "Restore succeeded" and the file was still invisible.
	//
	// Two outcomes, and both have to match PostgreSQL:
	//
	//   - the name is free (or its entry still points here): rebind, so the node is reachable;
	//   - a DIFFERENT live node holds the name now: refuse with ErrConflict. PostgreSQL's unique index
	//     is partial on live rows, so its UPDATE fails with the same class of error rather than
	//     colliding two rows on one name.
	//
	// This is checked before anything is mutated, so a refusal leaves the node in the bin.
	if rec.node.ParentID != nil {
		if holder, taken := t.m.children[*rec.node.ParentID][nameKey(rec.node.Name)]; taken && holder != id {
			if held, ok := t.m.nodes[holder]; ok && held.node.TrashedAt == nil {
				return fmt.Errorf("%w: a live node already holds the name %q", ErrConflict, rec.node.Name)
			}
		}
	}
	rec.node.TrashedAt = nil
	rec.node.ModifiedAt = t.m.now()
	if rec.node.ParentID != nil {
		t.attach(*rec.node.ParentID, rec.node)
	}
	if rec.node.Kind == KindFile {
		// The reverse of trashing: the bytes come back into the logical quota and out of retained
		// usage. The quota check is the caller's: a restore that would exceed the limit is refused
		// by the handler, because silently restoring over quota is how an account ends up unable to
		// write anything.
		if t.m.trashBytes == nil {
			t.m.trashBytes = map[uuid.UUID]int64{}
		}
		t.m.trashBytes[rec.node.OwnerID] -= rec.node.Size
		if t.m.trashBytes[rec.node.OwnerID] < 0 {
			t.m.trashBytes[rec.node.OwnerID] = 0
		}
		t.m.usage[rec.node.OwnerID] += rec.node.Size
	}
	if rec.node.Kind == KindDir {
		for _, childID := range t.m.children[id] {
			if err := t.restoreRecursive(childID, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// nextVersionNo returns the number the next version should carry.
//
// It is the current maximum plus one, NOT len+1. The two agree until a version is trimmed:
// after MaxVersions has dropped the oldest, len is smaller than the highest number in use, so
// len+1 reuses a number that is still taken. PostgreSQL allocates from max, and the two
// backends disagreeing here leaves a history with duplicate version numbers after a backend
// switch — which defeats the only thing a version number is for (2026-10-24 review, M19).
func nextVersionNo(versions []Version) int {
	next := 1
	for _, v := range versions {
		if v.VersionNo >= next {
			next = v.VersionNo + 1
		}
	}
	return next
}

func (t *memTx) Versions(ctx context.Context, nodeID uuid.UUID, limit int) ([]Version, error) {
	rec, ok := t.m.nodes[nodeID]
	if !ok {
		// A missing node has no history. That is what PostgreSQL answers (no rows) and what
		// the callers already handle; returning ErrNotFound made the backends disagree on a
		// case no listing exercises, so only a backend switch would have revealed it (M19).
		return nil, nil
	}
	out := append([]Version(nil), rec.versions...)
	sort.Slice(out, func(i, j int) bool { return out[i].VersionNo > out[j].VersionNo })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// RestoreVersion makes an old version current, keeping the current content as a new version.
//
// This was a stub returning errNotImplemented, which the shared conformance suite caught as soon
// as RestoreVersion got a case there. Left alone, the two backends disagreed on whether the feature
// existed at all — and every test passed, because no test ran the feature on this backend.
//
// The semantics mirror the PostgreSQL path exactly, including the two things that are easy to get
// wrong: the content being replaced is KEPT as a version (otherwise "restore" destroys the newer
// content), and the restored content becomes current with an ETag derived from it rather than left
// stale.
func (t *memTx) RestoreVersion(ctx context.Context, nodeID uuid.UUID, versionNo int, by *uuid.UUID) (Node, error) {
	rec, ok := t.m.nodes[nodeID]
	if !ok || rec.node.TrashedAt != nil {
		return Node{}, ErrNotFound
	}

	// Find the requested version.
	idx := -1
	for i, v := range rec.versions {
		if v.VersionNo == versionNo {
			idx = i
			break
		}
	}
	if idx < 0 {
		return Node{}, ErrNotFound
	}
	victim := rec.versions[idx]

	// Keep what is currently live, so undo is not destructive.
	if rec.node.BlobID != nil {
		rec.versions = append(rec.versions, Version{
			ID: newID(), NodeID: rec.node.ID,
			VersionNo: nextVersionNo(rec.versions),
			BlobID:    *rec.node.BlobID,
			Size:      rec.node.Size,
			SHA256:    append([]byte(nil), rec.blob[:]...),
			CreatedAt: rec.node.ModifiedAt,
			CreatedBy: by,
		})
	}

	// The restored version row is KEPT, matching PostgreSQL.
	//
	// It is tempting to remove it — the content is current again, so the history entry looks
	// redundant. But PostgreSQL leaves it, and a divergence here is visible to a user: the version
	// list after a restore would have a different length depending on which backend served the
	// request. Keeping it also preserves the record that the file was at this content before.
	// Quota follows the size change, exactly as an ordinary update would. Leaving usage untouched
	// would let restore-to-a-larger-version silently exceed the owner's quota.
	delta := victim.Size - rec.node.Size
	if delta > 0 {
		if err := t.checkQuota(rec.node.OwnerID, delta); err != nil {
			return Node{}, err
		}
	}

	blobID := victim.BlobID
	rec.node.BlobID = &blobID
	rec.node.Size = victim.Size
	// Derived from the recorded content hash, not from the blob id: see the PostgreSQL
	// implementation. A restored version must present the ETag its content already has.
	var sum [32]byte
	copy(sum[:], victim.SHA256)
	rec.node.ETag = ETagForHash(sum)
	// The resolver reads rec.blob to answer "which content is at this path", so it has to move with
	// the node. Updating only the node row left the in-memory store serving the version that was
	// replaced — a divergence from PostgreSQL, where the resolver reads nodes.blob_id. It made every
	// restore-version assertion pass or fail for the wrong reason.
	rec.blob = sum
	rec.node.ModifiedAt = t.m.now()
	if delta > 0 {
		t.m.usage[rec.node.OwnerID] += delta
	} else {
		t.m.usage[rec.node.OwnerID] += delta
	}
	// The restored content changes the containing directory too (M1).
	if rec.node.ParentID != nil {
		if err := t.bumpDirAndUp(ctx, *rec.node.ParentID); err != nil {
			return Node{}, err
		}
	}

	return rec.node, nil
}

func (t *memTx) Audit(ctx context.Context, e AuditEntry) error {
	// Fail-closed (T-16): the same rule as the PostgreSQL store. The in-memory backend has no
	// disk to fill, so this is injected rather than discovered, but the behaviour must match or
	// the two backends would diverge on exactly the security property that matters.
	if t.m.auditFault != nil {
		return fmt.Errorf("%w: %v", ErrAuditUnavailable, t.m.auditFault)
	}
	// The request id is resolved the same way the SQL backend resolves it, so a test that reads the
	// in-memory log sees what production would record.
	if e.RequestID == "" {
		e.RequestID = RequestIDFromContext(ctx)
	}
	if e.AuthMethod == "" {
		e.AuthMethod = AuthMethodFromContext(ctx)
	}
	t.m.audit = append(t.m.audit, e)
	t.m.auditTimes = append(t.m.auditTimes, t.m.now())
	return nil
}

// SetAuditFault makes every subsequent audit write fail, for tests of the T-16 policy.
//
// Injection rather than a real failing disk: the property under test is the store's refusal to
// commit an unauditable change, not the disk driver.
func (m *Memory) SetAuditFault(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.auditFault = err
}

func (t *memTx) Enqueue(ctx context.Context, j Job) error {
	runAfter := j.RunAfter
	if runAfter.IsZero() {
		runAfter = t.m.now()
	}

	// Dedupe applies while a job with the same key is still outstanding, matching the
	// SQL partial unique index. Without it a retried request would queue the same work
	// twice and the worker would do it twice.
	if j.DedupeKey != "" {
		for i := range t.m.jobs {
			existing := &t.m.jobs[i]
			if existing.CompletedAt == nil && existing.DedupeKey == j.DedupeKey && existing.Kind == j.Kind {
				return nil
			}
		}
	}

	maxAttempts := j.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 5
	}

	t.m.nextJobID++
	t.m.jobs = append(t.m.jobs, queuedJob{
		ID: t.m.nextJobID, Kind: j.Kind, Payload: copyPayload(j.Payload),
		DedupeKey: j.DedupeKey, RunAfter: runAfter,
		MaxAttempts: maxAttempts, CreatedAt: t.m.now(),
	})
	return nil
}

// ---- Store-level operations ----

func (m *Memory) Root(ctx context.Context, ownerID uuid.UUID) (Node, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	id, ok := m.roots[ownerID]
	if !ok {
		return Node{}, ErrNotFound
	}
	return m.nodes[id].node, nil
}

// EnsureRoot returns the owner's root directory, creating it on first use.
// A user's root is a directory with an empty name and no parent.
func (m *Memory) EnsureRoot(ctx context.Context, ownerID uuid.UUID) (Node, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if id, ok := m.roots[ownerID]; ok {
		return m.nodes[id].node, nil
	}
	now := m.now()
	node := Node{
		ID: newID(), OwnerID: ownerID, Name: "", Kind: KindDir,
		CreatedAt: now, ModifiedAt: now,
	}
	m.nodes[node.ID] = &memNode{node: node}
	m.roots[ownerID] = node.ID
	m.children[node.ID] = map[string]uuid.UUID{}
	return node, nil
}

func (m *Memory) Resolve(ctx context.Context, ownerID uuid.UUID, p string) ([]Node, error) {
	segs, err := splitPath(p)
	if err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	rootID, ok := m.roots[ownerID]
	if !ok {
		return nil, ErrNotFound
	}
	curID := rootID
	out := []Node{m.nodes[curID].node}

	for _, seg := range segs {
		childID, ok := m.children[curID][nameKey(seg)]
		if !ok {
			return nil, ErrNotFound
		}
		child := m.nodes[childID]
		// Resolution is case-exact even though the index is case-insensitive:
		// silently resolving "Readme.md" to "README.md" makes two distinct
		// files collide on a case-sensitive client.
		if child.node.TrashedAt != nil || child.node.Name != seg {
			return nil, ErrNotFound
		}
		out = append(out, child.node)
		curID = childID
	}
	return out, nil
}

func (m *Memory) Usage(ctx context.Context, ownerID uuid.UUID) (int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.usage[ownerID], nil
}

// TrashUsage returns the owner's retained (trash) usage.
//
// The retained half of §4.3's accounting is otherwise invisible to the conformance suite on
// this backend: PostgreSQL's tests can read users.trash_bytes, and a mixed-owner subtree
// case that asserted only the logical quota would pass here while the retained counters
// drifted. This is the same read the SQL side gets, for the same purpose.
func (m *Memory) TrashUsage(owner uuid.UUID) int64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.trashBytes[owner]
}

// SetQuota sets the byte limit for an owner. Zero or negative means unlimited.
//
// It serialises with TRANSACTIONS, not merely with other mutations.
//
// A transaction snapshots the whole store and publishes its maps wholesale at commit, so a quota
// written between a transaction's snapshot and its commit is silently replaced by the old value.
// That is not hypothetical: the app-password "touch" runs such a transaction in the background after
// every authenticated request, so a test that set a quota immediately after a request (raise it, make
// an upload fail, lift it, retry) intermittently found the quota still at the old value — the retry
// failed as if the limit had never been lifted. The same hole could make a test pass for the wrong
// reason. Holding txMu, which every transaction holds for its whole duration, puts this write either
// before a transaction's snapshot or after its commit, never inside.
func (m *Memory) SetQuota(ownerID uuid.UUID, limit int64) {
	m.txMu.Lock()
	defer m.txMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.quota[ownerID] = limit
}

// AuditLog returns recorded entries, for tests and the in-memory wiring.
func (m *Memory) AuditLog() []AuditEntry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]AuditEntry(nil), m.audit...)
}

// Jobs returns queued jobs.
// Jobs returns every queued job, for tests that assert work was enqueued.
//
// It exposes the input shape rather than the queue record: a test asking "was this
// queued" should not depend on lease bookkeeping, and the full row is available through
// JobCounts and the admin surface.
func (m *Memory) Jobs() []Job {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Job, 0, len(m.jobs))
	for _, j := range m.jobs {
		out = append(out, Job{
			Kind: j.Kind, Payload: copyPayload(j.Payload),
			DedupeKey: j.DedupeKey, RunAfter: j.RunAfter,
		})
	}
	return out
}

func (m *Memory) Resolver() Resolver { return &memResolver{m: m} }

// memResolver adapts Memory to the storage layer's narrowed view.
type memResolver struct{ m *Memory }

func (r *memResolver) HashFor(ctx context.Context, owner, p string) ([32]byte, bool, error) {
	ownerID, err := parseOwner(owner)
	if err != nil {
		return [32]byte{}, false, err
	}
	nodes, err := r.m.Resolve(ctx, ownerID, p)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return [32]byte{}, false, nil
		}
		return [32]byte{}, false, err
	}
	leaf := nodes[len(nodes)-1]
	if leaf.IsDir() {
		return [32]byte{}, false, nil
	}
	r.m.mu.RLock()
	defer r.m.mu.RUnlock()
	return r.m.nodes[leaf.ID].blob, true, nil
}

func (r *memResolver) Record(ctx context.Context, owner, p string, hash [32]byte, isDir bool) error {
	// Node creation is the metadata layer's job; the storage adapter only needs
	// the content mapping, which CreateFile/CreateDir already wrote.
	return nil
}

func (r *memResolver) Forget(ctx context.Context, owner, p string) error { return nil }

func (r *memResolver) IsDir(ctx context.Context, owner, p string) (bool, bool, error) {
	ownerID, err := parseOwner(owner)
	if err != nil {
		return false, false, err
	}
	nodes, err := r.m.Resolve(ctx, ownerID, p)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, false, nil
		}
		return false, false, err
	}
	leaf := nodes[len(nodes)-1]
	return leaf.IsDir(), true, nil
}

func (r *memResolver) Children(ctx context.Context, owner, dirPath string, limit int) ([]ResolverNode, error) {
	ownerID, err := parseOwner(owner)
	if err != nil {
		return nil, err
	}
	nodes, err := r.m.Resolve(ctx, ownerID, dirPath)
	if err != nil {
		return nil, err
	}
	leaf := nodes[len(nodes)-1]
	if !leaf.IsDir() {
		return nil, ErrNotFound
	}

	var out []ResolverNode
	err = r.m.WithTx(ctx, func(ctx context.Context, tx Tx) error {
		children, err := tx.Children(ctx, leaf.ID, limit)
		if err != nil {
			return err
		}
		for _, c := range children {
			out = append(out, ResolverNode{
				Path:  path.Join(dirPath, c.Name),
				IsDir: c.IsDir(),
				Size:  c.Size,
			})
		}
		return nil
	})
	return out, err
}

func newID() uuid.UUID {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("store: crypto/rand failed: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant
	return uuid.UUID(b)
}

// Now returns the store's current time, including any test clock offset.
//
// Every internal timestamp goes through m.now, which this wraps. Advancing the clock
// therefore moves job scheduling, retention and lease expiry together — the same way a
// real clock would — instead of only the one field a test happened to touch.
func (m *Memory) Now() time.Time {
	now := m.now()
	if m.clockOffset != nil {
		now = now.Add(m.clockOffset.by)
	}
	return now
}

// applyClock replaces m.now with a closure that honours the offset.
//
// It runs once when the store is built, so every existing call site of m.now gains the
// behaviour without being rewritten.
func (m *Memory) applyClock() {
	base := m.now
	m.now = func() time.Time {
		now := base()
		if m.clockOffset != nil {
			now = now.Add(m.clockOffset.by)
		}
		return now
	}
}

// txLockTimeout bounds how long a transaction waits for the mutex.
//
// A legitimate concurrent transaction holds it for as long as its callback runs, so this cannot be
// zero; a nested call made with a fresh context holds it until the outer callback returns, which is
// forever and is the case this exists to name.
var txLockTimeout = 10 * time.Second

// SetTxLockTimeoutForTest shortens the wait so a test can observe the failure without stalling.
func (m *Memory) SetTxLockTimeoutForTest(d time.Duration) { m.txLockTimeout = d }

// BackdateNewestAudit moves the newest audit event's timestamp into the past.
//
// The chain-head-age gauge answers "how long since anything was written", and the
// interesting state is "written, but hours ago" — a stalled audit path. Reaching it
// honestly would mean waiting, so the seam moves the stamp instead of the clock,
// exactly as BackdateIdPConfirmation does for the revalidation window.
//
// Test-only, and deliberately narrow: it moves one timestamp rather than the store's
// clock, so the test can age the audit trail without ageing leases, sessions or jobs.
func (m *Memory) BackdateNewestAudit(at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.auditTimes) == 0 {
		return ErrNotFound
	}
	m.auditTimes[len(m.auditTimes)-1] = at
	return nil
}

// BackdateIdPConfirmation moves an account's IdP confirmation timestamp into the past.
//
// The revalidation window is ID-06 / WC-GAP-001, and the interesting state is "confirmed, but not
// recently". Reaching it honestly would mean waiting out a real window, so the test seam moves the
// stamp instead of the clock — and it moves only this field, which is the difference that matters:
// advancing the clock would age every other timestamp with it and could not distinguish "the
// credential is stale" from "the whole store is old".
func (m *Memory) BackdateIdPConfirmation(id uuid.UUID, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return ErrNotFound
	}
	t := at
	u.IdPConfirmedAt = &t
	return nil
}

// MarkBreakglassForTest turns an account into a break-glass row.
//
// Needed because the exemption under test is "a break-glass account is never revalidated", and the
// only honest way to exercise it is with a row that is actually break-glass.
func (m *Memory) MarkBreakglassForTest(id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return ErrNotFound
	}
	u.IsBreakglass = true
	return nil
}

// lockTx takes the transaction mutex, giving up after the configured timeout.
func (m *Memory) lockTx(ctx context.Context) error {
	timeout := m.txLockTimeout
	if timeout <= 0 {
		timeout = txLockTimeout
	}
	deadline := time.Now().Add(timeout)
	for {
		if m.txMu.TryLock() {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: another transaction held the store for %s. The usual cause is "+
				"WithTx called from inside a WithTx callback with a context that is not the one "+
				"the callback was given — the re-entry guard cannot see that, so it waits instead "+
				"of returning immediately", ErrNestedTx, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
}

// SetUserQuota changes the account's byte limit in the in-memory model.
//
// The in-memory store keys quota by owner id, which is the same map the test helper SetQuota writes;
// this is the transactional form, so the change commits or rolls back with the audit row that
// records it.
func (t *memTx) SetUserQuota(ctx context.Context, userID uuid.UUID, bytes int64) error {
	if _, ok := t.m.users[userID]; !ok {
		return ErrNotFound
	}
	t.m.quota[userID] = bytes
	return nil
}

// ListOwnerNodes returns every live node the account owns.
func (t *memTx) ListOwnerNodes(ctx context.Context, ownerID uuid.UUID) ([]Node, error) {
	out := make([]Node, 0, len(t.m.nodes))
	for _, rec := range t.m.nodes {
		if rec.node.OwnerID != ownerID || rec.node.TrashedAt != nil {
			continue
		}
		out = append(out, rec.node)
	}
	// Same order as the SQL backend: by parent (nil first), then name, then id for stability.
	sort.Slice(out, func(i, j int) bool {
		pi, pj := "", ""
		if out[i].ParentID != nil {
			pi = out[i].ParentID.String()
		}
		if out[j].ParentID != nil {
			pj = out[j].ParentID.String()
		}
		if pi != pj {
			return pi < pj
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID.String() < out[j].ID.String()
	})
	return out, nil
}

// ReadSettings returns the runtime overrides, if any.
func (t *memTx) ReadSettings(ctx context.Context) (map[string]json.RawMessage, error) {
	out := make(map[string]json.RawMessage, len(t.m.settings))
	for k, v := range t.m.settings {
		out[k] = append(json.RawMessage(nil), v...)
	}
	return out, nil
}

// WriteSetting stores one override.
func (t *memTx) WriteSetting(ctx context.Context, key string, value json.RawMessage, by uuid.UUID) error {
	if t.m.settings == nil {
		t.m.settings = map[string]json.RawMessage{}
	}
	t.m.settings[key] = append(json.RawMessage(nil), value...)
	return nil
}

// DeleteSetting removes an override.
func (t *memTx) DeleteSetting(ctx context.Context, key string) error {
	delete(t.m.settings, key)
	return nil
}

// TrashCapped moves a node to the trash, refusing when retained usage would exceed the cap.
func (t *memTx) TrashCapped(ctx context.Context, id uuid.UUID, maxRetainedBytes int64) error {
	if maxRetainedBytes > 0 {
		// The cap bounds each ACCOUNT's retained usage, and the subtree can be mixed-owner
		// (a shared folder where writers own their files). Charging the whole subtree against
		// the root's owner alone refuses deletes that fit and moves bytes between accounts
		// that are not each other's, so the check runs per owner — the same shape as the
		// PostgreSQL UPDATE's WHERE clause.
		perOwner := map[uuid.UUID]int64{}
		for _, nid := range t.collectSubtree(id) {
			if rec, ok := t.m.nodes[nid]; ok && rec.node.TrashedAt == nil {
				perOwner[rec.node.OwnerID] += rec.node.Size
			}
		}
		for owner, released := range perOwner {
			if t.m.trashBytes[owner]+released > maxRetainedBytes {
				return ErrTrashFull
			}
		}
	}
	return t.Trash(ctx, id)
}

// TrimRetainedVersions drops the oldest version rows until each account's history fits capBytes.
func (t *memTx) TrimRetainedVersions(ctx context.Context, capBytes int64) (int, error) {
	if capBytes <= 0 {
		return 0, nil
	}

	// Per owner, oldest entries first. CreatedAt ties are broken by node id and version number so
	// the choice is stable: two runs against the same data remove the same rows.
	type entry struct {
		nodeID    uuid.UUID
		versionNo int
		createdAt time.Time
		size      int64
	}
	byOwner := map[uuid.UUID][]entry{}
	for _, rec := range t.m.nodes {
		for _, v := range rec.versions {
			byOwner[rec.node.OwnerID] = append(byOwner[rec.node.OwnerID], entry{
				nodeID: v.NodeID, versionNo: v.VersionNo, createdAt: v.CreatedAt, size: v.Size,
			})
		}
	}

	removed := 0
	for owner, entries := range byOwner {
		sort.Slice(entries, func(i, j int) bool {
			if !entries[i].createdAt.Equal(entries[j].createdAt) {
				return entries[i].createdAt.Before(entries[j].createdAt)
			}
			if entries[i].nodeID != entries[j].nodeID {
				return entries[i].nodeID.String() < entries[j].nodeID.String()
			}
			return entries[i].versionNo < entries[j].versionNo
		})
		var total int64
		for _, e := range entries {
			total += e.size
		}
		if total <= capBytes {
			continue
		}
		for _, e := range entries {
			if total <= capBytes {
				break
			}
			rec, ok := t.m.nodes[e.nodeID]
			if !ok {
				continue
			}
			for i := range rec.versions {
				if rec.versions[i].VersionNo == e.versionNo {
					rec.versions = append(rec.versions[:i], rec.versions[i+1:]...)
					total -= e.size
					removed++
					break
				}
			}
		}
		_ = owner
	}
	return removed, nil
}
