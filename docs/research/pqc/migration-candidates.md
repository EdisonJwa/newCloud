# Migration candidates — newCloud, 2026-12-04

Six candidate workstreams, each evaluated on benefit, cost, compatibility, performance, and the
decision that has to be made before the work starts (or before it becomes a one-way door).

Nothing here is a plan to implement. This is a research evaluation: what each option would buy, what
it would cost, and which choices are expensive to defer. Reference IDs point at
[cbom.md](cbom.md) mechanisms (BOM-xx) and [threat-model.md](threat-model.md) threats (T-xx).

## 0. The single constraint that shapes all six

Every artefact this project publishes is either consumed by a verifier it does not control (an
auditor running `newcloud audit verify-anchors` against checkpoints already on disk) or is stored in a
form that cannot be rewritten without destroying its evidentiary value (the audit chain, the prune
archives). So each candidate below is judged on whether it can be delivered *additively*:

| Property | Requirement |
| --- | --- |
| Existing checkpoint files | must keep verifying exactly as they do today, byte for byte |
| Existing audit rows | must never be re-sealed or re-hashed |
| Existing tokens | must verify during any rotation overlap |
| Existing ciphertexts | must open after a key-management change |
| Existing releases | must remain verifiable by whatever they were signed with, if at all |

If a candidate cannot meet that bar, the answer is a second field or a second artefact, not a format
change in place. The repository already demonstrates the pattern: `audit.Event.HashVersion` exists so
that a chain spanning a preimage change still verifies event by event, each row against the rules in
force when it was written (BOM-04).

## 1. Summary

| ID | Candidate | Addresses | Code change | External blocker | Earliest decision |
| --- | --- | --- | --- | --- | --- |
| MC-A | Hybrid PQC TLS and SSH key establishment | T-01, T-02, T-03, T-06 | none | proxy/PG/peer versions | now — documentation and minimum versions |
| MC-B | Versioned audit signatures (ML-DSA, dual) | T-04, T-10 | yes, additive | Go 1.27 floor | now — scheme and parameter set |
| MC-C | Evidence renewal without rewriting records | T-10 | yes, additive | none | now — cadence and key custody |
| MC-D | Crypto policy and key lifecycle | T-11, and a precondition for B/C/E/F | yes, additive | none | **first** — identifier scheme |
| MC-E | Release authenticity and signed manifests | T-08 | CI only | none | now — scheme shared with B |
| MC-F | Optional app-managed encryption / KMS | T-07 | yes, new surface | none | later — but scope it now |

Read the "earliest decision" column as a deadline, not a start date. Three of the six decisions are
cheap now and expensive after the first artefact of the relevant kind exists in the wild.

## 2. MC-A — Hybrid PQC TLS and SSH key establishment

### Benefit

Removes harvest-now-decrypt-later from every transport the product uses, which is the only quantum
threat that is already being exploited in the only way it can be exploited today (record and wait).

The coverage is uneven and the unevenness is the interesting part:

| Leg | Current state | What MC-A adds |
| --- | --- | --- |
| Browser to proxy | Caddy 2.10+ negotiates `x25519mlkem768` by default; neither Caddyfile overrides curves | nothing technical — verification and a documented minimum version |
| Binary to S3, WebDAV, SMTP, Elasticsearch, IdP | Go 1.24+ clients offer X25519MLKEM768 by default; 1.26+ also offers the NIST-curve hybrids | nothing technical — per-endpoint verification |
| Binary to PostgreSQL | pgx builds an empty `tls.Config`, so Go's defaults apply (BOM-11) | server-side `ssl_groups` and TLS 1.3 |
| Binary to SFTP | `mlkem768x25519-sha256` is first in x/crypto v0.58.0's default KEX list (BOM-02) | nothing technical — and it does not authenticate the host either way |

That table is the finding: for a Go binary built with a modern toolchain, hybrid key establishment is
already the default on both ends it controls. The work is documentation, version floors, and a way to
tell whether the negotiated group is what you think it is.

### Cost

Small and almost entirely outside this repository.

- Document a minimum proxy version (Caddy 2.10, or nginx on OpenSSL 3.5+) in the deployment guide.
- Document a minimum PostgreSQL version for hybrid database TLS (18, built against OpenSSL 3.5+), and
  note that managed offerings and proxies in between may not support it at all.
