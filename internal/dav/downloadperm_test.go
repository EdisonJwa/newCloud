package dav

// The read/download split on the WebDAV byte routes.
//
// GET and HEAD serve the bytes themselves, so they require the `download` primitive. A grant of
// `read` alone is "you may see that this file exists and what it is called" — metadata reachable
// through PROPFIND — and it must not become a download channel merely because the request arrived
// over WebDAV. The same split already governed the JSON download route, the shared-content route,
// thumbnails, the ZIP endpoint and share downloads; this file pins that WebDAV agrees.
//
// The granted node lives inside the GRANTEE's own tree and is owned by another account, because
// WebDAV resolution is actor-scoped: an ACL grant is what makes somebody else's node reachable
// under your own namespace.

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/EdisonJwa/newCloud/internal/store"
)

// userByName finds a provisioned account by its username.
func (e *testEnv) userByName(t *testing.T, name string) store.User {
	t.Helper()
	for _, u := range e.meta.Users() {
		if u.Username == name {
			return u
		}
	}
	t.Fatalf("no account named %q was provisioned", name)
	return store.User{}
}

// aliceFileInBobsFolder creates an alice-owned file inside bob's namespace and grants bob perms on
// it. The content is metadata-only: the negative case is decided before any bytes are opened, and a
// real blob would only obscure that.
func aliceFileInBobsFolder(t *testing.T, e *testEnv, bobSecret string, perms store.Perm, name string) store.Node {
	t.Helper()
	bob := e.userByName(t, "bob")
	if rec := e.doAs(t, "bob", bobSecret, "MKCOL", "/dav/bob/shared", nil, nil); rec.Code != http.StatusCreated {
		t.Fatalf("bob MKCOL: %d %s", rec.Code, rec.Body.String())
	}
	var node store.Node
	if err := e.meta.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		dirs, err := e.meta.Resolve(ctx, bob.ID, "shared")
		if err != nil {
			return err
		}
		made, cerr := tx.CreateFile(ctx, store.NewFile{
			OwnerID: e.user.ID, ParentID: dirs[len(dirs)-1].ID, Name: name,
			Size: 10, Mime: "text/plain",
		})
		if cerr != nil {
			return cerr
		}
		node = made
		id := bob.ID
		_, gerr := tx.Grant(ctx, store.ACLEntry{
			NodeID: made.ID, UserID: &id, Perms: perms, Inherit: true,
		})
		return gerr
	}); err != nil {
		t.Fatal(err)
	}
	return node
}

// TestWebDAVGetRequiresDownloadNotMerelyRead is the verifier's claim-F gap: a grant that allows
// reading metadata but not downloading must not serve bytes over GET or HEAD.
func TestWebDAVGetRequiresDownloadNotMerelyRead(t *testing.T) {
	e := newEnv(t)
	bobSecret := e.addUserWithSecret(t, store.User{
		Username: "bob", Email: "bob@example.test", Role: "user",
	}, "")
	aliceFileInBobsFolder(t, e, bobSecret, store.PermRead, "secret.txt")

	// The grant is real: PROPFIND (metadata) succeeds for bob. Without this the test could pass
	// because the grant never took.
	pf := e.doAs(t, "bob", bobSecret, "PROPFIND", "/dav/bob/shared/secret.txt", nil,
		map[string]string{"Depth": "0"})
	if pf.Code != http.StatusMultiStatus {
		t.Fatalf("PROPFIND with a read grant = %d, want 207: the grant did not take, so this "+
			"test cannot prove anything about GET", pf.Code)
	}
	if !strings.Contains(pf.Body.String(), "secret.txt") {
		t.Fatalf("PROPFIND did not list the file:\n%s", pf.Body.String())
	}

	// GET must not serve the bytes: `read` is not `download`.
	get := e.doAs(t, "bob", bobSecret, http.MethodGet, "/dav/bob/shared/secret.txt", nil, nil)
	if get.Code == http.StatusOK {
		t.Fatal("GET with read-only = 200: a metadata grant downloaded the bytes")
	}
	if get.Code != http.StatusNotFound {
		t.Fatalf("GET with read-only = %d, want 404 (the uniform denial; 403 would confirm the "+
			"path exists)", get.Code)
	}

	// HEAD follows GET, or a client could learn the size and type it was denied.
	head := e.doAs(t, "bob", bobSecret, http.MethodHead, "/dav/bob/shared/secret.txt", nil, nil)
	if head.Code != http.StatusNotFound {
		t.Fatalf("HEAD with read-only = %d, want 404", head.Code)
	}
}

// TestWebDAVGetServesContentNormally guards the other direction: the check above must not be
// satisfied by a GET route that is simply broken.
func TestWebDAVGetServesContentNormally(t *testing.T) {
	e := newEnv(t)
	bobSecret := e.addUserWithSecret(t, store.User{
		Username: "bob", Email: "bob@example.test", Role: "user",
	}, "")
	if rec := e.doAs(t, "bob", bobSecret, http.MethodPut, "/dav/bob/mine.txt",
		strings.NewReader("MINE"), nil); rec.Code != http.StatusCreated {
		t.Fatalf("bob PUT: %d %s", rec.Code, rec.Body.String())
	}
	get := e.doAs(t, "bob", bobSecret, http.MethodGet, "/dav/bob/mine.txt", nil, nil)
	if get.Code != http.StatusOK {
		t.Fatalf("GET of the caller's own file = %d, want 200", get.Code)
	}
	if get.Body.String() != "MINE" {
		t.Fatalf("GET body = %q, want MINE", get.Body.String())
	}
}
