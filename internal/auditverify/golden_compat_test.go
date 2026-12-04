package auditverify

// Golden compatibility fixtures for the signed audit checkpoint.
//
// The canonical bytes are what an Ed25519 signature covers, so they are the one
// place where an encoding change is indistinguishable from tampering: rewrite a key
// name, reorder a field or format a timestamp differently and every published
// checkpoint reports "the file was modified after it was published". The signature
// itself is pinned too, because it makes the dependency on the exact canonical bytes
// explicit rather than implied.
//
// The checkpoint FILE bytes are usually written by a released binary and verified
// later by an auditor's machine running another one, so its JSON shape is pinned
// separately from the signature preimage.

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/EdisonJwa/newCloud/internal/golden"
)

// fixedSigner is a known Ed25519 key, so the signature fixture is reproducible.
func fixedSigner() *Signer {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	return &Signer{priv: ed25519.NewKeyFromSeed(seed)}
}

func goldenCheckpoint() Checkpoint {
	return Checkpoint{
		Day: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		// Fixed 32-byte values, not random: the fixture is about encoding, not about
		// which chain happened to be published.
		Head:         strings.Repeat("ab", 32),
		Count:        1234567890123,
		PublishedAt:  time.Date(2026, 11, 2, 3, 4, 5, 123456789, time.UTC),
		PreviousHead: strings.Repeat("cd", 32),
	}
}

// TestGoldenCheckpointCanonicalBytes pins the signature preimage, including the
// nine-digit nanosecond layout and struct field order.
func TestGoldenCheckpointCanonicalBytes(t *testing.T) {
	cp := goldenCheckpoint()
	body, err := cp.canonical()
	if err != nil {
		t.Fatalf("canonical: %v", err)
	}
	golden.Assert(t, "auditverify-checkpoint-canonical.json", body)

	// A first checkpoint has no previous_head_hex. omitempty must keep omitting it;
	// publishing the empty string instead would change the signed bytes.
	first := goldenCheckpoint()
	first.PreviousHead = ""
	firstBody, err := first.canonical()
	if err != nil {
		t.Fatalf("canonical (first checkpoint): %v", err)
	}
	golden.Assert(t, "auditverify-checkpoint-canonical-first.json", firstBody)
}

// TestGoldenCheckpointSignature pins the Ed25519 signature over the canonical bytes,
// plus the public key an auditor is given.
func TestGoldenCheckpointSignature(t *testing.T) {
	s := fixedSigner()
	golden.Assert(t, "auditverify-public-key.b64", []byte(s.PublicKeyBase64()))

	cp := goldenCheckpoint()
	sig, err := s.Sign(cp)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	golden.Assert(t, "auditverify-checkpoint-signature.b64", []byte(sig))

	cp.Signature = sig
	if err := VerifySignature(s.PublicKey(), cp); err != nil {
		t.Fatalf("the pinned signature does not verify under this runtime: %v", err)
	}

	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	if len(raw) != ed25519.SignatureSize {
		t.Fatalf("signature is %d bytes, want %d", len(raw), ed25519.SignatureSize)
	}
}

// TestGoldenCheckpointFile pins the JSON document FileAnchor writes: struct field
// order, two-space indentation, RFC 3339 timestamps as time.Time marshals them, and
// the trailing newline.
func TestGoldenCheckpointFile(t *testing.T) {
	s := fixedSigner()
	cp := goldenCheckpoint()
	sig, err := s.Sign(cp)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	cp.Signature = sig

	raw, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		t.Fatalf("marshal checkpoint: %v", err)
	}
	// FileAnchor writes append(raw, '\n').
	golden.Assert(t, "auditverify-checkpoint-file.json", append(raw, '\n'))

	// The pinned file must still parse and verify.
	var back Checkpoint
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal checkpoint file: %v", err)
	}
	if err := VerifySignature(s.PublicKey(), back); err != nil {
		t.Fatalf("checkpoint file did not round-trip its signature: %v", err)
	}
}

// TestGoldenPublicKeyHasFixedLength guards the fixture above from becoming a
// tautology if key derivation were ever changed: the key must remain a 32-byte
// Ed25519 public key in standard base64.
func TestGoldenPublicKeyHasFixedLength(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(fixedSigner().PublicKeyBase64())
	if err != nil {
		t.Fatalf("decode public key: %v", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		t.Fatalf("public key is %d bytes, want %d", len(raw), ed25519.PublicKeySize)
	}
}
