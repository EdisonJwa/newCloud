# Threat model — newCloud against a quantum adversary, 2026-12-04

What a cryptographically relevant quantum computer changes about this system's threat model, what it
does not change, and which of the differences are worth acting on before the machine exists.

The model is deliberately narrow. It describes threats to *cryptographic* properties — confidentiality
of recorded traffic, authenticity of evidence, authenticity of software — and says nothing about
authorisation bugs, injection, or the content-security lifecycle, which have their own reviews in
docs/security/.

## 1. Scope

**In scope.** Adversaries who can record traffic, write to the database, write to the anchor
directory, sit on a mount path, or substitute a release. Threats that become materially different
once Shor's algorithm is available to someone.

**Out of scope, and deliberately so.**

- **End-to-end encryption.** newCloud is a server-side product: the server reads bytes, scans them,
  indexes them, and serves them. E2EE remains a product non-goal unless the Project Owner changes it.
  Nothing in this document proposes otherwise, and no PQC primitive produces it. A user who needs the
  server to be unable to read their files needs a different product.
- **Root on the host.** An attacker with root reads mount credentials out of memory, reads the
  database, and reads the anchor key. No cryptographic control in this design survives that, and the
  documentation says so in several places rather than implying otherwise.
- **A malicious or coerced Project Owner**, who can ship any binary they like.
- **Physical attacks, side channels on the hardware, and the compiler.** Out of reach of a
  documentation change.

**Standing rule for this workstream.** Prefer standardized constructions (FIPS 203/204/205, the IETF
hybrid drafts) over anything invented here. Nothing in this document proposes a bespoke KEM, a
bespoke signature scheme, or a "quantum-resistant" wrapper around a classical primitive.

## 2. Assets

| Asset | Where it lives | Why it is worth attacking | Required lifetime |
| --- | --- | --- | --- |
| User file bytes in transit | TLS session to the proxy | The whole product. HNDL applies directly | as long as the content matters — years |
| Mount credentials | AES-256-GCM sealed rows in PostgreSQL; plaintext in process memory during a dial | Direct access to a third-party system | until rotated, which is never in code |
| Session and capability tokens | HMAC tickets; cookies; download URLs | Impersonation without a password | minutes to 90 days (app passwords) |
| Password hashes | Argon2id (human), SHA-256 (machine-generated) | Offline cracking; lateral reuse | until the account is deleted |
| Audit log | PostgreSQL audit.events, chained | The product's central claim: who did what, provably | retention window, then archive — years |
| Audit checkpoint signatures | Ed25519 over daily chain heads; files in the anchor directory | Converts a tamper-*evident* log into evidence an auditor can hold | as long as the evidence is cited — years to decades |
| Database and blob backups | pg_dump files, restic repository, WAL archive | A complete copy of everything | 30 days hot, years offsite |
| Release artefacts | GitHub release: binaries, SHA256SUMS, SBOM | Code execution in every deployment at once | forever |
| IdP trust | JWKS fetched over HTTPS | Authentication for every interactive user | continuous |

Two of these have lifetimes that make the quantum timeline relevant *now*: audit evidence and
backups. The rest are either short-lived (sessions) or already symmetric with adequate margin.

## 3. Adversaries

| ID | Adversary | Capability assumed | Realistic today |
| --- | --- | --- | --- |
| A1 | Passive recorder | Copies TLS sessions and SSH sessions on a transit link or at a peering point; stores ciphertext indefinitely | yes, cheap, already routine at nation-state scale |
| A2 | Database writer | Full write access to PostgreSQL, including audit.events, but not to the anchor directory and not to the signing key | yes — a compromised application role or a stolen backup restore |
| A3 | Anchor-directory writer | Write access to the anchor files, but not the signing key | yes — object storage or a WORM volume misconfigured once |
| A4 | Mount-path attacker | Controls or impersonates an SFTP/FTP/WebDAV endpoint the deployment mounts | yes — a DNS or routing compromise, or a hostile hosting provider |
| A5 | Supply-chain attacker | Write access to the release page, a download mirror, or a dependency | yes, and it is the highest-leverage attack in the list |
| A6 | Future quantum holder | A cryptographically relevant quantum computer, plus everything A1 recorded | not yet; timeline contested, see section 8 |

