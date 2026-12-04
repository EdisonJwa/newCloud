package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/EdisonJwa/newCloud/internal/authz"
	"github.com/EdisonJwa/newCloud/internal/share"
	"github.com/EdisonJwa/newCloud/internal/store"
)

// errSharePasswordPolicy marks a PATCH that would remove a password the deployment requires.
// Returned from inside the transaction (the share's kind is only known there) and translated to a
// policy refusal by the handler; mapping it to 500 would call an operator rule a server fault.
var errSharePasswordPolicy = errors.New("share policy: the password cannot be removed")

// shareJSON is the owner-facing view of a share.
//
// It never contains the token: the owner already has the link, and re-exposing
// tokens through the API would put working credentials in every list response.
type shareJSON struct {
	ID string `json:"id"`
	// NodeID lets the file inspector answer "is this file shared, and by which links".
	NodeID        string     `json:"node_id"`
	Kind          string     `json:"kind"`
	Label         string     `json:"label"`
	URL           string     `json:"url,omitempty"`
	NodePath      string     `json:"node_path"`
	HasPassword   bool       `json:"has_password"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	MaxDownloads  *int       `json:"max_downloads,omitempty"`
	DownloadCount int        `json:"download_count"`
	MaxUploads    *int       `json:"max_uploads,omitempty"`
	UploadCount   int        `json:"upload_count"`
	Permissions   []string   `json:"permissions"`
	HideContents  bool       `json:"hide_contents"`
	Recipients    []string   `json:"recipients,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	RevokedAt     *time.Time `json:"revoked_at,omitempty"`
}

