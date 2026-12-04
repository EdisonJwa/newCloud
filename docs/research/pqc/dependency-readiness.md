# Dependency readiness — newCloud, 2026-12-04

Which of this project's dependencies can carry post-quantum cryptography today, which cannot, and what
would have to change. Every version below is what the tree pins, not what is available upstream.

Readiness verdicts:

| Verdict | Meaning |
| --- | --- |
| **ready** | The pinned version already offers the relevant PQC capability, and no code change is needed to obtain it |
| **ready, operator action** | The capability exists but depends on a peer, a server, or a configuration outside this repository |
| **not ready** | The pinned version lacks the capability; a version bump is required |
| **not applicable** | The dependency has no PQC-relevant role |

## 1. Summary

| Component | Pinned | PQC-relevant capability | Verdict |
| --- | --- | --- | --- |
| Go toolchain (minimum) | 1.27.0 | ML-KEM and ML-DSA | ready |
| Go toolchain (CI) | 1.27.4 | as above | ready |
| Go toolchain (release) | 1.27.4 (pinned) | as above | ready |
| Go toolchain (image) | golang:1.27.4-bookworm | as above | ready |
| Go toolchain (dev workstation, measured) | 1.27.3 | ML-KEM, ML-DSA, x509 ML-DSA, TLS MLDSA*, SSH ML-DSA | ready |
| golang.org/x/crypto | v0.58.0 | SSH hybrid KEX default; SSH ML-DSA on 1.27+ | ready (KEX) |
| github.com/go-jose/go-jose/v4 | v4.1.6 (indirect) | no ML-DSA | **not ready** |
| github.com/coreos/go-oidc/v3 | v3.21.0 | bounded by go-jose | not ready (inherited) |
| golang.org/x/oauth2 | v0.37.0 | none needed | not applicable |
| github.com/jackc/pgx/v5 | v5.11.0 | hybrid KEX via Go TLS defaults | ready, operator action |
| github.com/minio/minio-go/v7 | v7.4.1 | hybrid via Go TLS defaults | ready, operator action |
| golang.org/x/net | v0.61.0 (indirect) | Go TLS defaults | ready |
| Caddy | not pinned by this repo | x25519mlkem768 default from 2.10 | ready, operator action |
| OpenSSL (behind nginx/PG) | not pinned by this repo | ML-KEM from 3.5 | ready, operator action |
| PostgreSQL server | 17 in CI, 18 needed for ssl_groups | hybrid groups via OpenSSL | not ready in CI |
| OpenSSH server (peer) | not pinned | mlkem768x25519-sha256 default from 10.0 | ready, operator action |
| restic | **not pinned by the backup scripts** | symmetric only | not applicable (PQC), pinning gap |
| FIPS 140-3 Go module | not selected | v1.0.0 excludes crypto/mldsa | ready only on v1.26.0+ |

## 2. The Go toolchain is the whole story

For this binary, PQC capability comes from the standard library and nowhere else. There is no
BoringCrypto, no cgo, no OpenSSL linkage: CGO_ENABLED=0 and -trimpath on every build path
(tools/release/main.go, deploy/Dockerfile). So "does newCloud support ML-DSA" is exactly the
question "which Go version compiled it".

| Version | crypto/mlkem | TLS hybrid groups | crypto/mldsa | TLS ML-DSA sigs | x509 ML-DSA | SSH ML-DSA |
| --- | --- | --- | --- | --- | --- | --- |
| 1.24 | yes | X25519MLKEM768 | no | no | no | no |
| 1.25 | yes | X25519MLKEM768 | no | no | no | no |
| 1.26 | yes (+Encapsulator, +mlkemtest) | + SecP256r1MLKEM768, SecP384r1MLKEM1024 | no | no | no | no |
| 1.27 | yes | + MLKEM1024 (opt-in) | **yes** | **MLDSA44/65/87, default-advertised** | **yes** | **yes** (not under FIPS v1.0.0) |

Measured on the development workstation: go1.27.3 windows/amd64. Every supported build context now
uses a 1.27 toolchain, so this is no longer the only environment with crypto/mldsa.

### 2.1 The skew, and how it was closed

Until 2026-12-04 the build contexts resolved to different Go versions:

| Environment | Resolves to (before) | Source |
| --- | --- | --- |
| go.mod minimum | 1.26.0 | go.mod line 3 |
| CI: test, vet, windows, web, vulncheck | 1.26.11 | .github/workflows/ci.yml |
| Release | whatever setup-go picked for go.mod | .github/workflows/release.yml: go-version-file: go.mod |
| Container | Go 1.26 in golang:1.26-bookworm | deploy/Dockerfile |
| Developer build | 1.27.3 | go version |