The pairing that matters is A1 + A6: record now, decrypt later. Every other quantum-specific threat
requires the adversary to also hold a classical capability they would need anyway.

## 4. Threat summary

| ID | Threat | Primary assets | Quantum-specific? | BOM |
| --- | --- | --- | --- | --- |
| T-01 | Harvest-now-decrypt-later on ingress TLS | file bytes | yes | BOM-01 |
| T-02 | HNDL on egress TLS (S3, WebDAV, SMTP, Elasticsearch, IdP) | credentials, object data, tokens | yes | BOM-03, BOM-10 |
| T-03 | HNDL on the PostgreSQL connection | audit rows, password hashes, sealed credentials | yes | BOM-11 |
| T-04 | Forgery or repudiation of audit checkpoint signatures | long-term evidence | yes | BOM-05 |
| T-05 | Forgery of TLS certificates and OIDC tokens | authentication | yes | BOM-01, BOM-03 |
| T-06 | Algorithm downgrade | everything above | no, but it nullifies every mitigation | all |
| T-07 | Backup confidentiality | everything at rest | partly | BOM-12 |
| T-08 | Supply-chain authenticity | release artefacts | no, but amplified by T-05 | BOM-13 |
| T-09 | SFTP host-key blindness | mounts, credentials | no | BOM-02 |
| T-10 | Erosion of long-term audit evidence | audit log, archives | partly | BOM-04, BOM-05 |
| T-11 | Key-compromise blast radius (no rotation anywhere) | tickets, mounts, anchors | no | BOM-05, BOM-06, BOM-08 |

## 5. Analysis

### T-01 — Harvest-now-decrypt-later on ingress TLS

**Mechanism.** An adversary records the TLS session between a browser and the proxy today. When a
quantum computer is available, they recover the X25519 shared secret from the ClientHello and
ServerHello and decrypt the session, including file bytes, session cookies and Authorization headers.

**Where it lands.** Entirely in the operator's proxy, because the binary does not terminate TLS
(BOM-01). There is nothing to fix in Go code.

**Control.** Caddy 2.10 or newer, with no overriding tls { curves } directive, negotiates
x25519mlkem768 by default. The hybrid construction keeps the classical X25519 secret in the KDF
input, so the session stays confidential unless *both* the classical and the lattice problem fall.
That is the correct design: a new KEM is not trusted on its own.

**Residual risk.**

- A proxy older than the threshold, or a hardening guide that pins curves to x25519 "for
  compatibility", silently returns to classical-only. This is the most likely real-world failure and
  it is invisible without an external scan, because Caddy cannot log the negotiated group.
- Hybrid protects the session. It does not protect the *certificate*, so it does not stop a future
  impersonation of the origin (T-05).
- HSTS is set with a one-year max-age, which bounds how long a browser will refuse a downgrade to
  plain HTTP — but a future attacker with a forged certificate does not need a downgrade.

**Why this is not urgent in the way it looks.** The exposure existed before any quantum computer and
will persist until one exists; what hybrid buys is the removal of a *retroactive* loss. The cost of
enabling it is zero (it is already on by default), which is exactly why the action is documentation
and verification rather than engineering.

### T-02 — Harvest-now-decrypt-later on egress TLS

**Mechanism.** The same recording attack, applied to connections the binary originates: S3, WebDAV
mounts, SMTP, Elasticsearch, and the IdP's JWKS endpoint. These carry long-lived secrets — an S3
secret key, a WebDAV password, an SMTP password, an Elasticsearch API key, an OAuth client secret in
the token exchange.

**Control.** Go's crypto/tls has offered X25519MLKEM768 by default since 1.24, so every client built
from this source already asks for it. Whether it is *used* depends on the server. There is no
client-side switch to turn on and no code change to make.