// handleShareList lists the caller's shares.
func (s *Server) handleShareList(w http.ResponseWriter, r *http.Request) {
	actor, _ := actorFrom(r.Context())

	var shares []store.Share
	err := s.deps.Meta.WithTx(r.Context(), func(ctx context.Context, tx store.Tx) error {
		list, lerr := tx.SharesByOwner(ctx, actor.ID())
		shares = list
		return lerr
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}

	out := make([]shareJSON, 0, len(shares))
	for _, sh := range shares {
		item, jerr := s.toShareJSON(r.Context(), sh)
		if jerr != nil {
			s.writeStoreError(w, jerr)
			return
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// handleShareCreate issues a share.
func (s *Server) handleShareCreate(w http.ResponseWriter, r *http.Request) {
	actor, _ := actorFrom(r.Context())

	var body struct {
		Path         string   `json:"path"`
		Kind         string   `json:"kind"`
		Label        string   `json:"label"`
		Password     string   `json:"password"`
		ExpiresIn    int      `json:"expires_in_seconds"`
		MaxDownloads *int     `json:"max_downloads"`
		MaxUploads   *int     `json:"max_uploads"`
		Permissions  []string `json:"permissions"`
		Recipients   []string `json:"recipients"`
		// The per-share upload limits. They were enforced on the read path but
		// could not be set here, so a drop box could never actually be limited —
		// decodeJSON rejects unknown fields, so sending them was a 400.
		MaxBytesPerFile  *int64 `json:"max_bytes_per_file"`
		MaxTotalBytes    *int64 `json:"max_total_bytes"`
		RetentionSeconds *int64 `json:"retention_seconds"`
		// The rate limit (SHARE-05 速率). Both are needed: a count without a window would
		// mean "per hour" by an unstated convention, and a window without a count means
		// nothing.
		MaxUploadRate           *int64   `json:"max_upload_rate"`
		UploadRateWindowSeconds *int64   `json:"upload_rate_window_seconds"`
		AllowedMIME             []string `json:"allowed_mime"`
		// HideContents is accepted but not trusted: the service forces it on for request
		// shares. It is in the struct anyway because the client sends it, and
		// decodeJSON rejects unknown fields — omitting it here made every "create a drop
		// box" request fail with 400 from the bundled frontend.
		HideContents bool `json:"hide_contents"`
		// NodeID shares a node the caller did not address by path in their OWN namespace.
		//
		// A path resolves inside the caller's tree, so a grantee holding `share` on somebody else's
		// file could not use the permission at all: every path they sent failed with "no such file".
		// The permission was storable, grantable, listable, and unreachable — the defect class this
		// codebase keeps finding. With an id the ACL decides instead of the namespace.
		NodeID string `json:"node_id"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}

	var node store.Node
	if body.NodeID != "" {
		id, perr := uuid.Parse(body.NodeID)
		if perr != nil {
			writeError(w, http.StatusBadRequest, "invalid_node", "node_id must be a uuid")
			return
		}
		if terr := s.deps.Meta.WithTx(r.Context(), func(ctx context.Context, tx store.Tx) error {
			n, nerr := tx.Node(ctx, id)
			if nerr != nil {
				return nerr
			}
			node = n
			// The audit row is the only record of what was exposed, and "share.create <uuid>" is a
			// fact nobody can act on later. Serving resolves by id, so an empty path breaks nothing —
			// but the record should name the file.
			parts := []string{n.Name}
			parent := n.ParentID
			for i := 0; parent != nil && i < 256; i++ {
				p, perr := tx.Node(ctx, *parent)
				if perr != nil || p.ParentID == nil {
					break
				}
				parts = append([]string{p.Name}, parts...)
				parent = p.ParentID
			}
			body.Path = "/" + strings.Join(parts, "/")
			return nil
		}); terr != nil {
			s.writeStoreError(w, terr)
			return
		}
	} else {
		nodes, rerr := s.deps.Meta.Resolve(r.Context(), actor.ID(), body.Path)
		if rerr != nil {
			s.writeStoreError(w, rerr)
			return
		}
		node = nodes[len(nodes)-1]
	}

	cap, err := s.deps.Authz.Authorize(actor, node.ID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	// Sharing is a separate permission from writing: a group editor who cannot
	// share must not gain that power by creating a link.
	//
	// SHARE-09 is the rest of that rule: a grantee holding `share` may delegate, the link dies when the
	// grant is revoked (sharepages.go), and a share's owner never changes — transfer is not a feature,
	// it is a new share by whoever now has the node.
	if !cap.Can(authz.PermShare) {
		writeError(w, http.StatusNotFound, "not_found", "no such file")
		return
	}

	kind := store.ShareKind(body.Kind)
	if kind == "" {
		kind = store.ShareLink
	}
	switch kind {
	case store.ShareLink, store.ShareRequest:
	case store.ShareEmail:
		// An email share exists to mail verification codes. Without a transport every recipient
		// request would fail at the delivery step — previously AFTER the share was created, so the
		// owner held a link that could never work and did not know it until a recipient tried.
		// Refusing at creation turns the misconfiguration into one clear error at the moment it
		// can still be fixed.
		if s.deps.Mailer == nil {
			writeError(w, http.StatusServiceUnavailable, "mail_unavailable",
				"email shares need a configured mail transport; this deployment has none")
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "invalid_kind", "kind must be link, email or request")
		return
	}

	// An upload-accepting share must target a DIRECTORY.
	//
	// A request share is create-only by definition, and any kind can be made upload-accepting by
	// asking for the `create` permission; pointed at a FILE, the upload route then filed every
	// delivery UNDER the file as its parent — a node whose ParentID named a non-directory, which
	// no listing could reach and the quota counted anyway. Download-only links on files are the
	// normal case and stay exactly as they are.
	if !node.IsDir() && (kind == store.ShareRequest || slices.Contains(body.Permissions, "create")) {
		writeError(w, http.StatusBadRequest, "invalid_target",
			"a share that accepts uploads must target a folder")
		return
	}

	for _, addr := range body.Recipients {
		if err := share.ValidateRecipient(addr); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_recipient", err.Error())
			return
		}
	}

	// The deployment's sharing posture (T1c), applied at the two places a share's exposure is
	// decided: creation and the PATCH that can extend it. Refusals are decided BEFORE the
	// share exists, in the same spirit as every other precondition here.
	maxExpiry, defaultExpiry, requirePassword := s.sharePolicy(r.Context())
	if requirePassword && kind != store.ShareRequest && strings.TrimSpace(body.Password) == "" {
		// Trimmed: a password of spaces satisfies "a value was supplied" while adding no secrecy,
		// which defeats the guess-resistance the policy exists to provide.
		writeError(w, http.StatusUnprocessableEntity, "share_policy",
			"this deployment requires a password on link and email shares")
		return
	}

	var ttl time.Duration
	if body.ExpiresIn > 0 {
		if maxExpiry > 0 && time.Duration(body.ExpiresIn)*time.Second > maxExpiry {
			writeError(w, http.StatusUnprocessableEntity, "share_policy",
				fmt.Sprintf("this deployment caps share expiry at %s", maxExpiry))
			return
		}
		ttl = time.Duration(body.ExpiresIn) * time.Second
	} else if defaultExpiry > 0 {
		// The default is the floor the deployment wants every share to have; the caller can
		// still choose a SHORTER life explicitly, so it is applied only when they chose none.
		ttl = defaultExpiry
	}
	// A maximum with no value is not a maximum: zero used to mean "never expires", so a share
	// created without a duration escaped the cap entirely. Under a capped posture an omitted
	// duration becomes the cap (or the default, if that is shorter).
	if maxExpiry > 0 && (ttl <= 0 || ttl > maxExpiry) {
		ttl = maxExpiry
	}

	created, err := s.deps.Shares.Create(r.Context(), share.NewShare{
		NodeID: node.ID, OwnerID: actor.ID(), OwnerEmail: actor.Email(), NodePath: strings.TrimPrefix(body.Path, "/"), Kind: kind,
		Label: body.Label, Password: body.Password, TTL: ttl,
		MaxDownloads: body.MaxDownloads, MaxUploads: body.MaxUploads,
		MaxBytesPerFile: body.MaxBytesPerFile, MaxTotalBytes: body.MaxTotalBytes, RetentionSeconds: body.RetentionSeconds, MaxUploadRate: body.MaxUploadRate, UploadRateWindowSeconds: body.UploadRateWindowSeconds, AllowedMIME: body.AllowedMIME,
		Permissions: body.Permissions, Recipients: body.Recipients,
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}

	// An email share's invitation (M4): the recipients are addresses, not accounts, so there
	// is no inbox to write to — the mail IS the notification. Queued rather than sent inline
	// (a relay that is down must not fail a share that already exists), and skipped when no
	// transport is configured for the same reason the code path above refuses to invite.
	if s.deps.Mailer != nil && kind == store.ShareEmail && len(body.Recipients) > 0 {
		label := body.Label
		if label == "" {
			label = node.Name
		}
		qerr := s.deps.Meta.WithTx(r.Context(), func(ctx context.Context, tx store.Tx) error {
			for _, addr := range body.Recipients {
				// Per-recipient dedupe key: a retried create against the same share cannot
				// invite the same mailbox twice.
				if err := enqueueMail(ctx, tx, "share_notice", addr, map[string]string{
					"actor": actor.Username(), "label": label,
				}, "invite:"+created.Share.ID.String()+":"+addr); err != nil {
					return err
				}
			}
			return nil
		})
		if qerr != nil {
			// The share exists; a lost invitation mail is a logged defect, not a failed create.
			s.deps.Log.Error("share created but its invitation mail could not be queued",
				"share", created.Share.ID, "error", qerr)
		}
	}

	// The plaintext token is returned exactly once, here.
	// The share exists; a failure to decorate the response must not tell the client the creation
	// failed. It is logged instead, and the recipient list is the only field affected.
	out, jerr := s.toShareJSON(r.Context(), created.Share)
	if jerr != nil {
		s.deps.Log.Error("share created but its details could not be read", "share", created.Share.ID, "error", jerr)
		out = shareJSON{ID: created.Share.ID.String(), NodeID: created.Share.NodeID.String(),
			Kind: string(created.Share.Kind), Label: created.Share.Label}
	}
	out.URL = s.shareURL(created.Token)
	writeJSON(w, http.StatusCreated, map[string]any{
		"share": out,
		"token": created.Token,
		"note":  "this link is shown once; store it now",
	})
}

// handleShareUpdate edits a share.
func (s *Server) handleShareUpdate(w http.ResponseWriter, r *http.Request) {
	actor, _ := actorFrom(r.Context())
	shareID := parseUUID(chiURLParam(r, "id"))

	var body struct {
		Label        *string `json:"label"`
		Password     *string `json:"password"`
		ExpiresIn    *int    `json:"expires_in_seconds"`
		MaxDownloads *int    `json:"max_downloads"`
		MaxUploads   *int    `json:"max_uploads"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}

	// The sharing posture applies to EDITS, not only to creation (T1c): a share created under the
	// policy could otherwise be stretched past it afterwards. Two shapes are refused:
	//
	//   - a longer duration than the cap, and
	//   - a zero/negative duration, which clears the expiry. "No expiry" is unbounded life, so it
	//     is the same bypass expressed as an absence rather than a number.
	//
	// Decided before the transaction, like every other refusal on this route — it needs only the
	// requested value, not the row.
	patchMax, _, patchRequirePassword := s.sharePolicy(r.Context())
	if body.ExpiresIn != nil && patchMax > 0 {
		switch {
		case *body.ExpiresIn <= 0:
			writeError(w, http.StatusUnprocessableEntity, "share_policy",
				"this deployment requires shares to expire; the expiry cannot be removed")
			return
		case time.Duration(*body.ExpiresIn)*time.Second > patchMax:
			writeError(w, http.StatusUnprocessableEntity, "share_policy",
				fmt.Sprintf("this deployment caps share expiry at %s", patchMax))
			return
		}
	}

	var sh store.Share
	err := s.deps.Meta.WithTx(r.Context(), func(ctx context.Context, tx store.Tx) error {
		cur, gerr := tx.ShareByID(ctx, shareID)
		if gerr != nil {
			return gerr
		}
		// Only the owner may edit: a recipient with the link must not be able to
		// extend their own access.
		if cur.OwnerID != actor.ID() {
			return authz.ErrDenied
		}
		// The require-password posture applies to edits too. An empty string is how this route
		// removed a password before; under the policy it is refused instead, and a blank one counts
		// as empty for the same reason it does at creation: spaces are not a secret. Drop boxes are
		// exempt for the same reason they are exempt at creation: they cannot read.
		if patchRequirePassword && body.Password != nil && strings.TrimSpace(*body.Password) == "" &&
			cur.Kind != store.ShareRequest {
			return errSharePasswordPolicy
		}
		if body.Label != nil {
			cur.Label = *body.Label
		}
		if body.Password != nil {
			h, herr := s.deps.Shares.HashPassword(*body.Password)
			if herr != nil {
				return herr
			}
			cur.PasswordHash = h
		}
		if body.ExpiresIn != nil {
			if *body.ExpiresIn <= 0 {
				cur.ExpiresAt = nil
			} else {
				t := time.Now().Add(time.Duration(*body.ExpiresIn) * time.Second)
				cur.ExpiresAt = &t
			}
		}
		if body.MaxDownloads != nil {
			cur.MaxDownloads = body.MaxDownloads
		}
		if body.MaxUploads != nil {
			cur.MaxUploads = body.MaxUploads
		}

		updated, uerr := tx.UpdateShare(ctx, cur)
		if uerr != nil {
			return uerr
		}
		sh = updated
		return tx.Audit(ctx, store.AuditEntry{
			ActorKind: "user", ActorUserID: actor.Ptr(), ActorEmail: actor.Email(),
			ActorIP: clientIP(r), UserAgent: r.UserAgent(),
			Action: "share.update", TargetKind: "share", TargetID: shareID.String(),
			Result: "ok",
		})
	})
	if err != nil {
		if errors.Is(err, errSharePasswordPolicy) {
			writeError(w, http.StatusUnprocessableEntity, "share_policy",
				"this deployment requires a password on link and email shares; it cannot be removed")
			return
		}
		s.writeStoreError(w, err)
		return
	}
	detail, jerr := s.toShareJSON(r.Context(), sh)
	if jerr != nil {
		s.writeStoreError(w, jerr)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// handleShareRevoke withdraws a share.
func (s *Server) handleShareRevoke(w http.ResponseWriter, r *http.Request) {
	actor, _ := actorFrom(r.Context())
	shareID := parseUUID(chiURLParam(r, "id"))

	// Ownership is checked here rather than inside the store so the store stays
	// free of authorization decisions.
	allowed := false
	_ = s.deps.Meta.WithTx(r.Context(), func(ctx context.Context, tx store.Tx) error {
		cur, err := tx.ShareByID(ctx, shareID)
		if err != nil {
			return err
		}
		allowed = cur.OwnerID == actor.ID()
		return nil
	})
	if !allowed {
		writeError(w, http.StatusNotFound, "not_found", "no such share")
		return
	}

	if err := s.deps.Shares.Revoke(r.Context(), shareID, actor.ID(), actor.Email()); err != nil {
		s.writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// toShareJSON builds the owner-facing view.
func (s *Server) toShareJSON(ctx context.Context, sh store.Share) (shareJSON, error) {
	out := shareJSON{
		ID: sh.ID.String(), NodeID: sh.NodeID.String(), Kind: string(sh.Kind), Label: sh.Label,
		HasPassword: sh.NeedsPassword(), ExpiresAt: sh.ExpiresAt,
		MaxDownloads: sh.MaxDownloads, DownloadCount: sh.DownloadCount,
		MaxUploads: sh.MaxUploads, UploadCount: sh.UploadCount,
		Permissions: sh.Permissions, HideContents: sh.HideContents,
		CreatedAt: sh.CreatedAt, RevokedAt: sh.RevokedAt,
	}

	// The path makes the list readable ("/docs/report.pdf" rather than a UUID). It
	// used to resolve the owner's *root* instead of the shared node, so the field
	// was always empty — a silent placeholder is worse than an absent one.
	//
	// Best-effort: a resolution failure must not break the whole listing, and a
	// file that was renamed since the share was made simply shows its new path.
	out.NodePath = s.pathOfShare(ctx, sh)

	// A failure here is returned, not rendered as "no recipients".
	//
	// An email share whose recipient list reads as empty tells its owner that nobody was invited
	// while the real state is unknown — the one field on this screen that decides whether the
	// link is private.
	if err := s.deps.Meta.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		recs, rerr := tx.RecipientsFor(ctx, sh.ID)
		if rerr != nil {
			return rerr
		}
		for _, rec := range recs {
			out.Recipients = append(out.Recipients, rec.Email)
		}
		return nil
	}); err != nil {
		return shareJSON{}, err
	}
	return out, nil
}

// pathOfShare reconstructs the shared node's path, or "" when it is gone.
func (s *Server) pathOfShare(ctx context.Context, sh store.Share) string {
	var name string
	var parent *uuid.UUID
	err := s.deps.Meta.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		n, nerr := tx.Node(ctx, sh.NodeID)
		if nerr != nil {
			return nerr
		}
		name, parent = n.Name, n.ParentID
		return nil
	})
	if err != nil || parent == nil {
		// A root has no path of its own; the caller sees the namespace root.
		return ""
	}

	segs := []string{name}
	id := *parent
	for depth := 0; depth < 256; depth++ {
		var n store.Node
		ferr := s.deps.Meta.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
			got, gerr := tx.Node(ctx, id)
			n = got
			return gerr
		})
		if ferr != nil || n.ParentID == nil {
			break
		}
		segs = append(segs, n.Name)
		id = *n.ParentID
	}
	for i, j := 0, len(segs)-1; i < j; i, j = i+1, j-1 {
		segs[i], segs[j] = segs[j], segs[i]
	}
	return "/" + strings.Join(segs, "/")
}

func (s *Server) shareURL(token string) string {
	return strings.TrimSuffix(s.deps.Config.Server.PublicURL, "/") + "/s/" + token
}

// sharePolicy reads the deployment's sharing posture (T1c): the three runtime settings that
// govern what a share may look like. Every value defaults to off, which is the posture of a
// deployment that has not decided one — the config file's zero and the settings table's
// absence both mean "no policy", so tightening is always an explicit act.
func (s *Server) sharePolicy(ctx context.Context) (maxExpiry, defaultExpiry time.Duration, requirePassword bool) {
	max := s.deps.Settings.Int(ctx, s.deps.Meta, settingKeyShareMaxExpiry,
		s.deps.Config.Limits.ShareMaxExpirySeconds)
	def := s.deps.Settings.Int(ctx, s.deps.Meta, settingKeyShareDefaultExpiry,
		s.deps.Config.Limits.ShareDefaultExpirySeconds)
	req := s.deps.Settings.Int(ctx, s.deps.Meta, settingKeyShareRequirePass,
		s.deps.Config.Limits.ShareRequirePassword)
	if max > 0 {
		maxExpiry = time.Duration(max) * time.Second
	}
	if def > 0 {
		defaultExpiry = time.Duration(def) * time.Second
	}
	requirePassword = req == 1
	return
}

// handleAppPasswordList lists the caller's credentials.
func (s *Server) handleAppPasswordList(w http.ResponseWriter, r *http.Request) {
	actor, _ := actorFrom(r.Context())
	list, err := s.deps.AppPass.List(r.Context(), actor.ID())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}

	out := make([]map[string]any, 0, len(list))
	for _, p := range list {
		out = append(out, map[string]any{
			"id": p.ID, "label": p.Label, "prefix": p.Prefix, "scope": p.Scope,
			"created_at": p.CreatedAt, "expires_at": p.ExpiresAt,
			"last_used": p.LastUsed, "revoked": p.RevokedAt != nil,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// handleAppPasswordCreate issues a credential for a desktop client.
//
// This is the only way a WebDAV client can authenticate against an SSO-only
// account, so it is a core feature rather than a convenience.
func (s *Server) handleAppPasswordCreate(w http.ResponseWriter, r *http.Request) {
	actor, _ := actorFrom(r.Context())

	var body struct {
		Label     string `json:"label"`
		Scope     string `json:"scope"`
		ExpiresIn int    `json:"expires_in_seconds"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Scope == "" {
		body.Scope = "rw"
	}

	var ttl time.Duration
	if body.ExpiresIn > 0 {
		ttl = time.Duration(body.ExpiresIn) * time.Second
	}

	// The audit event is written in the same transaction as the credential. It used to be a
	// best-effort write afterwards, so a failure left a live credential with no record of who
	// created it — while the client was told the creation succeeded.
	secret, rec, err := s.deps.AppPass.IssueAudited(r.Context(), actor.ID(), body.Label,
		body.Scope, ttl, store.AuditEntry{
			ActorKind: "user", ActorUserID: actor.Ptr(), ActorEmail: actor.Email(),
			ActorIP: clientIP(r), UserAgent: r.UserAgent(),
			Action:   "auth.apppassword.create",
			Metadata: map[string]any{"scope": body.Scope, "label": body.Label},
		})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}

	// The plaintext appears exactly once. A UI that offers "show it again" would
	// require storing it, which defeats the point.
	writeJSON(w, http.StatusCreated, map[string]any{
		"secret": secret,
		"id":     rec.ID,
		"prefix": rec.Prefix,
		"note":   "store this now; it cannot be shown again",
	})
}

// handleAppPasswordRevoke kills a credential.
func (s *Server) handleAppPasswordRevoke(w http.ResponseWriter, r *http.Request) {
	actor, _ := actorFrom(r.Context())
	id := parseUUID(chiURLParam(r, "id"))

	// Only the owner may revoke, verified by checking the list rather than trusting
	// the id in the URL.
	owned := false
	list, err := s.deps.AppPass.List(r.Context(), actor.ID())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	for _, p := range list {
		if p.ID == id {
			owned = true
			break
		}
	}
	if !owned {
		writeError(w, http.StatusNotFound, "not_found", "no such credential")
		return
	}

	// Revocation and its audit event commit together, for the same reason creation does.
	if err := s.deps.AppPass.RevokeAudited(r.Context(), id, store.AuditEntry{
		ActorKind: "user", ActorUserID: actor.Ptr(), ActorEmail: actor.Email(),
		ActorIP: clientIP(r), UserAgent: r.UserAgent(),
		Action: "auth.apppassword.revoke",
	}); err != nil {
		s.writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var _ = io.Copy
var _ = strconv.Itoa
var _ = path.Join
var _ = uuid.Nil
var _ = fmt.Sprintf
