# Post-quantum readiness — newCloud, 2026-12-04

A research-only cryptographic inventory and readiness assessment: what this system uses, what a
cryptographically relevant quantum computer would break, what the ecosystem can already carry, and
which decisions have to be made before the expensive ones become permanent.

## 1. What this set is, and what it is not

It is an inventory taken from the tree at HEAD, a threat model, a dependency readiness review, and an
evaluation of six migration candidates.

It is **not** an implementation, a design document, or a change to any runtime behaviour:

- No `.go` file was modified.
- No cryptographic construction is proposed, and no bespoke one is contemplated.
- No historical audit record, checkpoint file or prune archive is to be rewritten.
- SHA-256, AES-256-GCM, HMAC-SHA256 and Argon2id are **not** proposed for replacement. Each retains
  roughly 128-bit security against Grover, which is not a feasible target and is not projected to
  become one.

## 2. Executive summary

The headline is that this project's post-quantum posture is better than its documentation implies and
worse than its design intends, in different places.

**Better, on the wire.** Because the binary is pure Go and every build path uses `CGO_ENABLED=0`, its
outbound TLS is exactly what the Go standard library provides: X25519MLKEM768 is offered by default on
every connection the binary originates, and `golang.org/x/crypto/ssh` already prefers
`mlkem768x25519-sha256` for SFTP mounts. The reference deployment terminates inbound TLS in Caddy,
which has enabled the hybrid group by default since 2.10. In other words, hybrid key establishment is
already happening, or is one configuration step away from happening, on every leg the product uses.

**Worse, on authentication.** None of that authenticates anything. Certificates are still RSA or ECDSA,
so a future adversary can forge the origin regardless of the key exchange. At committed HEAD, SFTP
mounts pass `ssh.InsecureIgnoreHostKey()` (`internal/external/sftp.go:245`), so the mount channel has a
post-quantum key exchange to a host whose identity has never been checked; an uncommitted P0 change in
the working tree adds fingerprint pinning, but no released binary carries it. The transport is the part
that is already modern; the trust is the part that is not.

**Unaddressed, on evidence.** The audit log's tamper-evidence is sound and its hash construction is not
a migration target. But every daily checkpoint is signed with a single Ed25519 key that has no
identifier, no version, no expiry and no rotation path. Ed25519 signatures are forgeable by Shor, and
for an audit-first product that is the one quantum change that touches the core claim rather than the
transport.

**Absent, on lifecycle.** Nothing in this system rotates a key. The ticket master secret, the mount
credential key and the anchor signing key each have a blast radius of "everything, forever". Without
identifiers and an overlap window, every other migration becomes a one-way door.

**Also absent, and unrelated to quantum computers:** plaintext `pg_dump` output, a plaintext WAL
archive, and release artefacts that carry checksums and an SBOM but no signature. These are the largest
expected losses in the model today, and two of them (release signing, key custody) share a decision
with the audit-signature work.

## 3. Three statements that must not be blurred

1. **Hybrid TLS gives quantum-resistant confidentiality, not authentication.** A recorded session
   becomes safe. A future impersonation of the origin does not. No public CA issues ML-DSA
   certificates, no browser validates them, and Certificate Transparency has no story for them, so
   server authentication remains classical at the Web PKI layer and no change in this repository can
   fix that.
2. **End-to-end encryption remains a product non-goal unless the Project Owner changes it.** The
   server reads bytes to scan, index and serve them. No PQC primitive produces E2EE, and none of the
   candidates here proposes otherwise.
3. **Avoid proprietary constructions.** Every option evaluated is a FIPS 203/204 construction, an
   IETF hybrid draft or RFC, or a standard container format. Nothing here invents a KEM, a signature
   scheme, or a "quantum-resistant" wrapper around a classical primitive.

## 4. Document map

| Document | Answers |
| --- | --- |
| [cbom.md](cbom.md) | What cryptography does this system use, where exactly, with what key sizes and rotation, at what standard status, with what quantum exposure (BOM-00 to BOM-14) |
| [threat-model.md](threat-model.md) | Who attacks it, what they gain, which threats are quantum-specific, and what each control does and does not buy (A1-A6, T-01 to T-11) |
| [dependency-readiness.md](dependency-readiness.md) | Which pinned dependency can carry PQC today, which cannot, and what the Go toolchain does and does not provide per version |
| [migration-candidates.md](migration-candidates.md) | Six candidates (MC-A to MC-F) with benefit, cost, compatibility, performance, and the decision that must be made early |

## 5. Where the cryptography actually lives

