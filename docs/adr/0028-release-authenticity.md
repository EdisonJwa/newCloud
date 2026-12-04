# ADR-0028: Release authenticity

- **Status:** Proposed
- **Date:** 2026-12-04
- **Implementation status:** This is a proposal. `SHA256SUMS` is unsigned today.
- **Related:** ADR-0025, ADR-0026, PQC-D

## Context

A release publishes binaries, `SHA256SUMS`, and a CycloneDX SBOM. Nothing is signed. `SHA256SUMS`
detects corruption, not who produced the artifact: anyone able to write the release page can replace
both the binary and its checksum. The build workflow also runs and publishes in one job, and no
container image publication exists.

## Decision

1. **Detached, dual-signed release manifest.** Keep `SHA256SUMS` for compatibility and add a
   versioned manifest whose Ed25519 + ML-DSA-87 signatures cover the exact checksum file by digest
   and bind: publisher, release channel, tag, source commit, purpose, format version, policy and key
   ids.
2. **Inventory completeness.** The manifest covers every published binary, the SBOM, a
   release-specific CBOM, and build provenance. Missing signatures or inventory entries fail strict
   verification.
3. **Trust distribution.** Verification uses an independently distributed trust bundle and an
   expected release identity, checked before executing a binary. Trusted key updates are separately
   authenticated. Release keys are isolated from repository/build/publish credentials (ADR-0025).
4. **Provenance before signing.** Generate provenance under a separately authorized builder
   identity; verify its subject digests, source, workflow and toolchain match the staged release
   before signing the inventory. Separate unprivileged build, isolated signing and publication.
   Re-verify immutable staged bytes before completing publication.
5. **Container images**, if/when publication is approved, are covered by the immutable OCI index
   digest in the dual-signed manifest plus registry-native signing by digest; a tag alone is
   insufficient.
6. **Offline verification** is a first-class command with no network dependency, and it reports
   which signatures verified and which policy was applied.

## Alternatives

- **Unsigned SHA256SUMS only (current).** Integrity against corruption, no publisher identity.
- **Sign the binary directly.** Makes multi-artifact inventories harder to bound and forces a
  verification tool per format; a detached manifest over the inventory is simpler.
- **Keyless transparency only.** Useful and complementary, but does not supply the approved
  post-quantum signature suite or offline verification on its own.

## Consequences

Publishing requires the signing environment to be available; strict publication fails rather than
emitting an unsigned release. Users gain offline, algorithm-agile verification, and old releases stay
verifiable with their Ed25519 keys.

## Migration

Publish the verification command and trust bundle before the first signed release; mark that release
in policy as the first that strict verification accepts. Keep `SHA256SUMS` unchanged for existing
consumers. The manifest format is versioned so a later suite can supersede ML-DSA-87 without
rewriting past releases.

## Verification

Official vectors; malformed manifests; missing/extra artifacts; digest mismatch; algorithm and key-id
substitution; signature stripping; verification against the wrong publisher; rotation/compromise
drill; offline verification on a clean machine; staged-release download and verification;
independent cryptography reviewer approval.