**Residual risk.** An endpoint that does not support the group silently falls back to classical, and
nothing in the application reports which group was negotiated. Verification is manual, per endpoint,
and must be repeated when an endpoint is upgraded or replaced.

The asymmetric consequence: a leaked S3 key or WebDAV password is not fixed by re-encrypting the
session — it is fixed by rotating the credential. Since mount credentials have no rotation path in
code (T-11), a long-lived secret captured under a classical session is a durable problem.

### T-03 — Harvest-now-decrypt-later on the PostgreSQL connection

**Mechanism.** The database wire carries the audit log, password hashes, sealed mount credentials,
session-derived material and user metadata. A recorded session under a classical key exchange is
decryptable later, and the audit log inside it is a complete record of who did what.

**Current state.** sslmode defaults to prefer (encrypted but unauthenticated, with
InsecureSkipVerify set), and the shipped compose file uses sslmode=disable on an internal Docker
network. Neither of those is a quantum problem, and both are larger problems today than the quantum
one: prefer accepts any certificate, and disable is plaintext.

**Control.** On the server, PostgreSQL 18 with ssl_groups = 'X25519MLKEM768:X25519' and
ssl_min_protocol_version = 'TLSv1.3', built against OpenSSL 3.5 or newer. On the client, nothing:
Go already offers the group. Authentication of the server requires verify-ca or verify-full, which is
a separate and more valuable change than the group.

**Residual risk.** Managed offerings differ. Some expose ssl_groups; proxies in front of them may not
support hybrid groups at all, in which case the connection silently reverts to classical. PostgreSQL
performs no PQC of its own — it passes names to OpenSSL — so the property is entirely a property of
the linked library.

### T-04 — Forgery or repudiation of audit checkpoint signatures

**Mechanism.** Every daily checkpoint is signed with one Ed25519 key (BOM-05). Shor's algorithm
forges Ed25519 outright given the public key. An adversary who has collected the published
checkpoints and the corresponding public key can, later, produce a signature that verifies against a
chain they fabricated — or, more cheaply, can deny that a genuine signature is genuine by pointing
out that the algorithm is forgeable.

**What that does and does not achieve.** To make a forged checkpoint *useful* the adversary must also
rewrite the database so the chain agrees with it, which is A2's capability, not A6's. The realistic
loss is therefore evidentiary rather than operational: the signature stops being proof, and the
question "was this the record that was published" becomes unanswerable. For an audit-first product,
that is the product's central claim failing.

**Control.** None today. The mitigations are design-level and belong to migration candidate (b):
a second signature over the checkpoint under ML-DSA-65, carried in a new field, with old files
verifying exactly as before. Dual signatures are preferable to a switch, because a switch makes
every previously published checkpoint unverifiable by the new code unless it also retains Ed25519
verification — which is dual verification with extra steps.

**Residual risk.** A dual signature doubles the verification surface and doubles the key-management
burden: two keys to generate, distribute, protect, and eventually retire. And it does not help at all
if the new key is stored beside the old one on the same volume, which the package's own comments warn
about.

### T-05 — Forgery of certificates and tokens (authentication)

**Mechanism.** Shor's algorithm recovers an RSA or ECDSA private key from the public key. A forged
certificate for the deployment's hostname, issued by an attacker who holds a CA key or who simply
forges a leaf under a trusted root, defeats the entire transport story regardless of key exchange. A
forged ID token defeats OIDC.

**Why this is the honest limit of "PQC-ready".** Hybrid TLS gives quantum-resistant **confidentiality,
not authentication**. Nothing in TLS today gives post-quantum *server authentication* at the public
web scale: no public CA issues ML-DSA certificates, no browser validates them, and there is no
transparency story. NIST's own transition guidance separates the two tracks for exactly this reason —
key establishment on an earlier deadline than signatures.

**Control.** None available to this project. The realistic near-term posture is: hybrid key exchange
for confidentiality, classical certificates for authentication, and an explicit statement that the
second property is not yet solvable at the public-CA layer.

