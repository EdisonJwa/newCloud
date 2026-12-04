package ticket

// Golden compatibility fixtures for the bearer-token format.
//
// Tickets are not JSON: the payload is a length-prefixed binary encoding and the MAC
// is HMAC-SHA256 under a purpose-derived key. That makes it easy to assume the format
// cannot be affected by a Go release — which is exactly why it is pinned. A token
// minted by a released binary must verify after an upgrade, and an upgrade that
// changed timestamp formatting, integer rendering or base64 padding would invalidate
// every outstanding session, app password, share grant and download URL at once.
//
// The fixtures were generated under Go 1.26.11.

import (
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/EdisonJwa/newCloud/internal/golden"
)

const goldenMasterSecret = "0123456789abcdef0123456789abcdef"

func goldenIssuer(t *testing.T, now time.Time) *Issuer {
	t.Helper()
	i, err := NewIssuer([]byte(goldenMasterSecret))
	if err != nil {
		t.Fatalf("NewIssuer: %v", err)
	}
	i.now = func() time.Time { return now }
	return i
}

func goldenClaims() Claims {
	return Claims{
		Subject: "11111111-1111-1111-1111-111111111111",
		ID:      "22222222-2222-2222-2222-222222222222",
		Issued:  time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC),
		Expiry:  time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC),
		Extra: map[string]string{
			// Insertion order is not the encoding order: Extra is sorted.
			"z":  "last",
			"ip": "203.0.113.9",
			"ua": "Mozilla/5.0 <golden> & bytes",
			"u":  "café ✓",
		},
	}
}

// TestGoldenSessionToken pins the complete token a browser would hold, plus its
// payload and MAC separately so a failure says which half changed.
func TestGoldenSessionToken(t *testing.T) {
	claims := goldenClaims()
	i := goldenIssuer(t, claims.Issued)

	token, err := i.Mint(PurposeSession, claims)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	golden.Assert(t, "ticket-session.token", []byte(token))

	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d dot-separated parts, want 3", len(parts))
	}
	golden.Assert(t, "ticket-session-payload.b64", []byte(parts[1]))
	mac, err := unb64(parts[2])
	if err != nil {
		t.Fatalf("decode MAC: %v", err)
	}
	golden.Assert(t, "ticket-session-mac.hex", []byte(hex.EncodeToString(mac)))

	// Read the fixture back through Verify: a token that no longer verifies is the
	// user-visible failure this test exists to prevent.
	got, err := i.Verify(PurposeSession, token)
	if err != nil {
		t.Fatalf("the pinned token does not verify under this runtime: %v", err)
	}
	if got.Subject != claims.Subject || got.ID != claims.ID || got.Extra["u"] != claims.Extra["u"] {
		t.Fatalf("pinned token round-tripped different claims: %+v", got)
	}
}

// TestGoldenTokenWithoutExtraClaims pins the zero-claim count form. A token with no
// Extra fields is the common case (download URLs, session cookies), and its payload
// must not gain or lose a length-prefixed "0" between runtimes.
func TestGoldenTokenWithoutExtraClaims(t *testing.T) {
	claims := goldenClaims()
	claims.Extra = nil

	i := goldenIssuer(t, claims.Issued)
	token, err := i.Mint(PurposeShareContent, claims)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	golden.Assert(t, "ticket-share-content.token", []byte(token))

	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d dot-separated parts, want 3", len(parts))
	}
	golden.Assert(t, "ticket-share-content-payload.b64", []byte(parts[1]))
}

// TestGoldenPurposeDerivationChangesTheMAC is a semantic guard, not a fixture: two
// purposes with identical claims must not produce the same MAC, because a share
// content token that could be replayed as a session would bypass the share gate.
func TestGoldenPurposeDerivationChangesTheMAC(t *testing.T) {
	claims := goldenClaims()
	i := goldenIssuer(t, claims.Issued)

	a, err := i.Mint(PurposeSession, claims)
	if err != nil {
		t.Fatal(err)
	}
	b, err := i.Mint(PurposeShareContent, claims)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Split(a, ".")[2] == strings.Split(b, ".")[2] {
		t.Fatal("two purposes produced the same MAC; the domain separation is not reaching the key")
	}
}