| Mechanism | Exposure | Principal location |
| --- | --- | --- |
| Inbound TLS | broken for KEX and certificate signatures; KEX mitigated by the operator's proxy | **not this binary** — Caddy/nginx (BOM-01) |
| Outbound TLS (S3, WebDAV, SMTP, Elasticsearch, OIDC) | broken on the wire; hybrid offered by default | Go stdlib via the clients (BOM-03, BOM-10) |
| SSH/SFTP key exchange | mitigated — hybrid is the default | `golang.org/x/crypto/ssh` (BOM-02) |
| SFTP host authentication | **absent at HEAD**, independent of quantum; pinning exists only as an uncommitted change | `internal/external/sftp.go:245` (BOM-02) |
| Audit hash chain | weakened, adequate margin | `internal/audit/audit.go:327` (BOM-04) |
| Audit anchor signatures | **broken** — Ed25519, one key, no rotation | `internal/auditverify/sign.go:94` (BOM-05) |
| Mount credentials | weakened, adequate (AES-256-GCM) | `internal/mount/secret.go:62` (BOM-06) |
| Content addressing | weakened, adequate (SHA-256) | `internal/storage/tree/tree.go:138` (BOM-07) |
| Session and capability tickets | weakened, adequate (HMAC-SHA256) | `internal/ticket/ticket.go:81` (BOM-08) |
| Password hashing | none material (Argon2id) | `internal/password/password.go:38` (BOM-09) |
| PostgreSQL wire | broken; `sslmode` defaults to unauthenticated, shipped config is plaintext | pgx + PG18/OpenSSL 3.5 (BOM-11) |
| Backups | restic symmetric only; dumps and WAL plaintext | `deploy/backup/` (BOM-12) |
| Release artefacts | no signature, no provenance | `tools/release`, `release.yml` (BOM-13) |

## 6. Findings

1. **Inbound PQ confidentiality is entirely an operator property.** The binary calls
   `ListenAndServe()` and has no `TLSConfig` at all (`cmd/newcloud/main.go:956, :1009, :1017`;
   `ServerConfig` has no certificate fields). Caddy 2.10+ already negotiates `x25519mlkem768` by
   default and neither Caddyfile overrides curves. The actionable item is a documented minimum version
   and an external verification step — there is no code to write.
2. **The transport is already hybrid; the trust is not.** Outbound TLS inherits Go's defaults and SFTP
   already prefers `mlkem768x25519-sha256`, while at HEAD SFTP accepts any host key and PostgreSQL's
   default `sslmode=prefer` accepts any certificate. Post-quantum key exchange over an unauthenticated
   channel is a confidential conversation with whoever answered. The SFTP half is being fixed; the
   database half is not.
3. **Audit evidence is the one place PQC changes the product's core claim.** A single Ed25519 key signs
   every checkpoint, with no `kid`, no version and no rotation. Shor forges it outright. The format is
   additive-friendly: `Event.HashVersion` already demonstrates the versioned-preimage pattern, and
   `VerifySignature` refuses unsigned checkpoints, which forces a dual-signature design rather than a
   switch.
4. **Nothing rotates, so nothing can be reacted to.** Ticket master secret, mount key and anchor key
   have no identifiers, no overlap window and no retirement path. Crypto-agility is the precondition
   for every other candidate.
5. **Backup confidentiality is restic's, and only restic's.** `pg_dump` output and the WAL archive are
   plaintext; there is no KMS and no envelope encryption. Backups are the longest-lived copy of the
   data and the copy least likely to be re-encrypted later.
6. **Release artefacts are unsigned.** SHA256SUMS plus a CycloneDX SBOM with no signature and no
   provenance; one write to the release page compromises every deployment that upgrades. The toolchain
   skew that used to compound this — dev 1.27.3 had `crypto/mldsa` while go.mod's floor was 1.26.0, CI
   was 1.26.11 and the image was `golang:1.26-bookworm` — was closed on 2026-12-04: go.mod now requires
   1.27.0 and CI, release and the image pin 1.27.4, so every supported build carries ML-DSA. Signing
   the artefacts is still open.
7. **The symmetric and hash primitives are not the problem, and replacing them would be a mistake.**
   AES-256-GCM, HMAC-SHA256, SHA-256 and Argon2id all retain adequate margin. Grover is a cost factor,
   not an alarm.

## 7. Decisions requiring Project Owner approval

| # | Decision | Why it cannot be deferred |
| --- | --- | --- |
| D1 | Raise the Go floor to 1.27 across go.mod, CI, release and the container image | **Done 2026-12-04**: go.mod is 1.27.0 and CI, release and the image pin 1.27.4, so every supported build has `crypto/mldsa` and SSH ML-DSA. The versioned audit-signature work (MC-B) is now unblocked on the toolchain. |
| D2 | Adopt one signature scheme and parameter set for audit checkpoints **and** release artefacts | Choosing twice creates two key-custody procedures and two migration stories. The release-signing decision should not be made in isolation from the anchor-signing one. |
| D3 | Introduce a key identifier and rotation scheme (tickets, mount credentials, anchors) | Every other candidate depends on artefacts being retirable. Without identifiers, a rotation invalidates everything at once, which is why none has ever happened. |
| D4 | Set minimum supported proxy and PostgreSQL versions for hybrid key establishment | Otherwise "PQC TLS" describes the source code, not any deployment. Also decides whether hybrid database TLS is supported or best-effort. |
| D5 | Decide whether backup encryption is a product feature or a documented operator recipe | A recipe is far cheaper and probably sufficient; a product feature adds a configuration surface, a restore path that must work without the server, and a KMS dependency. |
| D6 | State whether FIPS mode is ever a requirement | `crypto/mldsa` is unavailable under the FIPS 140-3 Go module v1.0.0, and Argon2id is not FIPS-approved. A late FIPS requirement would invalidate earlier choices in both KDF and signature work. |
| D7 | Confirm that end-to-end encryption remains a non-goal | If it changes, the product architecture changes, not just the cryptography. |