**Residual risk.** Complete, for the authentication property. It is a property of the Web PKI, not of
newCloud, and pretending otherwise would be the kind of claim this project's documentation
deliberately avoids.

### T-06 — Algorithm downgrade

**Mechanism.** Every mitigation above is a negotiation, and negotiations can be steered.

The concrete downgrade surfaces in this system:

| Surface | Downgrade | Where it is decided |
| --- | --- | --- |
| TLS ingress | a proxy older than Caddy 2.10; an added tls { curves x25519 } block; nginx on OpenSSL older than 3.5 | operator config |
| TLS ingress | GODEBUG=tlsmlkem=0 in the proxy's environment | operator environment |
| Go clients | explicit CurvePreferences in future code | this repository |
| SSH mounts | a server that offers only classical KEX; a client Config.KeyExchanges added later | server or future code |
| PostgreSQL | sslmode=disable or prefer; a server without ssl_groups | operator DSN |
| S3/WebDAV/SMTP | an endpoint that does not support hybrid groups | third party |
| OIDC | an IdP that falls back to RS256 after advertising EdDSA | IdP config |
| Mounts | ftp:// instead of sftp:// (plaintext, no KEX at all) | operator config |

**Control.** Visibility, not prevention. The deployment documentation should state the minimum proxy
version and warn that a curves override removes the property. A startup warning is available for the
configuration the binary can see; the rest must be an external scan.

**Why it is listed as its own threat.** A deployment that believes it is hybrid and is not is worse
than one that knows it is classical: it stops asking. The absence of key-exchange visibility in proxy
access logs makes this the single most likely way the confidentiality mitigation is silently lost.

### T-07 — Backup confidentiality

**Mechanism.** Backups are the longest-lived copy of the data: 30 days hot, and offsite copies for
years. Anyone who obtains a dump obtains password hashes, the full audit log, user metadata, and the
sealed mount credentials.

**Current state (BOM-12).** restic encrypts the blob repository. The pg_dump output is plaintext with
umask 077 and nothing else. The WAL archive is a bare cp to a mounted volume. There is no KMS, no
envelope encryption, and no signature over a dump. Integrity is a table-of-contents check.

**Quantum dimension.** Two separate things:

1. At rest, the threat is ordinary theft, not quantum. restic's symmetric layer has adequate margin
   against Grover.
2. In transit, a backup crossing a network under a classical key exchange is HNDL-exposed, and it is
   the copy least likely to be re-encrypted later.

**Compounding factor.** Mount credentials inside a dump are sealed with a key that lives in a file,
not in the dump. That is a real protection and it is correctly designed. But the same key is never
rotated, so a dump captured once and a key file captured once remain a pair forever.

**Control.** None in code. Envelope encryption of the dump and the WAL archive, with the data key
wrapped by a KMS or an offline key, is the standard answer, and it belongs to migration candidate (f).

### T-08 — Supply-chain authenticity

**Mechanism.** An attacker with write access to the release page or a mirror replaces the binary,
recomputes SHA256SUMS, and regenerates the SBOM. Nothing detects it: the checksums attest to the
bytes the attacker chose, and the SBOM lists the dependencies the attacker's binary claims to have.

**Why it is the highest-leverage attack in this model.** One success compromises every deployment that
upgrades, with no interaction from any user. It dominates the quantum threats in expected loss, and it
is available today.

**Quantum interaction.** The obvious fix — sign the checksums — reintroduces the Ed25519 problem from
T-04 if it is done with a long-lived Ed25519 key. Signing choices should therefore be made once, for
both the release path and the audit path, rather than twice.

**Control.** None today (BOM-13). Candidate (e).

### T-09 — SFTP host-key blindness

**Mechanism.** internal/external/sftp.go:245 passes ssh.InsecureIgnoreHostKey() at committed HEAD
(`78c069a`). Any host that answers on the address is accepted, with any host key.

