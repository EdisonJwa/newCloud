# ADR-0026: Dual-signature audit checkpoints

- **Status:** Proposed
- **Date:** 2026-12-04
- **Implementation status:** This is a proposal. Current checkpoints are Ed25519-only; see ADR-0027 for renewal.
- **Related:** ADR-0025, ADR-0027, PQC D2 / PQC-B

## Context

Every daily audit checkpoint is signed with one Ed25519 key, with no key id, format version or
policy. Shor forges Ed25519 outright, and an archive that must remain evidentially useful for years
is exactly the long-lived data that needs a post-quantum signature. The verifier (`audit verify`)
also accepts anchors without a public key and verifies with only the currently configured signer,
and the signing-key parser takes the last 32 DER bytes as a seed.

## Decision

1. **Additive v2 checkpoint format.** Both Ed25519 and ML-DSA-87 sign the same domain-separated
   canonical bytes. Those bytes bind: format version, signature suite and policy ids, both algorithm
   and key ids in fixed order, chain UUID, checkpoint sequence and UTC day, publication time, head
   hash, event count, and the digest of the preceding checkpoint file.
2. **Freeze the encoding with fixtures** before publishing: field order, bounds, canonical JSON
   bytes, and cross-implementation vectors (RFC 8032 and NIST FIPS 204 ACVP). The encoding is part of
   the evidence, not an implementation detail.
3. **No v1-compatible `signature` field on v2 checkpoints.** The v2 Ed25519 signature covers the v2
   preimage; copying it into a v1 field cannot make a stripped checkpoint verify. A strict verifier
   requires **both** signatures, and stripping all v2 fields leaves no valid v1 signature.
4. **Historical bytes are never rewritten.** Old checkpoint files and audit events stay byte-for-byte
   intact and remain verifiable with Ed25519. A trusted, independently provisioned policy binds the
   chain id, first v2 day/sequence, and the exact legacy files eligible for historical verification
   (pinned digests or an authenticated inventory). Verification policy comes from trusted
   configuration/authenticated transition evidence, never solely from checkpoint fields.
5. **Distinct outcomes.** Report legacy-Ed25519 verification, strict dual verification, and
   unsigned chain comparison separately, including in machine-readable output. A new signature does
   not retroactively prove existence.
6. **Strict key parsing.** Accept a single `PRIVATE KEY` PEM block containing a fully consumed
   Ed25519 PKCS#8 document, validate the RFC 8410 algorithm identifier and absent parameters, reject
   trailing data/extra blocks/wrong algorithms. Keep an explicit importer for legitimate 32-byte
   base64/hex seeds, requiring a match against the independently recorded public key. Historical
   verification needs the historical public key even when the private file fails strict parsing.
7. **Publication.** Provision worker, online CLI and offline CLI with trusted policy before enabling
   the writer. Publish both signatures atomically with create-if-absent semantics and idempotent
   retry; fail strict publication if either signer is unavailable. The current same-day replacement
   and verify-with-current-signer-only behaviour must change.
8. **Independent keys per purpose** (ADR-0025): audit signing, evidence renewal and release signing
   use different pairs and trust channels.

## Alternatives

- **Keep a v1-valid signature on new checkpoints.** Preserves old-reader compatibility but lets those
  readers accept a stripped new checkpoint; rejected for a fail-closed transition.
- **ML-DSA only.** Departs from D2 and removes a currently verifiable classical signature.
- **Rewrite old checkpoints.** Prohibited: it destroys the evidence it claims to protect.

## Consequences

Old CLI verifiers can read historical files but cannot verify v2 checkpoints; that is stated in the
release notes. Signature size grows (ML-DSA-87), which is acceptable at one checkpoint per day.
Rollback to a pre-v2 binary is safe for reading history but not for verifying new checkpoints.

## Migration

Ship the verifier with the trusted policy and both public keys first, then enable the writer on a
cutover day recorded in policy. Historical eligibility is pinned by digest. The first v2 checkpoint
binds the last v1 checkpoint digest, so the transition itself is in the evidence.

## Verification

Official vectors; malformed/oversized PEM and DER; algorithm substitution; key-id substitution;
stripping all v2 fields; replaying an older signed checkpoint; mixed-version verification; offline
verification; rotation and compromise drill; real anchor transport; performance of signing and
verification; independent cryptography reviewer approval.