That produced two consequences: a released binary could not verify or produce ML-DSA, and the same
source had different algorithm availability per builder because
golang.org/x/crypto@v0.58.0/ssh/mldsa.go carries the constraint

    //go:build go1.27 && !fips140v1.0

so SSH ML-DSA host-key algorithms were compiled into a developer's local binary and into no CI,
release, or container binary.

Both were closed by PQC-A on 2026-12-04: go.mod declares 1.27.0, CI, release and the container image
pin 1.27.4, and the developer build is 1.27.3. Every supported build now has crypto/mldsa and SSH
ML-DSA. The only remaining divergence is between patch releases of the same language version, which
does not change algorithm availability.

### 2.2 What raising the floor cost

Moving go.mod to 1.27 unlocked crypto/mldsa and SSH ML-DSA everywhere, at the price of:

- dropping users on 1.26 (the Go release policy supports the two most recent majors, so 1.27 was within
  the supported window as of 2026-12);
- updating the CI, release and Dockerfile pins in one change;
- re-validating the FIPS story, because crypto/mldsa is unavailable under the FIPS 140-3 Go module
  v1.0.0 and available under v1.26.0 or later. The repository does not set GOFIPS140 today, so this is
  latent rather than active — but a deployment that turns it on would silently lose ML-DSA.

The change was made as an isolated toolchain bump, with golden byte-compatibility tests pinning every
persisted format and passing under both go1.26.11 and go1.27.4.

## 3. Per-dependency detail

### 3.1 golang.org/x/crypto v0.58.0

Two roles: Argon2 for passwords, SSH for mounts.

Argon2: no PQC relevance, adequate margin, not a migration target.

SSH: ssh/common.go:87 puts KeyExchangeMLKEM768X25519 first in supportedKexAlgos and :99 puts it first
in defaultKexAlgos; ssh/kex.go:407-409 registers mlkem768WithCurve25519sha256, implemented in
ssh/mlkem.go on crypto/mlkem. The constant is annotated "supported from Go 1.24". Because
internal/external/sftp.go does not set Config.KeyExchanges, the hybrid group is already the client's
first preference — the mount path is post-quantum for key establishment today, in every build.

What is missing is not capability but policy: nothing in this repository records *which* KEX was
negotiated, and nothing prevents a future change from pinning a classical list.

### 3.2 github.com/go-jose/go-jose/v4 v4.1.6 (indirect)

The blocker. ML-DSA for JOSE is RFC 9964 (ML-DSA-44/65/87 algorithms plus the AKP JWK type, and
deliberately no HashML-DSA algorithm). Support landed in go-jose v4.1.8 and requires Go 1.27 or newer,
which is why it interacts with 2.2.

Practical impact today is zero, because Pocket ID signs with a classical algorithm. The impact becomes
total the day an IdP switches: verification fails closed, and every interactive login stops. That is
the right failure direction, but it means the client must move first.

The size constraint matters for planning, not for correctness: about 3.3 KB per signature, roughly
4.4 KB base64url. Fine in a JSON response body; not fine in a URL or a cookie.

### 3.3 github.com/coreos/go-oidc/v3 v3.21.0

Discovery, JWKS caching by kid, and ID-token verification delegated to go-jose. No independent PQC
capability, so its readiness is go-jose's readiness. One useful property: RemoteKeySet refetches on an
unknown kid, so an IdP that rotates to an ML-DSA key produces a refetch, not a stale-key failure.

### 3.4 github.com/jackc/pgx/v5 v5.11.0

No TLS configuration of its own beyond sslmode handling. pgconn/config.go:895-902 defaults sslmode to
prefer; :941-943 sets InsecureSkipVerify for allow and prefer. Otherwise it builds an empty
tls.Config, which means Go's defaults apply and hybrid groups are offered.

So the client is ready and the server is the constraint: PostgreSQL 18 with ssl_groups, built against
OpenSSL 3.5 or newer, with ssl_min_protocol_version = TLSv1.3. There is no PQC inside PostgreSQL — it
passes names through — and hybrid groups do not negotiate on TLS 1.2. Managed offerings differ, and a
proxy in front of the database may not support hybrid groups even when the server does.

The readiness item worth fixing first is not the group: it is that prefer is unauthenticated and the
shipped compose file is plaintext.

### 3.5 github.com/minio/minio-go/v7 v7.4.1

transport.go:66 sets MinVersion: TLS 1.2 and nothing else, so Go's default group list applies.
internal/config/config.go:238 defaults Secure to true via UseTLS() (:265-268), so the client asks for
https unless the operator explicitly disables it. Ready on the client side; the server must support the
group.

### 3.6 Caddy (operator-supplied, not pinned here)