**Status.** The working tree on 2026-12-04 carries an uncommitted P0 fix: `hostKeyCallback()` at
`sftp.go:251` pins an OpenSSH `SHA256:<base64>` fingerprint, returns `ErrHostKeyMismatch` on a changed
key and `ErrHostKeyRequired` for an unpinned mount unless the deployment opts into trust-on-first-use
with an audit row; migration `0028_mount_host_key.sql` adds `mounts.host_key` with an empty default.
T-09 therefore stands for every released binary and closes only when that change ships — and shipping it
moves the question from "no check" to "which trust anchor", which is candidate (d)'s remaining half.

**Why it belongs in a PQC document.** Because it inverts the usual priority: the mount channel has a
post-quantum key exchange and no authentication, which means a recorded session is safe from a future
quantum computer while an active attacker today can read the same bytes in real time by answering
the dial. It is the clearest example in this tree of a control that is modern in one dimension and
absent in another.

**Control.** None at HEAD. The uncommitted change described above implements the recording-and-refusal
design: a pinned key at mount creation, a refusal on change, and an explicit opt-in for first-use
capture. What it does not carry is the lifecycle — no key identifier, no rotation, and no separate
audited record of *who* changed a pin — so candidate (d) keeps the key-management half of this threat,
and the TOFU decision stays a deployment policy choice rather than something the code can settle.

### T-10 — Erosion of long-term audit evidence

**Mechanism.** Evidence has to survive three things: deletion (the anchor detects truncation), rewrite
(the chain detects modification), and *becoming unverifiable* — the algorithm aging out, the key being
lost, or the verifier no longer existing.

The third is the one quantum computers accelerate. An Ed25519 signature over a 2026 checkpoint will be
forgeable at some future date; the question an auditor asks in 2040 is not "does this verify today"
but "did this verify when it was made, and is that attestation still trustworthy".

**Control.** An evidence-renewal artefact: a signed statement, made now, that attests to the set of
published checkpoints and their digests, under a key whose algorithm is expected to survive. That is
candidate (c), and it must not touch a single existing checkpoint file.

**Residual risk.** Renewal has to happen *before* the old algorithm is broken, and the renewal itself
has to be renewed. This is a recurring operational obligation, not a one-time migration — which is why
it needs a policy (candidate d) rather than a code change.

### T-11 — Key-compromise blast radius

**Mechanism.** Nothing in this system rotates a key.

- The ticket master secret has no key ring: changing it invalidates every session, share cookie,
  download URL and verification link at once (BOM-08).
- The mount credential key has no version in the ciphertext and no AAD binding: one key for every
  mount, rotated only by an out-of-band re-encryption (BOM-06).
- The anchor signing key has no kid, no expiry and no second key (BOM-05).

**Why this is a quantum-adjacent threat.** A symmetric key is not broken by Shor, but a key that
cannot be rotated cannot be *reacted to* — and the first sign that a key was compromised is often a
decryption, which is exactly the failure mode HNDL produces. Crypto-agility is the precondition for
every other candidate in this document; without it, each of them is a one-way door.

**Control.** Candidates (d), and the key-identifier work that has to precede (a) through (f).

## 6. What each control buys