- Add an external verification step to the deployment checklist, because no component in the chain
  reports the negotiated group in a log (Caddy issue #8065 is open; OpenSSH 10.1+ at least warns).
- Optionally, a startup warning when the deployment's own configuration contradicts hybrid use — but
  the binary cannot see the proxy's configuration, so this is limited to what it can observe about its
  own outbound configuration.

### Compatibility

Hybrid groups are designed to be negotiated, not mandated: the client offers them first and falls back
if the server does not list them. That is also the failure mode — a silent fallback. Two concrete
compatibility costs:

1. **ClientHello growth.** Adding an ML-KEM key share grows the ClientHello by roughly 1.2-1.5 KB. Go
   1.27's issue tracker records middlebox drops and retransmission timeouts traced to this
   (golang/go issues 82553, 81199, 79626). Deployments behind inspection appliances can fail to
   connect at all rather than falling back — a worse outcome than a downgrade, because it is a visible
   outage with an obscure cause.
2. **TLS 1.3 only for the NIST-curve hybrids and for PostgreSQL's `ssl_groups`.** A deployment pinned
   to TLS 1.2 for a legacy client cannot get the property on that leg.

### Performance

ML-KEM-768 is cheap: the key share is 1184 bytes, and encapsulation and decapsulation are in the
tens-of-microseconds range on current server hardware — small next to the signature verification and
network round trip already in a handshake. The measurable cost is bandwidth and middlebox tolerance,
not CPU. For SSH, the same holds: the mount path already pays it today with no observed problem.

No numbers in this document are measured on this repository's hardware; they are order-of-magnitude
statements from published implementation data, and should be confirmed by measurement before anyone
cites them as capacity planning.

### Decisions that must be made EARLY

- **A minimum proxy version, stated as a requirement.** Without it, "we support PQC TLS" is a claim
  about the source code, not about any deployment.
- **Whether to forbid a `tls { curves }` override** in the reference Caddyfiles, or to leave the option
  open and document the consequence. My recommendation is to leave it open but to state that
  overriding curves removes the property, because a hardening guide that pins curves for
  compatibility is the most likely way this is lost.
- **Whether PostgreSQL 18 is a supported minimum**, or whether hybrid database TLS is documented as
  best-effort. This is a support-matrix decision, not a code decision.
- **Whether ClientHello growth needs an escape hatch.** If a deployment hits middlebox failure, the
  operator's only lever is `GODEBUG=tlsmlkem=0` on the proxy, which is a downgrade. That should be a
  documented, deliberate action rather than a debugging discovery.

### What this does not buy

Hybrid key exchange gives quantum-resistant **confidentiality, not authentication** (T-05). The
certificate chain over the same connection is RSA or ECDSA, still forgeable, and nothing in MC-A
changes that. And for SFTP at committed HEAD, a post-quantum key exchange to a host whose key is not
checked is a confidential conversation with whoever answered (T-09). An uncommitted P0 pinning change in
the working tree removes that blindness, but MC-A still supplies no trust anchor for the fingerprint it
records — which is why the change belongs to MC-D's lifecycle work rather than to this candidate.

## 3. MC-B — Versioned audit signatures with ML-DSA, or reviewed dual signatures

### Benefit

Restores the audit product's central claim for the long horizon: that a published checkpoint was
produced by someone holding the signing key, and cannot be forged by anyone who does not.

Today a single Ed25519 key signs every checkpoint, Shor's algorithm forges it outright, and the key
cannot be rotated, versioned, or retired (BOM-05). The practical loss is T-04: a signature stops being
proof, and the question "was this the record that was published" becomes unanswerable — the loss is
evidentiary rather than operational, which is exactly the loss an audit-first product cannot absorb.

### Cost

Moderate, and mostly in the toolchain rather than the cryptography.

- A Go 1.27 floor, because `crypto/mldsa` does not exist before it (MC-B is the only candidate with a
  hard external blocker — see dependency-readiness.md §2.2).
- New signer and verifier paths, a second configuration field for the ML-DSA key, and a key-generation
  mode for `anchor-keygen`.
- Two keys to generate, distribute, protect, and eventually retire — the key-management burden roughly
  doubles during the transition.
- A verifier that reports which signatures it checked, so "verified" never silently means
  "Ed25519 only".

### Compatibility

The design constraint that decides the shape:

`auditverify.VerifySignature` **refuses** checkpoints with no `signature` field. Old verifiers
therefore require the Ed25519 signature to remain present and valid. A switch to ML-DSA in the
existing `signature` field would make every previously published checkpoint unverifiable by the new
code unless it retains Ed25519 verification — which is dual verification with extra steps and a worse
format. So:

| Option | Old files verify | New files verify under old verifier | Verdict |
| --- | --- | --- | --- |
| Switch `signature` to ML-DSA | only with a compatibility branch | no | rejected |
| Dual: keep `signature`, add `signature_ml_dsa` + `sig_alg` | yes, unchanged | yes, but Ed25519 only | **preferred** |
| New checkpoint version with both, in a new directory | yes | no (file not found / unparsed) | rejected — splits the anchor set |

The middle row works because Go's JSON decoder ignores unknown fields: an older `verify-anchors` reads
a dual-signed checkpoint, verifies the Ed25519 signature, and passes. It does not check the new
signature and cannot know it exists. That is acceptable only if the new tooling makes the distinction
visible — an auditor must be able to tell "verified against both" from "verified against Ed25519
only", or the transition creates a false sense of assurance.

Sizes are trivial and worth stating once: ML-DSA-65 has a 1952-byte public key and a 3309-byte
signature (`crypto/mldsa`, Go 1.27), about 4.4 KB base64 — one checkpoint per day, so roughly 1.6 MB
per year of extra anchor data. ML-DSA-44 and ML-DSA-87 are 1312/2420 and 2592/4627 bytes respectively.

### Performance

Irrelevant to the product. Signing and verifying one checkpoint per day is a single operation; ML-DSA
signing and verification are sub-millisecond to low-millisecond and dwarfed by the filesystem write
and the existing chain walk. `audit verify` walks every event with SHA-256, which is a far larger cost
than any signature check added on top.

### Decisions that must be made EARLY

- **Dual or switch.** Dual, for the reason above. Deciding this after the first ML-DSA-only checkpoint
  is published means either an unverifiable file or a compatibility branch forever.
- **Parameter set.** ML-DSA-65 is the conventional choice for a signing key with a multi-decade
  evidence role; ML-DSA-87 costs another ~1.3 KB per signature and is defensible for the same reason.
  ML-DSA-44 is not appropriate for archival evidence.
- **Whether the Ed25519 signature remains mandatory indefinitely** or is retired after a published
  cut-off date. My recommendation is to keep it mandatory for the lifetime of the format: it costs one
  verification and it preserves the "old tool, old file" property that makes the evidence usable
  by third parties.
- **Whether the transition is coordinated with MC-E.** Both need a signature scheme choice, and
  choosing twice is how a project ends up with two key-management stories, two custody procedures, and
  two answers to "what do we do when this algorithm is deprecated".

### What this does not buy

It does not protect against an attacker who holds the new key, and it does not make a lost key
recoverable. The package's own notes are explicit that a signature proves nothing against the holder
of the signing key — which is why the key must not live beside the anchors, and why MC-D matters.

## 4. MC-C — Historical audit verification and evidence renewal, without rewriting records

### Benefit

Makes the evidence survive the *algorithm*, not just the attacker.

Today, verification of a 2026 checkpoint in 2040 requires: the Ed25519 implementation still existing,
the public key still being available and believed to be the right one, and the algorithm still being
considered sound. The third is what a quantum computer removes. MC-C adds a signed statement, made
while the old algorithm is still trusted, that binds a set of published checkpoints and their digests.
An auditor then has two independent things to check: the original checkpoint chain, and a renewal
artefact that attests to the set under an algorithm expected to outlive it.

It is deliberately *not* a re-signing of history. No checkpoint file is modified, no audit row is
touched, no chain is recomputed.

### Cost

Low to moderate.

- One new artefact format and one new verifier subcommand or flag.
- An operational cadence — renewal is recurring, not a one-time migration, because the renewal itself
  has to be renewed.
- Key custody for the renewal key, which may be the same key as the checkpoint key (simplest) or a
  separate one (better separation, more burden).

### Compatibility

Fully additive by construction:

| Item | Change |
| --- | --- |
| Existing checkpoint files | none |
| `VerifySigned` / `VerifyCheckpointSet` | none |
| `newcloud audit verify-anchors` | unchanged behaviour; a new flag or subcommand adds renewal checking |
| Prune archives | none — `LoadFile` already verifies them independently |
| Anchors directory layout | a second file type alongside the per-day files |

The one design question with compatibility consequences: the renewal artefact must name checkpoints
by *filename and digest*, not by mutating them, or it stops being verifiable against what was actually
published.

### Performance

Negligible. A set digest over N files is N SHA-256 passes; even a decade of daily checkpoints is a few
thousand small files.

### Decisions that must be made EARLY

- **Cadence.** Annual is defensible for a self-hosted product; every five years is too slow to be
  useful if an algorithm falls early. Decide before the first renewal, because the cadence is what
  tells an auditor whether a missing renewal is a finding.
- **What the renewal attests to.** My recommendation: the sorted set of (checkpoint filename, SHA-256),
  the newest head, and the newest count — enough to bind the whole PreviousHead chain without
  duplicating it.
- **Who holds the renewal key.** The same operator role as the anchor key is simplest and weakest; an
  offline key used only at renewal time is stronger and needs a documented custody procedure.
- **Whether the renewal is signed by Ed25519 now and ML-DSA later.** Yes to both, in that order: an
  Ed25519-signed renewal today is strictly better than nothing, and a dual-signed one later inherits
  the same additive pattern as MC-B.

## 5. MC-D — Crypto policy and key lifecycle

### Benefit

Bounds the blast radius of every key in the system, and is the precondition that turns the other five
candidates from one-way doors into reversible changes.

The gaps are uniform and each is a different-shaped version of the same problem:

| Key | Gap | Consequence |
| --- | --- | --- |
| Ticket master secret | no key ring, no `kid` | rotation invalidates every session, share cookie, download URL and verification link at once, so it is never done (BOM-08) |
| Mount credential key | no version in the row, no AAD | one key for all mounts; a row swapped between mounts decrypts; rotation is an out-of-band re-encryption project (BOM-06) |
| Anchor signing key | no `kid`, no expiry, no second key | cannot be retired, cannot be dual-signed without touching the format (BOM-05) |
| Release signing key | does not exist | the fix inherits the same problem (BOM-13) |

### Cost

Design work plus additive format fields; no cryptographic implementation.

- A key-identifier scheme used consistently across tickets, mount credentials, checkpoints and release
  signatures.
- For tickets: a key ring (list of `(kid, secret)`), a `kid` claim in the token body, verification
  trying the named key and falling back to the ring during overlap, and a documented overlap window.
- For mount credentials: a `key_version` **column** on the mount row rather than a byte prefix in the
  ciphertext. This matters — the existing ciphertext is `nonce || ciphertext || tag` with a random
  12-byte nonce, so any in-band version marker risks colliding with a valid nonce. Keeping the version
  in metadata is unambiguous, and adding the mount id as AAD is then a per-row opt-in.
- For checkpoints: `sig_alg` and `key_id` fields alongside the existing signature (MC-B).
- Runbooks: who rotates, when, how an operator proves a rotation happened, and how old artefacts remain
  verifiable.

### Compatibility

Additive in every case, with one genuine tension: a `kid` in a token body changes the body encoding,
and every existing token has no `kid`. The token format already carries a version label in the
derivation (`newcloud/v1/`), which allows a v2 body with a `kid` to coexist with outstanding v1
tokens; verification must accept both for the length of the longest token lifetime (90 days for app
passwords, shorter for sessions and download URLs).

For mount credentials, old rows keep opening under the legacy path until re-sealed; the version column
defaults to the legacy value, so nothing has to be rewritten to deploy the change.

### Performance

Immeasurable. A map lookup for a `kid`, one extra byte of AAD, and one extra JSON field.

### Decisions that must be made EARLY

- **The identifier scheme itself.** A stable string (`kid`) versus a numeric version; who mints them;
  whether they are random or derived. Changing this after keys exist is a migration.
- **Rotation cadence per key class.** Tickets can rotate on a schedule (say quarterly) with a 90-day
  overlap; the anchor key should rotate on algorithm change, not on a calendar; the mount key should
  rotate on staff change and on a schedule, but only once the re-seal path exists.
- **Whether rotation requires a restart.** Today every key is loaded once at startup, so a rotation
  without restart requires either a reload path or an accept-both-keys window. The latter is far
  cheaper and is what the overlap argument already implies.
- **Whether policy is documented or enforced.** A documented policy with a scheduled job that warns is
  proportionate; enforcement in code is a larger change and should not be assumed.

## 6. MC-E — Release authenticity and signed manifests

### Benefit

Closes the highest-leverage attack in the model (T-08), which is also the only one available today with
no quantum computer: whoever can write to the release page, or to a mirror an operator downloads from,
can replace the binary, recompute `SHA256SUMS`, regenerate the SBOM, and nothing detects it.

The current artefact set is checksums plus SBOM plus version-string checks. All three are properties of
the bytes the attacker chose.

### Cost

Small in code, non-trivial in key custody.

| Option | Cost | Notes |
| --- | --- | --- |
| Sigstore/cosign keyless | CI-only, no long-lived key | transparency log is the real benefit; the signing identity is OIDC-bound to the workflow. Currently ECDSA P-256, so quantum-vulnerable — but the log makes retroactive substitution detectable |
| Detached signature over `SHA256SUMS` (minisign/GPG) | a long-lived key and a verification doc | simplest; the key is the problem, and if it is Ed25519 it inherits T-04 |
| Detached ML-DSA signature over `SHA256SUMS` | Go 1.27 floor, a long-lived key, new tooling | consistent with MC-B if the scheme is shared; no ecosystem support for verification yet, so operators would need a new tool |
| Signed Git tag plus reproducible builds | process, not code | orthogonal and complementary; out of scope for a research note |

### Compatibility

Fully additive: `SHA256SUMS` and `sbom.cdx.json` stay exactly as they are, and a new artefact sits
beside them. Whatever verification procedure is documented has to work for an operator who has only a
shell and a downloaded file.

One real compatibility issue: there is currently **no workflow that pushes a container image at all**
(BOM-13). Signing an image that nobody publishes is meaningless, so the container part of this
candidate is conditional on deciding to publish one.

### Performance

None. A signature over a few hundred bytes, once per release.

### Decisions that must be made EARLY

- **Scheme, shared with MC-B.** If the project ends up signing checkpoints with ML-DSA and releases
  with Ed25519, it has two stories to maintain and two answers to "what happens when this breaks". One
  scheme, one custody model, one verification document is the cheaper end state.
- **Keyless versus key-based.** Keyless removes the long-lived key entirely, at the cost of depending
  on a hosted transparency log and an OIDC identity. For a self-hosted product whose operators verify
  offline, a key-based detached signature may be the more useful artefact even though it is the weaker
  system.
- **Whether to publish a container image.** If yes, the image build should be part of this decision,
  not bolted on later; if no, say so and stop implying the image is a supported artefact.

## 7. MC-F — Optional application-managed encryption and KMS

### Benefit

Closes the plaintext-copy gap: `pg_dump` output and the WAL archive are unencrypted today, and both
contain password hashes, sealed mount credentials, the full audit log and user metadata (BOM-12). The
dump is the longest-lived copy of the data and the one least likely to be re-encrypted later.

It also gives a KMS path, which is the precondition for any future envelope-encryption story (mount
key wrapping, per-tenant keys, customer-managed keys) if the product ever needs one.

### Cost

The largest of the six, by a wide margin.

- A new configuration surface (KMS endpoint, key id, or an offline wrapping key), with validation and
  refusal semantics consistent with the rest of the config.
- Key wrapping and unwrapping, and therefore a decrypt path that must exist outside the server —
  because a backup that can only be restored by the server that produced it is not a backup.
- Backup script changes, restore-drill changes, and documentation of the recovery procedure under
  stress, which is the only time it matters.
- If the WAL archive is included, the archive_command changes from a bare `cp` to something that
  encrypts, which has to be robust to partial writes and to the archive_timeout cadence.

### Compatibility

Additive if the format is standard: an age or GPG recipient wrapped by a KMS data key, rather than a
bespoke container. This is the one candidate where "avoid proprietary constructions" is not a
preference but a requirement, because the decrypt tool has to exist when the server does not.

Existing backups stay as they are and remain restorable by the old procedure; the new procedure applies
to dumps produced after the change, and the manifest already records enough to tell which is which.

### Performance

I/O-bound and negligible relative to `pg_dump --compress=9`. AES-256-GCM throughput is far above disk
throughput; the cost is one more pass over the stream, not a CPU bottleneck. For the WAL archive it is
worse relatively — small files, frequent writes — which is an argument for encrypting the dump first
and treating the WAL archive as a second phase.

### Decisions that must be made EARLY

- **Whether this is a product feature or an operator recipe.** The cheapest correct answer may be a
  documented recipe (encrypt the dump with age/GPG to a KMS-held key; keep restic's own encryption for
  blobs) rather than code. Deciding this early prevents building a configuration surface nobody asked
  for.
- **Whether mount keys are wrapped under the same KMS.** If yes, the KMS becomes a startup dependency
  for every mount operation, which is a significant availability decision.
- **Whether the WAL archive is in scope at all.** It is the copy most likely to be overlooked and the
  one whose encryption is most invasive; a deliberate exclusion with a recorded reason is better than
  a half-finished inclusion.

## 8. Sequencing

| Order | Candidate | Why here |
| --- | --- | --- |
| 1 | MC-D (identifier scheme and rotation design) | it is the shape every other candidate has to fit into |
| 2 | MC-A (documentation, minimum versions, verification step) | zero code, immediate benefit, and it stops being possible to lose by accident |
| 2 | MC-E (release signing) | independent of everything, and it closes the largest expected-loss gap |
| 3 | MC-B (dual signatures) | needs the Go 1.27 floor and the scheme decision from MC-D |
| 3 | MC-C (evidence renewal) | needs a scheme decision; can ship with Ed25519 first and add ML-DSA in step |
| 4 | MC-F (backup encryption) | largest surface, no dependency on the others, and only worth doing once the scope question is answered |

MC-A and MC-E have no dependency on the rest and can proceed in parallel. MC-B and MC-C are where a
deferred decision becomes expensive, because their outputs are published artefacts that other people
keep.

## 9. Consolidated early decisions

| # | Decision | Blocks | Cost of deferring |
| --- | --- | --- | --- |
| D1 | Raise the Go floor to 1.27 (go.mod, three workflows, Dockerfile) | MC-B, go-jose v4.1.8, SSH ML-DSA | every ML-DSA option stays unavailable in released binaries |
| D2 | One signature scheme and parameter set for all evidence and releases | MC-B, MC-C, MC-E | two key-management stories, two custody procedures, two migration paths |
| D3 | Key identifier and rotation scheme | MC-B, MC-C, MC-D, MC-E, MC-F | keys that accumulate artefacts and cannot be retired |
| D4 | Minimum supported proxy and PostgreSQL versions | MC-A | "PQC TLS" stays a claim about source code, not deployments |
| D5 | Backup encryption: product feature or documented recipe | MC-F | a plaintext dump strategy ossifies into the restore procedure |
| D6 | Whether FIPS mode is ever a requirement | MC-B, MC-D, and the KDF choice | crypto/mldsa and Argon2id are both unavailable under FIPS module v1.0.0, so a late FIPS requirement invalidates earlier choices |
| D7 | Confirm E2EE remains a non-goal | nothing technical | scope creep into a product the architecture does not support |

## 10. Explicitly not proposed

- **No replacement of SHA-256, AES-256-GCM, HMAC-SHA256 or Argon2id.** Each retains roughly 128-bit
  quantum security; replacing them would add implementations and failure modes while removing no
  realistic risk (BOM-17 in the CBOM).
- **No bespoke KEM, signature scheme, or "quantum-resistant" wrapper around a classical primitive.**
  Every option above is a FIPS 203/204 construction or an IETF hybrid draft.
- **No rewriting of historical audit records, checkpoint files, or prune archives.**
- **No encryption product pretending to be end-to-end encrypted.** The server reads bytes to scan,
  index and serve them; E2EE remains a product non-goal unless the Project Owner changes it.
- **No implementation in this workstream.** These are candidates for a decision, not a backlog of
  commits.

## 11. Sources

- FIPS 203/204/205 (published 2024-08-13): https://csrc.nist.gov/pubs/fips/203/final ,
  https://www.nist.gov/news-events/news/2024/08/nist-releases-first-3-finalized-post-quantum-encryption-standards
- NIST IR 8547 final (2026-10-27):
  https://www.nist.gov/news-events/news/2026/10/nist-report-provides-guidelines-transition-post-quantum-cryptography
- RFC 10024 (PQ/T hybrid key agreement for TLS 1.3, August 2026):
  https://datatracker.ietf.org/doc/rfc10024/
- RFC 10042 (PQ/T hybrid key exchange for SSH, Informational, August 2026):
  https://www.rfc-editor.org/info/rfc10042/
- RFC 9964 (ML-DSA in JOSE and COSE); go-jose v4.1.8:
  https://github.com/go-jose/go-jose/releases/tag/v4.1.8
- Go release notes and API files: https://go.dev/doc/go1.26 , https://go.dev/doc/go1.27 ,
  https://pkg.go.dev/crypto/mlkem , https://pkg.go.dev/crypto/mldsa
- ClientHello growth and middlebox interference: https://github.com/golang/go/issues/82553 ,
  https://github.com/golang/go/issues/81199 , https://github.com/golang/go/issues/79626
- Caddy post-quantum defaults and the missing KEX log field:
  https://postquantum.report/guides/caddy , https://github.com/caddyserver/caddy/issues/8065
- PostgreSQL 18 `ssl_groups` with OpenSSL 3.5: https://goodtls.com/postgresql
