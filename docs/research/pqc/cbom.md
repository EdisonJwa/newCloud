# Cryptographic Bill of Materials — newCloud, 2026-12-04

A factual inventory of every cryptographic mechanism this project relies on, taken from the tree at
HEAD rather than from documentation. Each entry records algorithm, key or digest size, where it is
used, how the key or state is rotated, the standard's status, and the quantum exposure.

This is a research artefact. Nothing in it is implemented, and nothing in it proposes weakening or
replacing a primitive that is not actually threatened.

## 0. How to read this document

Standard status is one of:

| Value | Meaning |
| --- | --- |
| **finalized** | Published as a NIST FIPS or an RFC; the format is stable |
| **draft** | IETF working-group draft, or a NIST initial public draft; the format may still change |
| **experimental** | Code points or names not yet stable, or implementation-defined |
| **bespoke** | No external standard. This project's own construction, specified only by its code |

Quantum exposure is one of:

| Value | Meaning |
| --- | --- |
| **broken** | Shor's algorithm recovers or forges the key. Signature forgery and recorded-session decryption are both feasible once a cryptographically relevant quantum computer exists |
| **weakened** | Grover's algorithm halves the effective strength. The question is only whether the remaining margin is adequate |
| **none material** | Symmetric or hash primitive with adequate margin, or a use that is not a security boundary |

"Where used" is a file:line at HEAD, or a package name when the call sites are numerous and uniform.

## 1. Summary