Two of these are close to free and should be taken now: D1 (a version bump) and D4 (documentation).
Three are design decisions that get more expensive with every published artefact: D2, D3, D6.

## 8. What would make this document wrong

- **The quantum timeline.** NIST IR 8547 (final, 2026-10-27) deprecates quantum-vulnerable public-key
  algorithms after 2030 and disallows them after 2035, with federal key establishment due by the end of
  2030 and signatures by the end of 2031. CNSA 2.0 is more aggressive for national-security systems:
  exclusive PQC for browsers, servers and cloud by 2033. A shorter timeline makes MC-B and MC-D urgent
  rather than prudent; a much longer one makes none of this urgent, but MC-E and the unauthenticated
  transports are exploitable today regardless.
- **A public-CA ML-DSA story.** If browsers and CAs begin issuing and validating ML-DSA certificates,
  the "confidentiality, not authentication" limit in §3.1 expires and an authentication migration
  becomes possible. Nothing in this set assumes it will happen soon.
- **A hosted or air-gapped deployment.** Neither the anchor nor the release path becomes safer by being
  offline; the key-management problem is identical, and the evidence-renewal cadence becomes more
  important, not less.
- **Go 1.28 or later.** New defaults (for example, MLKEM1024 becoming default) would change the
  availability matrix in dependency-readiness.md §2. The matrix is dated 2026-12-04 and should be
  re-taken when the floor moves.

## 9. Method and limitations

- **Source of truth is the tree.** Every `file:line` reference is from HEAD (`78c069a`) as inspected on
  2026-12-04, not from documentation. Where a line number is given it is one-based and refers to the file
  at that revision. Where the working tree differs from HEAD — notably the uncommitted SFTP host-key
  pinning change — the document says so where it matters.
- **Versions are pinned versions.** The dependency table reports what the tree resolves, not what is
  available upstream. `go-jose v4.1.6` is the indirect pin; `v4.1.8` is the version that has ML-DSA.
- **No benchmarks were run.** Performance statements are order-of-magnitude from published
  implementation data and should be measured before being used for capacity planning.
- **Web sources were retrieved on 2026-12-04** and are cited with dates. Standards statuses are
  labelled: FIPS 203/204/205 finalized 2024-08-13; RFC 10024 Proposed Standard (August 2026); RFC 10042
  Informational (August 2026); FIPS 206 **not published** as of late 2026, with no IPD and no Federal
  Register notice.
- **One acknowledged blind spot.** The binary cannot observe the proxy's negotiated group, and Caddy
  cannot log it (caddyserver/caddy issue #8065, open). Any claim that a deployment is actually hybrid
  rests on an external scan, not on this document.

## 10. Sources

- FIPS 203/204/205 — published 2024-08-13, effective 2024-08-14:
  https://csrc.nist.gov/pubs/fips/203/final ,
  https://www.nist.gov/news-events/news/2024/08/nist-releases-first-3-finalized-post-quantum-encryption-standards
- NIST IR 8547, Transition to Post-Quantum Cryptography Standards — final 2026-10-27:
  https://www.nist.gov/news-events/news/2026/10/nist-report-provides-guidelines-transition-post-quantum-cryptography ,
  https://csrc.nist.gov/Projects/Post-Quantum-Cryptography
- RFC 10024, PQ/T Hybrid Key Agreement Mechanisms for TLS 1.3 — Proposed Standard, August 2026:
  https://datatracker.ietf.org/doc/rfc10024/
- RFC 10042, PQ/T Hybrid Key Exchange with ML-KEM for SSH — Informational, August 2026:
  https://www.rfc-editor.org/info/rfc10042/
- RFC 9964, ML-DSA for JOSE and COSE; go-jose v4.1.8:
  https://github.com/go-jose/go-jose/releases/tag/v4.1.8
- Go 1.26 and 1.27 release notes: https://go.dev/doc/go1.26 , https://go.dev/doc/go1.27
- Caddy post-quantum defaults: https://postquantum.report/guides/caddy ,
  https://github.com/caddyserver/caddy/issues/8065
- PostgreSQL 18 `ssl_groups` with OpenSSL 3.5: https://goodtls.com/postgresql
- NSA CNSA 2.0 suite and FAQ: https://www.nsa.gov/Resources/CNSA-Suite/
- Repository records: `docs/adr/0001-scope-and-language.md` (TLS 1.2+ requirement, line 739),
  `docs/adr/0007-s3-storage.md`, `docs/adr/0014-external-mounts.md`,
  `deploy/audit-failure-policy.md`, `deploy/oidc-key-rotation.md`