2.10.0 (April 2025) enabled x25519mlkem768 by default; 2.11.x orders X25519MLKEM768, X25519, P-256 and
requires Go 1.26. Neither Caddyfile in deploy/ overrides curves, so defaults apply.

Three operational problems remain, none of them Caddy bugs:

1. No minimum version is documented, so a deployment on 2.9 or older is classical-only and looks
   identical from the inside.
2. Adding a tls { curves } block "for compatibility" silently removes the property.
3. Caddy cannot log the negotiated group (caddyserver/caddy issue #8065, open), so verification is an
   external scan rather than a log grep.

### 3.7 nginx or another proxy (operator-supplied)

No support comes from this repository. Hybrid groups require OpenSSL 3.5 or newer (released April 2025,
LTS) plus an explicit group configuration; a distro nginx linked against 3.0 or 3.2 is classical-only
regardless of configuration. There is nothing to document beyond "check the linked OpenSSL version",
which is exactly why the reference deployment uses Caddy.

### 3.8 PostgreSQL server

CI uses postgres:17, which cannot do ssl_groups. That is fine for tests — they run sslmode=disable over
a container network — but it means no test in this repository exercises a TLS database connection at
all, let alone a hybrid one. A readiness claim about the database wire is therefore unverified by CI.

### 3.9 OpenSSH server (peer)

mlkem768x25519-sha256 became the default KEX in OpenSSH 10.0 (April 2025); 10.1 added a client warning
when a non-PQ KEX is negotiated and 10.6 added the server-side equivalent. Because the client here
already prefers the hybrid group, any modern peer negotiates it. An old peer that does not offer it
falls back silently to curve25519-sha256 — the same invisibility problem as Caddy, with the difference
that OpenSSH at least warns.

### 3.10 restic

Not pinned by deploy/backup/blob-backup.sh, which is itself a readiness finding: a tool with a security
role (repository encryption, integrity checking) is resolved from PATH at run time. Its cryptography is
symmetric and not a PQC target, but the version drift is real — the scripts rely on
--read-data-subset and on --json emitting a summary object with a snapshot id.

### 3.11 Container bases

deploy/Dockerfile uses node:24-bookworm, golang:1.27.4-bookworm and
gcr.io/distroless/static-debian12:nonroot, all by tag and none by digest. There is no image build
attestation and no signing step. Unrelated to PQC, directly relevant to the supply-chain threat.

## 4. What each migration candidate is blocked on

| Candidate | Blocked on | Blocking component |
| --- | --- | --- |
| (a) hybrid TLS and SSH key establishment | nothing in code; documentation and verification only | proxy version, peer support |
| (b) versioned audit signatures | nothing — the Go 1.27 floor was raised on 2026-12-04 | design decision |
| (c) evidence renewal without rewriting records | nothing — it is a new artefact plus a verifier flag | design decision |
| (d) crypto policy and key lifecycle | nothing — it is design plus additive format fields | decision |
| (e) release authenticity | a signature scheme choice; ideally shared with (b) | decision |
| (f) app-managed encryption / KMS | nothing technically; depends on (d) for key identifiers | decision |

Only (b) has a hard external blocker, and it is one version number in four files. Everything else is
a decision, which is the useful conclusion: this project is not waiting on the ecosystem, it is waiting
on itself.

## 5. Sources

- Go 1.26 release notes: https://go.dev/doc/go1.26 ; Go 1.27 release notes: https://go.dev/doc/go1.27
- crypto/mlkem: https://pkg.go.dev/crypto/mlkem ; crypto/mldsa: https://pkg.go.dev/crypto/mldsa
- Go issue for the crypto/mldsa API: https://github.com/golang/go/issues/77626
- Go 1.27 ClientHello growth and middlebox interference:
  https://github.com/golang/go/issues/82553 , https://github.com/golang/go/issues/81199 ,
  https://github.com/golang/go/issues/79626
- go-jose ML-DSA release: https://github.com/go-jose/go-jose/releases/tag/v4.1.8
- RFC 9964 (ML-DSA in JOSE and COSE)
- Caddy post-quantum defaults: https://postquantum.report/guides/caddy ;
  https://census.cryptoserve.dev/landscape/projects/caddy ; https://github.com/caddyserver/caddy/issues/8065
- OpenSSL 3.5 and PostgreSQL 18 ssl_groups: https://goodtls.com/postgresql
- OpenSSH 10.0 default KEX: https://www.ietf.org/archive/id/draft-ietf-sshm-mlkem-hybrid-kex-10.html
  and RFC 10042, https://www.rfc-editor.org/info/rfc10042/
- RFC 10024 (PQ/T hybrid key agreement for TLS 1.3): https://datatracker.ietf.org/doc/rfc10024/
