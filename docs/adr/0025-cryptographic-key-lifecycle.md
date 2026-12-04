# ADR-0025: Cryptographic key lifecycle

- **Status:** Proposed
- **Date:** 2026-12-04
- **Implementation status:** This is a proposal. No key identifiers, versions or rotation exist yet beyond the SFTP pin and the single audit signing key.
- **Related:** ADR-0001 (scope), ADR-0026 (audit signatures), ADR-0028 (release authenticity), PQC D3

## Context

The product has five cryptographic key domains and no common lifecycle: ticket master secrets,
mount-credential encryption (AES-256-GCM), audit anchor signing (Ed25519), a future evidence-renewal
signing key, and future release-signing keys. Keys have no identifiers, versions, rotation procedure
or compromise story. `internal/auditverify/sign.go` also accepts a private key by taking the last 32
bytes of DER, which is not key parsing. The mandate is to fix lifecycle without building a general
cryptography framework.

## Decision

1. **Purpose-specific key handling.** Each domain has its own keys, custody, activation and
   retirement. No key is shared across purposes. A trusted key record binds: identifier (128-bit
   random, lowercase hex), algorithm, purpose, scope (deployment or publisher), allowed use, state
   (preload/active/verify-only/retired/revoked), and not-before/not-after.
2. **Every protected format is versioned** and carries an explicit algorithm identifier (or suite)
   and key identifier. Unknown versions, identifiers or algorithms fail closed. No dynamic algorithm
   negotiation, no trying every key.
3. **Ticket secrets.** One active minting secret plus a bounded verify-only set. New key preloaded on
   every verifier before the mint switches. Token format:
   `v2.hmac-sha256.<kid>.<purpose>.<body>.<tag>`, HMAC over a canonical header and the existing
   length-prefixed claims, with the caller's expected purpose and constant-time verification. The
   exact legacy three-field format selects one configured legacy key and ends at a trusted absolute
   cutoff derived from the last confirmed v1 issuance and the longest deployed ticket lifetime, not
   from app-password or SCIM guesses (app passwords are independent stored SHA-256 tokens; SCIM is
   inert).
4. **Mount credentials.** Add format/algorithm/key-id columns beside `secret_enc`; allocate the mount
   UUID before sealing; authenticate a domain label, format, algorithm, key id, mount UUID, scheme,
   endpoint and username as GCM additional data. Edits to bound fields reseal atomically. Reject
   authentication failures before dialing. Legacy rows are migrated with the one configured legacy
   key via an idempotent compare-and-set; because legacy ciphertext does not authenticate identity,
   verify the inventory before binding and re-enter credentials where the mapping is suspect. A
   cutoff outside the row prevents reopening the legacy path after retirement.
5. **Audit and renewal keys** are offline-capable, independently generated, and distributed to
   verifiers through a separate trust channel before activation. Public keys and historical
   authorization records are retained. A lost signer is a publication gap; a suspected compromise
   makes the affected interval suspect until corroborated.
6. **Release keys** are isolated from repository, build and publish credentials; each algorithm has
   its own pair; revocation happens through an independent channel and names affected releases.
7. **Recovery material** is stored encrypted and separately from the protected data, and recovery is
   tested against an authenticated key inventory. Trusted policy versions move forward, including
   after a restore.

## Alternatives

- **One-key hard switch.** Cheaper to operate, but it interrupts tickets and mount access at every
  rotation and has no compromise story.
- **Try-every-key verification.** Ambiguous selection and makes retirement unenforceable.
- **A general KMS/crypto framework.** Rejected: the product has five concrete domains, not an
  arbitrary key-management surface.

## Consequences

Overlap windows and an explicit recovery burden, in exchange for rotatable keys and bounded blast
radius. A ticket minted under an old key remains verifiable for its lifetime; after the cutoff it is
rejected, which may force reauthentication on sites with lifetimes beyond the migration cap.

## Migration

Readers support old and new formats before writers emit new ones. Legacy mount rows are resealed in
an idempotent transaction that updates ciphertext and metadata together. Ticket cutoff is computed
from observed issuance. Backups taken before rotation require the retired keys to restore, so retired
keys are retained in recovery custody for the documented backup horizon.

## Verification

Primitive vectors (RFC 8032, FIPS 204 for the signature work; NIST HMAC/GCM vectors here), unknown
kid/algorithm, malformed and truncated tokens, purpose confusion, key rotation with preload,
compromise drill, legacy cutoff, mount reseal with identity binding, restore of an older backup then
migration, and constant-time verification. Independent cryptography review before activation.