| Control | Buys | Does not buy |
| --- | --- | --- |
| Hybrid TLS key exchange | confidentiality of recorded sessions; removal of HNDL on the wire | server authentication; protection of a session under a forged certificate |
| Hybrid SSH key exchange | same, for mount traffic | host authentication; anything about the remote's honesty |
| Hybrid PostgreSQL groups | same, for the database wire | server authentication unless verify-ca/full; protection from a hostile DBA |
| ML-DSA over checkpoints | post-quantum authenticity of evidence | protection from someone holding the new key; recoverability of a lost key |
| Signed releases | authenticity of artefacts | a compromised build environment; a malicious maintainer |
| Envelope-encrypted backups | confidentiality at rest and in transit | protection from someone holding the KMS key; integrity of the dump |
| Recorded SFTP host keys | detection of endpoint substitution | confidentiality (that is the KEX's job) |
| Key rotation | bounded blast radius; the ability to react | prevention of the initial compromise |

## 7. Residual risk register

| Risk | Severity | Accepted because |
| --- | --- | --- |
| Certificate-based server authentication remains classical | high, long-term | no public CA issues ML-DSA certificates; nothing this project can do |
| OIDC token signatures remain classical | medium | token lifetimes are minutes; the IdP owns the algorithm |
| No E2EE | high, by design | product decision; the server must read bytes to scan, index and serve them |
| SFTP host keys unverified | high at HEAD, closing | pre-existing; ADR-0014 records it as known future work; an uncommitted P0 change adds pinning (T-09) |
| pg_dump and WAL archive unencrypted | high, today | pre-existing; no KMS integration exists |
| Releases unsigned | high, today | pre-existing; no signing infrastructure exists |
| No key rotation anywhere | medium, today | pre-existing; requires a key-ring design |
| Classical fallback is invisible in logs | medium | proxy capability, not application capability |

## 8. Assumptions that would change the model

- **The quantum timeline.** NIST IR 8547 (final, 2026-10-27) deprecates quantum-vulnerable public-key
  algorithms after 2030 and disallows them after 2035, with federal key-establishment migration due by
  the end of 2030 and signatures by the end of 2031. NSA's CNSA 2.0 timeline is more aggressive for
  national-security systems: exclusive use of PQC for browsers, servers and cloud services by 2033.
  A self-hosted product should not assume its users are bound by either, but a product sold *into*
  those environments should assume both.
- **The migration cost is dominated by format changes, not by algorithm availability.** The Go
  standard library already has ML-KEM, and will have ML-DSA in any build using 1.27 or newer. What is
  expensive is changing a signed artefact format, a token format, or a ciphertext layout after
  thousands of them exist.
- **The threat that materialises first is not quantum.** Unauthenticated SFTP, unencrypted backups,
  and unsigned releases are all exploitable now. The quantum work should not displace them, and where
  they share a fix (release signing and anchor signing both needing one signature-scheme decision),
  the fix should be shared.
- **A hosted or air-gapped deployment changes little.** Neither the anchor nor the release path
  becomes safer by being offline; the key management problem is identical.

## 9. Sources

- NIST IR 8547, Transition to Post-Quantum Cryptography Standards — final, 2026-10-27:
  https://www.nist.gov/news-events/news/2026/10/nist-report-provides-guidelines-transition-post-quantum-cryptography
- FIPS 203/204/205, published 2024-08-13:
  https://csrc.nist.gov/pubs/fips/203/final ,
  https://www.nist.gov/news-events/news/2024/08/nist-releases-first-3-finalized-post-quantum-encryption-standards
- NSA CNSA 2.0 suite and FAQ: https://www.nsa.gov/Resources/CNSA-Suite/ ,
  https://www.nsa.gov/Portals/75/documents/CNSA%20Suite%20documents%2009-2026/CSI_CNSA_2.0_FAQ_.pdf ,
  https://media.defense.gov/2025/May/30/2003728741/-1/-1/0/CSA_CNSA_2.0_ALGORITHMS.PDF
- RFC 10024 (PQ/T hybrid key agreement for TLS 1.3, August 2026):
  https://datatracker.ietf.org/doc/rfc10024/
- RFC 10042 (PQ/T hybrid key exchange for SSH, Informational, August 2026):
  https://www.rfc-editor.org/info/rfc10042/
- Caddy post-quantum defaults and the missing key-exchange log field:
  https://postquantum.report/guides/caddy , https://github.com/caddyserver/caddy/issues/8065
- PostgreSQL 18 ssl_groups with OpenSSL 3.5: https://goodtls.com/postgresql
- Repository records referenced above: docs/adr/0014-external-mounts.md,
  docs/adr/0007-s3-storage.md, deploy/oidc-key-rotation.md, deploy/audit-failure-policy.md.