| ID | Mechanism | Algorithm(s) | Size | Where | Rotation | Status | Quantum exposure |
| --- | --- | --- | --- | --- | --- | --- | --- |
| BOM-00 | Toolchain | Go 1.27.0 / 1.27.4 / 1.27.3 | — | go.mod, .github/workflows/, deploy/Dockerfile | n/a | finalized | determines what is available at all |
| BOM-01 | TLS ingress | TLS 1.3, X25519 (+ML-KEM-768 hybrid), AES-GCM/ChaCha20-Poly1305, RSA-2048/ECDSA P-256 certs | 256-bit symmetric, 32-byte X25519 | **not the binary** — operator Caddy (deploy/Caddyfile) | ACME, automatic | RFC 8446 / RFC 10024 (finalized) | **broken** for KEX and cert signatures; mitigated in KEX when hybrid is negotiated |
| BOM-02 | SSH/SFTP client | mlkem768x25519-sha256, AES-GCM/ChaCha20-Poly1305, hmac-sha2-*-etm, **no host key check at HEAD** (pinning uncommitted) | 32-byte X25519, 1184-byte ML-KEM-768 pubkey | internal/external/sftp.go:245 | none | RFC 10042 Informational (finalized); hybrid draft -10 | **broken** for host authentication (worse: absent); KEX already hybrid |
| BOM-03 | OIDC/JWT/JWKS | RS256/ES256/EdDSA as published by the IdP | IdP-determined | internal/auth/oidc.go | automatic via kid refetch | RFC 7515/7518 (finalized); ML-DSA = RFC 9964 | **broken** for token signatures; short token lifetime bounds the loss |
| BOM-04 | Audit hash chain | SHA-256 chained over a versioned preimage | 32-byte digest | internal/audit/audit.go:327 | not rotatable (would re-address history) | FIPS 180-4 (finalized); chain construction **bespoke** | **weakened**, adequate margin |
| BOM-05 | Audit anchor signatures | Ed25519 | 32-byte pubkey, 64-byte signature | internal/auditverify/sign.go:94 | **none** — one key, no kid, no expiry | RFC 8032 / FIPS 186-5 (finalized) | **broken** — the highest-value PQC gap in the tree |
| BOM-06 | Mount credentials | AES-256-GCM, random 96-bit nonce, no AAD | 256-bit key | internal/mount/secret.go:62 | **none** in code | FIPS 197 / SP 800-38D (finalized) | **weakened**, 128-bit quantum margin — adequate |
| BOM-07 | Content addressing | SHA-256 over content; path ab/cd/hash | 32-byte digest | internal/storage/tree/tree.go:138, internal/blob/local/local.go:68 | not rotatable | FIPS 180-4 (finalized) | **weakened**, adequate margin |
| BOM-08 | Session/capability tickets | HMAC-SHA256, per-purpose derived key | 256-bit master | internal/ticket/ticket.go:81-83, :150 | **none** — one master, no key ring | FIPS 198-1 (finalized); token format **bespoke** | **weakened**, 128-bit quantum margin — adequate |
| BOM-09 | Password hashing | Argon2id v1.3, 64 MiB / 3 passes / 4 lanes | 256-bit output, 128-bit salt | internal/password/password.go:38 | params per call, not self-describing | RFC 9106 (finalized); not FIPS-approved | **none material** |
| BOM-10 | S3 / external services TLS | TLS 1.2+, SigV4 (HMAC-SHA256) | 256-bit | internal/blob/s3, internal/external/webdav.go:51 | operator | RFC 8446 (finalized) | **broken** for KEX on the wire; hybrid when both ends support it |
| BOM-11 | PostgreSQL connection | TLS via sslmode; default prefer = unauthenticated | 256-bit | internal/store/pg.go, deploy/docker-compose.yml:60 | operator | RFC 8446 (finalized) | **broken** for KEX; verification often off |
| BOM-12 | Backup encryption | restic symmetric only; pg_dump and WAL plaintext | 256-bit | deploy/backup/*.sh | repo passphrase, manual | restic format (finalized) | **weakened** at rest; **broken** in transit if classical |
| BOM-13 | Release/container signing | **none** — SHA-256 checksums only | 256-bit digest | tools/release/main.go, .github/workflows/release.yml | n/a | FIPS 180-4 for the checksum | not applicable to the checksum; the missing signature is the finding |
| BOM-14 | Dependencies | see section 16 | — | go.mod | go get -u | varies | varies |

## 2. BOM-00 — Toolchain and what it makes available

Four different toolchains touch this project, and they do not have the same cryptography.

| Context | Version | Source of truth | PQC surface |
| --- | --- | --- | --- |
| Minimum supported | **1.27.0** | go.mod line 3 | crypto/mlkem and crypto/mldsa; TLS hybrid KEX on by default; SSH ML-DSA compiled in |
| CI (test, vet, windows, web, vulncheck) | **1.27.4** | .github/workflows/ci.yml | as above |
| Release workflow | **1.27.4** (pinned) | release.yml: go-version: "1.27.4" | as above — released binaries carry ML-DSA |
| Container image | **1.27.4** | deploy/Dockerfile: FROM golang:1.27.4-bookworm | as above |
| Developer workstation (measured) | **1.27.3** | go version, 2026-12-04 | crypto/mldsa, x509 ML-DSA, TLS MLDSA44/65/87, SSH ML-DSA |

Until 2026-12-04 the four build contexts disagreed: the floor was 1.26.0 and only a developer
workstation had `crypto/mldsa`. That skew was closed by raising the floor to 1.27.0 and pinning
CI, release and the image to 1.27.4. crypto/mldsa does not exist before Go 1.27, and
golang.org/x/crypto/ssh's ML-DSA host-key support is gated by a build constraint:

    //go:build go1.27 && !fips140v1.0

That file (ssh/mldsa.go in golang.org/x/crypto@v0.58.0) defines KeyAlgoMLDSA44/65/87 and
CertAlgoMLDSA*. Every supported build context now satisfies the constraint, so the same source
produces the same algorithm availability regardless of who builds it. The FIPS caveat remains:
a deployment that sets GOFIPS140=v1.0.0 silently loses ML-DSA.

Availability by Go version, verified against api/go1.24.txt, api/go1.26.txt, api/go1.27.txt and the
release notes:

| Feature | 1.24 | 1.25 | 1.26 | 1.27 |
| --- | --- | --- | --- | --- |
| crypto/mlkem (ML-KEM-768/1024) | yes | yes | yes (+Encapsulator, +mlkemtest) | yes |
| TLS X25519MLKEM768 default | yes | yes | yes | yes |
| TLS SecP256r1MLKEM768, SecP384r1MLKEM1024 default | no | no | **yes** | yes |
| TLS MLKEM1024 KEX | no | no | no | opt-in via CurvePreferences |
| crypto/mldsa (FIPS 204) | no | no | no | **yes** |
| x509 ML-DSA keys/certs, TLS MLDSA44/65/87 | no | no | no | **yes** |
| SSH mlkem768x25519-sha256 | yes | yes | yes | yes |
| SSH ML-DSA host/user keys | no | no | no | yes (not under FIPS module v1.0.0) |

The binary is built with CGO_ENABLED=0 and -trimpath on every path (tools/release/main.go,
deploy/Dockerfile), so the deployed artefact is pure Go with no OpenSSL beneath it: whatever
crypto/tls, crypto/x509 and crypto/mldsa provide at build time is the entire capability.

## 3. BOM-01 — TLS ingress (operator-provided)

**The binary does not terminate TLS.** This is structural, not incidental:

- cmd/newcloud/main.go:956 builds &http.Server{Addr: cfg.Server.Addr, Handler: srv.Handler(),
  ReadHeaderTimeout: 20s, IdleTimeout: 120s} and :1009 calls httpSrv.ListenAndServe(). The content
  listener at :983-990 does the same at :1017.
- There is no TLSConfig, no ServeTLS and no ListenAndServeTLS anywhere in cmd/ or internal/server/.
- ServerConfig (internal/config/config.go) has exactly these fields: Addr, PublicURL,
  UserContentURL, UserContentAddr, TrustProxy, TrustedProxies, AllowSameHostContent. There is no
  certificate, key, ACME or minimum-version field in it at all.

The only place the binary reasons about transport security is ServerConfig.PlainHTTP()
(internal/config/config.go:118-124), which derives "this deployment is plain HTTP" from the scheme
of public_url and, in that mode, omits the __Host-/__Secure- cookie prefixes and the Secure flag
rather than having browsers silently drop every cookie.

Everything below therefore belongs to the operator's proxy:

| Attribute | Value | Source |
| --- | --- | --- |
| Protocol | TLS 1.2+ required, TLS 1.3 in practice | ADR-0001 line 739; HSTS in deploy/Caddyfile |
| Key exchange | x25519 classical; x25519mlkem768 when both ends support it | Go crypto/tls defaults, inherited by Caddy |
| Bulk cipher | AES-128/256-GCM or ChaCha20-Poly1305 | TLS 1.3 suites |
| Certificate key | ECDSA P-256 or RSA-2048/3072, chosen by the ACME CA | operator/CA, not this project |
| Rotation | automatic (ACME), ~90-day lifetimes | deploy/Caddyfile uses Caddy's automatic HTTPS |
| Reference proxy | Caddy, two vhosts, no tls block at all | deploy/Caddyfile, deploy/Caddyfile.simple |

Because neither Caddyfile contains a tls { curves ... } or tls { ciphers ... } directive, the
deployment gets Caddy's defaults. Caddy 2.10.0 (April 2025) enabled x25519mlkem768 by default
because it builds on Go 1.24's crypto/tls; Caddy 2.11.x orders the groups X25519MLKEM768, X25519,
P-256. A deployment running Caddy 2.9 or older, or nginx built against OpenSSL older than 3.5,
negotiates classical X25519 only.

**Quantum exposure.** Two distinct properties, which must not be conflated:

- *Confidentiality* of a recorded session is protected by the key exchange. Hybrid ML-KEM removes
  the harvest-now-decrypt-later exposure; classical X25519 does not.
- *Authenticity* of the server is protected by the certificate signature. RSA and ECDSA certificates
  are forgeable by Shor. Public CAs do not issue ML-DSA certificates, browsers do not validate them,
  and Certificate Transparency has no story for them. **Hybrid key exchange therefore buys
  quantum-resistant confidentiality and nothing else.** A recorded session is safe; a future
  impersonation of the origin is not.

There is also no observability: Caddy cannot currently report the negotiated group in its access log
(caddyserver/caddy issue #8065, open), so "are we actually hybrid?" is answerable only by an external
scan of the endpoint.

## 4. BOM-02 — SSH/SFTP client (external mounts)

Two independent properties live here, and they are in opposite states.

**Key exchange: already hybrid.** golang.org/x/crypto@v0.58.0/ssh/common.go:87 lists
KeyExchangeMLKEM768X25519 ("mlkem768x25519-sha256") first in supportedKexAlgos, and :99 lists it
first in defaultKexAlgos. It is implemented in ssh/mlkem.go on top of crypto/mlkem, and the constant
carries the comment "supported from Go 1.24". internal/external/sftp.go does not set
Config.KeyExchanges, so the library default applies and no code change is required to get it.

**Host authentication: absent.**

    // internal/external/sftp.go:245
    HostKeyCallback: ssh.InsecureIgnoreHostKey(), // mounts trust the network they were pointed at;
                                                 // recording the key at create is future work (ADR-0014 consequences)

This is the trust boundary of every SFTP mount, and it is a plaintext-accepting one: any host that
answers on the address, with any host key, is accepted. It is also orthogonal to PQC — a
quantum-resistant key exchange over an unauthenticated channel is a confidential conversation with
whoever happened to answer.

A status note, because it changes what the finding means. At committed HEAD (`78c069a`) the code above
is literal. In the working tree on 2026-12-04 an uncommitted P0 change replaces it: `sftp.go` grows a
`hostKeyCallback()` (:251) that pins an OpenSSH `SHA256:<base64>` fingerprint, returns
`ErrHostKeyMismatch` on a changed key and `ErrHostKeyRequired` for an unpinned mount unless the
deployment opts into trust-on-first-use with an audit row (:269), and `migrations/0028_mount_host_key.sql`
adds a nullable-defaulted `mounts.host_key` column. Both states are recorded because the second is in no
released binary: the inventory below describes HEAD, and a deployment on a release still has no host
authentication.

| Attribute | Value |
| --- | --- |
| Library | golang.org/x/crypto v0.58.0/ssh |
| KEX preference | mlkem768x25519-sha256, curve25519-sha256, ecdh-sha2-nistp256/384/521, diffie-hellman-group14-sha256, group16-sha512, group-exchange-sha256 |
| Ciphers | aes128-gcm, aes256-gcm, chacha20-poly1305, aes128-ctr, aes192-ctr, aes256-ctr |
| MACs | hmac-sha2-256-etm@openssh.com, hmac-sha2-512-etm@openssh.com, hmac-sha2-256, hmac-sha2-512 |
| Host key check | none at HEAD (InsecureIgnoreHostKey); pinned fingerprint in the uncommitted P0 change |
| User auth | ssh.Password — password over the encrypted channel, no client key |
| Timeout | 15 s dial, then the caller's context deadline or 60 s |
| PQ host keys | available only in Go 1.27+ builds (ssh/mldsa.go build tag) |
| Rotation | none — there is no recorded key to rotate |

**Quantum exposure.** KEX is mitigated. Host authentication at HEAD is worse than quantum-vulnerable:
it is not performed at all, so no post-quantum host-key algorithm changes the outcome until the callback
becomes a real verifier. The uncommitted change supplies the verifier; it does not yet supply a key
identifier or a rotation path, so the lifecycle half stays open (BOM-05 has the same shape).

The neighbouring providers matter for the same inventory. internal/external/ftp.go refuses implicit
FTPS outright (ErrUnsupported) and sends credentials in the clear on ftp://. WebDAV mounts
(internal/external/webdav.go:51) use a default http.Client{} — Go's default TLS, so hybrid KEX is
offered — with HTTP Basic credentials at :91.

## 5. BOM-03 — OIDC / JWT / JWKS verification

internal/auth/oidc.go verifies ID tokens issued by an external provider (Pocket ID in the reference
deployment). The binary verifies; it never signs a JWT.

| Attribute | Value |
| --- | --- |
| Libraries | github.com/coreos/go-oidc/v3 v3.21.0, github.com/go-jose/go-jose/v4 v4.1.6 (indirect), golang.org/x/oauth2 v0.37.0 |
| Algorithms | whatever the IdP publishes for its kid — RS256, ES256 or EdDSA in practice |
| Key size | IdP-determined; RSA-2048 / P-256 typical |
| Discovery | eager at startup (NewProvider); failure is non-fatal, retried lazily and rate-limited (internal/auth/offline.go) |
| Key refresh | go-oidc RemoteKeySet caches by kid and refetches the JWKS on an unknown kid |
| Rotation | requires nothing on this server and no restart; sequence in deploy/oidc-key-rotation.md |
| Binding | PKCE S256 (code_challenge), state cookie, nonce compared with subtle.ConstantTimeCompare |
| Transport | HTTPS to the issuer and JWKS URI; Go default TLS, hybrid KEX offered |

Deliberate non-goals, per deploy/oidc-key-rotation.md: no pinned keys, no offline JWKS cache on
disk, no revocation push. Every verification failure is refused, never downgraded — that file
enumerates the cases in a table.

**Quantum exposure.** Token signatures are quantum-forgeable, but an ID token lives for minutes, so
there is no harvest-now-decrypt-later value in a token itself. The real exposure is transitional and
fail-closed: if an IdP begins signing with ML-DSA, this client cannot verify it. go-jose v4.1.6
predates ML-DSA support, which landed in v4.1.8 per RFC 9964 (ML-DSA-44/65/87 JOSE algorithms and the
AKP key type). The failure mode would be a total login outage, not a silent bypass — the right
direction, but it means the client must move before or with the IdP.

## 6. BOM-04 — Audit hash chain

internal/audit/audit.go. Each event commits to its predecessor, so editing or deleting a row breaks
every link from that point on.

| Attribute | Value |
| --- | --- |
| Hash | SHA-256 |
| Digest size | 32 bytes |
| Seed | GenesisHash = bytes32(0x00) at :229 — thirty-two zero bytes |
| Seal | :327, h := sha256.New() at :332; h.Write(e.PrevHash); h.Write(body) |
| Preimage | explicit length-prefixed encoding, not reflection: timestamp (RFC 3339, second precision), actor kind/user/email/IP (normalised), user agent, action, target kind/id, share id, result, bytes, canonical metadata JSON |
| Versioning | Event.HashVersion; 0 means 1; version 2 **appends** RequestID and AuthMethod so the version-1 prefix stays byte-identical |
| Verification | VerifyChain recomputes every event; Head returns the last hash or the genesis value |
| Append-only | enforced by the database, not by convention: newcloud_app holds INSERT/SELECT on audit.events and nothing else (deploy/docker-compose.yml) |
| Retention | newcloud audit prune — verifies, archives to JSONL, then deletes; the prune mark records the archive path |
| Rotation | not applicable; changing the seed or the preimage would re-address every row ever written |

The comment above GenesisHash is worth quoting because it is the honest statement of what the chain
can and cannot prove: an empty log and a truncated log report the same head, and "truncation is
detected by the external anchor (INV-09), which is where that property belongs — a sentinel inside
the same database the attacker controls cannot prove the database was not emptied."

**Quantum exposure: weakened, adequate margin.** Grover reduces preimage search from 2^256 to 2^128,
which is not a feasible attack and is not projected to become one. The constraint governing this work
states the position directly: SHA-256 is not to be replaced merely because it is not "PQC".

## 7. BOM-05 — Audit anchor signatures (Ed25519)

internal/auditverify/sign.go. This is the mechanism that converts a tamper-*evident* log into
evidence an auditor can hold, and it is the highest-value PQC gap in the tree.

| Attribute | Value |
| --- | --- |
| Algorithm | Ed25519 (EdDSA over Curve25519) |
| Sizes | 32-byte public key, 32-byte seed, 64-byte signature |
| Sign | sign.go:94, ed25519.Sign(s.priv, body), base64-encoded into the checkpoint |
| Verify | sign.go:134 (VerifySignature); sign.go:162 (VerifyCheckpointSet — signatures **and** the PreviousHead link) |
| Key loading | sign.go:42 — 32-byte seed in hex or base64, or a PEM PKCS#8 document (last 32 bytes) |
| Key generation | newcloud audit anchor-keygen --out FILE (cmd/newcloud/main.go:1700) |
| Configuration | audit.anchor_signing_key_file; loaded at cmd/newcloud/main.go:903, which logs PublicKeyBase64() for the auditor |
| Signed artefact | Checkpoint (anchor.go): day, head_hex, count, published_at, previous_head_hex, plus the signature field at :46 |
| Publication | one JSON file per day, tmp+rename, mode 0600 (PublishWithCount, anchor.go:105) |
| Verification | VerifySigned (anchor.go:254); the public key is passed in, never read from the artefact under test |
| Rotation | **none.** No kid, no key version, no expiry, no second key, no revocation |
| Distribution | out of band: the operator hands the public key to whoever runs audit verify-anchors |

The design notes in that package are unusually clear about the boundary: the signature defends
against "an attacker who can write to the anchor directory but does not hold the key", and proves
nothing against an attacker who holds the key. If the signing key sits on the same volume as the
anchors, "the signature proves only that the same attacker signed twice".

**Quantum exposure: broken.** A single Ed25519 key signs every checkpoint, and Shor's algorithm
forges that signature outright. Two consequences, and only the second is urgent:

1. An adversary who has recorded a year of checkpoints can later produce a consistent forged chain —
   but they would also need to rewrite the database, so the practical gain is limited to repudiating
   genuine evidence rather than fabricating a false one.
2. The key cannot be rotated. Adding ML-DSA means either a second signature field or a new field
   naming the algorithm, and every existing checkpoint file must keep verifying exactly as it does
   now.

The project already has the pattern for (2). Event.HashVersion exists precisely so a chain spanning a
preimage change still verifies event by event: each row is checked against the rules in force when it
was written. A checkpoint carrying signature_alg and a second signature would be the same move, and
needs no change to any published file.

Underlying standard: RFC 8032 (EdDSA), finalized; Ed25519 is approved for signatures in FIPS 186-5.
ML-DSA is FIPS 204, finalized 2024-08-13 and effective 2024-08-14.

## 8. BOM-06 — Mount credentials (AES-256-GCM)

internal/mount/secret.go. Mount credentials are live secrets to external systems; they are sealed so
a metadata backup alone cannot talk to the remote.

| Attribute | Value |
| --- | --- |
| Algorithm | AES-256-GCM |
| Key | exactly 32 bytes, hex-encoded, from mounts.secret_file (LoadKeyFile, :31) |
| Nonce | random 96-bit per seal, prepended to the ciphertext (Seal, :62) |
| Tag | 128-bit, trailing |
| AAD | **none** — the ciphertext is not bound to the mount row or its id |
| Open | :72; failure means "wrong key or tampered row", and the caller must treat the mount as broken rather than fall back |
| Configuration | mounts.secret_file is mandatory when mounts are enabled (internal/config/config.go:1152-1153) |
| Decryption site | internal/mount/service.go:261 — "decrypting the credential here and nowhere else" |
| Rotation | **none in code.** Rotating means decrypting and re-sealing every row with an external tool |
| Loss | ErrNoCipher (service.go:35) — credential writes are refused; existing rows cannot be opened |

The file format matches the break-glass credential file: one hex string, optionally newline-terminated,
mode 0600 expected as a warning rather than a refusal (Windows reports modes differently).

**Quantum exposure: weakened, adequate.** AES-256 with a 256-bit key retains roughly 128-bit security
against Grover. Not a migration target.

The two findings here are lifecycle, not algorithm: one key for every mount with no key identifier in
the ciphertext, and no AAD. A row swap between two mounts would decrypt successfully, and rotating the
key is an out-of-band re-encryption project rather than an operation the binary supports.

## 9. BOM-07 — SHA-256 content addressing

| Attribute | Value |
| --- | --- |
| Algorithm | SHA-256 |
| Digest | 32 bytes |
| Tree layout | internal/storage/tree/tree.go:138 (hasher := sha256.New(), streaming into io.MultiWriter(f, hasher)), operation.go:45 |
| Blob layout | ROOT/ab/cd/SHA256 — internal/blob/local/local.go:68 (func (s *Store) path(h blob.Hash) string) |
| Resumable uploads | internal/upload/upload.go:1304 |
| Integrity scrub | internal/worker/scrub.go:94 re-hashes stored bytes |
| Database | blobs.sha256 unique index (internal/store/blobid_pg.go); content_scans keyed by SHA-256 |
| Embedded assets | internal/webassets/webassets.go:72 — sha256.Sum256(data) |
| Rotation | not possible or desirable; a different digest re-addresses every byte in the store |

The security claim is narrow and accurate: content whose *source* matches its address never enters
the store, and the scrub detects bytes that later disagree with their address. ADR-0007 states
plainly that the pre-upload hash is not a transport-integrity check and that a fault corrupting bytes
in flight is caught later by the scrub and the restore drill.

**Quantum exposure: weakened, adequate.** A quantum collision search against SHA-256 is not a
realistic threat, and this is a deduplication/integrity address rather than an authentication
boundary. Not a migration target.

One property worth recording because it is often mistaken for a PQC issue: content addressing means
two tenants who store identical bytes share one object. That is a pre-existing deduplication side
channel, symmetric and unaffected by quantum computers.

## 10. BOM-08 — Session tokens and capability tickets (HMAC)

internal/ticket/ticket.go. One master secret, many purpose-bound derived keys, used for browser
sessions, app passwords, share access cookies, one-shot download URLs, email verification links, SCIM
tokens, and the content-origin capability.

| Attribute | Value |
| --- | --- |
| Algorithm | HMAC-SHA256 |
| Master | at least 32 bytes, from auth.session_secret; validated at internal/config/config.go:981; env NEWCLOUD_SESSION_SECRET at :776 |
| Derivation | derive :81-83 — HMAC(master, "newcloud/v1/" + purpose) |
| MAC | sign :150-151 — HMAC(derivedKey, body) |
| Token shape | purpose.base64url(body).base64url(mac) |
| Comparison | subtle.ConstantTimeCompare |
| Payload | length-prefixed binary: subject, jti, issued, expiry, up to 64 extra claims |
| Purposes | session, apppassword, share_access, download, email_verify, scim, share_content |
| Rotation | **none.** No key ring, no kid, no overlap window |
| Wiring | cmd/newcloud/main.go:583 — ticket.NewIssuer([]byte(cfg.Auth.SessionSecret)) |

The v1 in the derivation label is a format version, not a key version: it lets a future token format
coexist with outstanding ones. Changing the master secret does not rotate anything — it invalidates
every session, share cookie, download URL and verification link simultaneously, which is why in
practice it is never done.

PurposeShareContent deserves a note because it is the only *capability* in the system: after the
share gate is satisfied on the application origin, a short-lived ticket authorises the content origin
to serve that one share's bytes. It is honoured only as a query credential on a content route and
cannot be replayed as a cookie.

**Quantum exposure: weakened, adequate.** HMAC-SHA256 with a 256-bit key retains about 128-bit
quantum security. Not a migration target. The finding is lifecycle again: a single symmetric secret
with no rotation path is a single point of compromise with an unbounded blast radius.

## 11. BOM-09 — Password hashing (Argon2id)

internal/password/password.go. The package exists because two unrelated subsystems need it — share
passwords and the break-glass administrator — and a second copy of a KDF is how two places end up
with different parameters and one of them silently weaker.

| Attribute | Value |
| --- | --- |
| Algorithm | Argon2id v1.3 (golang.org/x/crypto/argon2) |
| Parameters | Default() :38 — Time 3, Memory 64 MiB, Threads 4, KeyLen 32 |
| Test parameters | Test() — 1 pass, 8 MiB, 1 lane; must never be selected outside a test |
| Salt | 16 bytes (saltLen), stored as a prefix of the hash |
| Stored form | salt concatenated with key, as a single opaque value |
| Hash | :62, argon2.IDKey at :70 |
| Verify | :79 and :84; hex wrapper VerifyHex at :93 |
| Call sites | shares — internal/share/share.go:68 (DefaultArgon), :89, :408, :568, :577; break-glass — internal/server/breakglass.go:332 |
| Rotation | parameter change is a code change; **the stored hash does not record which parameters produced it** |

The distinction the package encodes is deliberate and correct: a human-typed secret gets a slow KDF;
a machine-generated 256-bit token does not. internal/auth/apppassword.go therefore hashes app
passwords with a single sha256.Sum256 (:98, :145) and compares in constant time (:183), because
"Argon2 on every WebDAV request would add tens of milliseconds for no security benefit".

**Quantum exposure: none material.** A memory-hard KDF is not affected by Grover in any way that
matters; the work factor is already the bottleneck.

Two non-PQC observations that belong in a cryptographic inventory: Argon2id is not FIPS-approved
(which matters only if a deployment ever needs FIPS mode), and because the parameters are supplied by
the caller rather than stored with the hash, raising them requires knowing which rows are old — a
rehash-migration gap, not a PQC one.

## 12. BOM-10 — S3 and other external services (TLS)

| Service | Transport | Where | Notes |
| --- | --- | --- | --- |
| S3-compatible object store | TLS 1.2+ via minio-go | internal/blob/s3, internal/config/config.go:238-245 | Secure *bool defaults **true** (UseTLS() :265-268); minio-go transport.go:66 sets MinVersion TLS 1.2 and nothing else, so Go's default groups apply and hybrid is offered |
| S3 request signing | SigV4 = HMAC-SHA256 over a derived key | minio-go | symmetric; not quantum-broken |
| S3 server-side encryption | sse-s3 or sse-kms with SSEKMSKeyID | config.go:239-245 | validated at startup; an unknown value is a refusal to start, not a silent fallback to plaintext |
| S3 integrity | read-back and re-hash | VerifyAfterPut, VerifyMaxBytes | off by default; doubles bytes read |
| WebDAV mounts | Go default TLS | internal/external/webdav.go:51 | https only by scheme check (:41); HTTP Basic at :91 |
| FTP mounts | **plaintext** | internal/external/ftp.go | implicit FTPS explicitly refused with ErrUnsupported |
| SMTP | TLS 1.2 minimum | internal/mail/mail.go:264-268 | InsecureSkipVerify optional; enabling it is logged at startup |
| Elasticsearch | Go default TLS | internal/search/elasticsearch.go:80-81 | InsecureSkipVerify optional; plain HTTP to a publicly routed address is warned about (config.go:1077) |

**Quantum exposure.** All of these carry credentials inside the tunnel — an S3 secret key, a WebDAV
password, an SMTP password, an Elasticsearch API key. A recorded session captured under a classical
key exchange is decryptable later, and the credentials inside it are long-lived. The mitigation is
hybrid key exchange on *both* ends: the Go client already offers it, so the question is whether the
server (MinIO, AWS, the WebDAV host, the SMTP relay, Elasticsearch) supports it. That is a deployment
question, not a code change, and it must be verified per endpoint rather than assumed.

The plaintext FTP provider is the outlier: no transport security at all, so no key exchange to
strengthen.

## 13. BOM-11 — PostgreSQL connection

| Attribute | Value |
| --- | --- |
| Driver | github.com/jackc/pgx/v5 v5.11.0 |
| sslmode default | prefer — try TLS, fall back to plaintext (pgconn/config.go:895-902) |
| Verification under prefer/allow | **off** — tlsConfig.InsecureSkipVerify = true (pgconn/config.go:941-943) |
| Verification under require | encrypted, still unauthenticated |
| Authenticated modes | verify-ca, verify-full, or sslrootcert=system (which forces verify-full) |
| Shipped deployment | sslmode=disable on an internal Docker network (deploy/docker-compose.yml:60) |
| CI | sslmode=disable against a service container |
| Reporting | cmd/newcloud/drill.go:595-604 parses sslmode and reports whether TLS is actually in effect |

That last row matters: the project already treats sslmode as a security property to be *verified*
rather than trusted, because ".../newcloud" and ".../newcloud?sslmode=disable" are the same database
(drill.go:552).

**Quantum exposure: broken** for any connection that crosses a network someone else can observe. The
wire carries audit rows, password hashes, sealed mount credentials and session material. Mitigation
on the client side is already present (Go's default hybrid groups), so the remaining requirement is
on the server: PostgreSQL 18 with ssl_groups = 'X25519MLKEM768:X25519' and
ssl_min_protocol_version = 'TLSv1.3', built against OpenSSL 3.5 or newer. PostgreSQL has no PQC
implementation of its own — it passes group names through to OpenSSL — and hybrid groups are
negotiated only on TLS 1.3. Server authentication remains classical.

sslmode=prefer is the more interesting finding than the algorithm: the default is
encrypted-but-unauthenticated, and the shipped configuration is not encrypted at all. Neither is a
PQC problem, and both matter more today than the quantum one.

## 14. BOM-12 — Backup encryption: what exists and what does not

**Exists.**

- restic repository encryption over the blob tree (deploy/backup/blob-backup.sh): symmetric,
  passphrase-derived. PQC-relevant only through Grover, and restic's cipher suite has adequate margin.
- restic integrity verification: restic snapshots ID to prove the snapshot exists, and
  restic check --read-data-subset=1/20 to read back a fifth of the repository.
- A manifest tying one dump to one snapshot: snapshot-STAMP.manifest records the database dump
  filename, the **actual** restic snapshot id (not the word "latest"), and start/finish times.
- A liveness signal: newcloud_backup_last_success_timestamp_seconds published to a textfile, so a
  stopped backup is an alert rather than something discovered during a restore.
- Structural verification of the dump: pg_restore --list must show public nodes, public users,
  public shares, public blobs and audit events, which catches "backed up an empty or wrong database".

**Does not exist.**

- Encryption of pg_dump output. deploy/backup/pg-backup.sh writes a custom-format dump with umask 077
  and nothing else. The dump contains password hashes, the sealed mount credentials, the full audit
  log and user metadata.
- Encryption of the WAL archive. archive_command is a bare cp to /mnt/wal-archive
  (deploy/docker-compose.yml:96-112, volume at :127).
- Any KMS or key-management integration; any application-managed envelope encryption; any documented
  handling of the restic repository passphrase beyond "set RESTIC_REPOSITORY".
- Any signature over a dump. Integrity is a table-of-contents check, which proves the file is not
  truncated and came from this application's schema — not that it is unmodified.

**Quantum exposure.** At rest, restic's symmetric layer is fine. In transit, a backup crossing a
network under a classical key exchange is harvest-now-decryptable, and backups are precisely the copy
that lives longest. The plaintext dump is a confidentiality gap that exists regardless of quantum
computers; it becomes more interesting only because retention is measured in weeks and offsite copies
in years.

Ordering matters and is already correct: the database dump is taken first, then the blobs
(deploy/backup/backup-all.sh). Given that content is written before the row that references it, a
write inside the window leaves an orphan blob — collectable — rather than a row pointing at bytes that
were never captured.

## 15. BOM-13 — Release and container signing

**Exists.**

- SHA256SUMS over every artefact, sorted for stable diffs (tools/release/main.go, writeChecksums).
- A CycloneDX 1.5 SBOM naming every module in the binary's graph, generated from go list -m -json for
  ./cmd/newcloud (tools/sbom/main.go).
- Version stamping verified twice in CI: --version and version must both contain the tag
  (.github/workflows/release.yml).
- -trimpath and CGO_ENABLED=0 on every build path.
- govulncheck ./... on the CI toolchain, plus gofmt and go vet gates.

**Does not exist.**

- Any signature over SHA256SUMS — no cosign, no sigstore, no minisign, no GPG, no signed tag.
- Any provenance attestation (SLSA or equivalent), any transparency log entry.
- Container image signing, and in fact no workflow that pushes an image at all; the Dockerfile is
  built locally or by compose.
- Any independent verification of the module graph at install time beyond go.sum, which is not a
  signature.

**Quantum exposure.** The checksum is fine; the missing signature is the finding — and it matters
here because the *obvious* fix (sign the checksums with a long-lived Ed25519 key) inherits exactly the
exposure described in BOM-05. The release-signing decision and the audit-signing decision should be
made together so the project does not end up with two different answers and two different key
lifetimes.

What an attacker needs today to ship a trojaned release is write access to the GitHub release, or to
whatever mirror an operator downloads from. Nothing in the artefact set detects the substitution:
binary, checksums and SBOM can all be replaced consistently.

## 16. BOM-14 — Module dependencies with a cryptographic role

| Module | Version | Cryptographic role | PQC readiness |
| --- | --- | --- | --- |
| golang.org/x/crypto | v0.58.0 | argon2 (passwords), ssh (mounts) | hybrid SSH KEX default; SSH ML-DSA only on Go 1.27+ builds |
| github.com/go-jose/go-jose/v4 | v4.1.6 (indirect) | JWS/JWK verification for OIDC | **no ML-DSA**; needs v4.1.8 (RFC 9964) |
| github.com/coreos/go-oidc/v3 | v3.21.0 | OIDC discovery, ID token verification | capability bounded by go-jose |
| golang.org/x/oauth2 | v0.37.0 | token exchange over HTTPS | Go default TLS |
| github.com/jackc/pgx/v5 | v5.11.0 | PostgreSQL, sslmode | hybrid offered via Go TLS; server-side support is the constraint |
| github.com/minio/minio-go/v7 | v7.4.1 | S3 over TLS, SigV4 | MinVersion TLS 1.2, Go default groups |
| golang.org/x/net | v0.61.0 (indirect) | HTTP/2, WebDAV plumbing | Go default TLS |
| zeebo/xxh3, klauspost/crc32, minio/crc64nvme, minio/md5-simd | as pinned | non-cryptographic checksums / SIMD helpers | not security boundaries; MD5 here is a legacy S3 ETag helper, not a signature |

Nothing in the module graph implements ML-KEM or ML-DSA directly; the PQC capability of this binary
comes entirely from the Go standard library, which is why BOM-00 is load-bearing.

## 17. Deliberately unchanged

Recorded here so the omission is a decision rather than an oversight. None of these is a migration
target under the constraint governing this work ("Do NOT propose replacing SHA-256/AES-256-GCM/HMAC/
Argon2id merely because they are not 'PQC'"):

- SHA-256 in the audit chain, content addressing, web asset digests, and app-password hashing.
- AES-256-GCM for mount credentials.
- HMAC-SHA256 for tickets and SigV4.
- Argon2id for human-chosen passwords.

Grover's algorithm halves the effective strength of a symmetric key or a hash preimage. AES-256 and
SHA-256 retain about 128-bit quantum security, which is not a feasible target and is not projected to
become one. Replacing them would add cost, new implementations and new failure modes while removing
no realistic risk.

## 18. Sources

Standards and status, retrieved 2026-12-04:

- FIPS 203 (ML-KEM), FIPS 204 (ML-DSA), FIPS 205 (SLH-DSA) — published 2024-08-13, effective
  2024-08-14: https://csrc.nist.gov/pubs/fips/203/final ,
  https://www.nist.gov/news-events/news/2024/08/nist-releases-first-3-finalized-post-quantum-encryption-standards ,
  https://www.govinfo.gov/content/pkg/FR-2024-08-14/html/2024-17956.htm
- NIST IR 8547, Transition to Post-Quantum Cryptography Standards — final 2026-10-27 (draft
  2024-11-12): https://www.nist.gov/news-events/news/2026/10/nist-report-provides-guidelines-transition-post-quantum-cryptography ,
  https://csrc.nist.gov/Projects/Post-Quantum-Cryptography
- RFC 10024, PQ/T Hybrid Key Agreement Mechanisms for TLS 1.3 — Proposed Standard, August 2026:
  https://datatracker.ietf.org/doc/rfc10024/
- RFC 10042, PQ/T Hybrid Key Exchange with ML-KEM for Use in SSH — Informational, August 2026:
  https://www.rfc-editor.org/info/rfc10042/ , https://datatracker.ietf.org/doc/html/rfc10042
- RFC 9964, ML-DSA for JOSE and COSE; go-jose v4.1.8 release:
  https://github.com/go-jose/go-jose/releases/tag/v4.1.8
- RFC 8032 (EdDSA), RFC 8446 (TLS 1.3), RFC 9106 (Argon2), FIPS 180-4, FIPS 197, FIPS 198-1,
  SP 800-38D, FIPS 186-5 — stable references, not re-dated here.
- Go release notes: https://go.dev/doc/go1.26 , https://go.dev/doc/go1.27 ,
  https://pkg.go.dev/crypto/mlkem , https://pkg.go.dev/crypto/mldsa
- Caddy post-quantum defaults: https://postquantum.report/guides/caddy ,
  https://github.com/caddyserver/caddy/issues/8065
- PostgreSQL 18 ssl_groups and OpenSSL 3.5: https://goodtls.com/postgresql
