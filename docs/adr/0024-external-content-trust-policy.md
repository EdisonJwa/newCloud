# ADR-0024: External content trust and provider capability policy

- **Status:** Proposed
- **Date:** 2026-12-04
- **Implementation status:** This is a proposal. Current mounts expose `read_only` and the SFTP pin but no trust mode or capability declaration.
- **Related:** ADR-0014, ADR-0023, CS-05, CS-09

## Context

External mounts serve remote bytes live: there is no local hash, no scan verdict, and no immutable
revision. The API derives a listing id from mount + path, which identifies a namespace entry, not
content. The mount API exposes `read_only` and the SFTP pin, but no content-trust or per-operation
capability declaration, so an operator cannot tell what a mount's guarantees actually are — and the
documentation must not imply parity with local content.

## Decision

1. **Declare capabilities per operation**, validated against the configured provider: endpoint
   authentication (SFTP pin, TLS verification), stable/versioned reads, server-enforced create and
   overwrite preconditions, rename semantics, replay guarantees, receipts, reconciliation evidence.
   Default unproven capabilities to unavailable.
2. **Three explicit trust modes**, effective identically on REST and WebDAV:

| Mode | Reads | Mutations |
| --- | --- | --- |
| `strict` | Endpoint authenticated; browse under mount ACLs; serve bytes only from a verified immutable revision bound to the access decision, or through explicit local import | Require ADR-0023 plus the capabilities needed to enforce and reconcile the operation; refuse unsupported verbs before sending |
| `best-effort` | Live reads permitted and reported as unverified | Require intent; support `UNKNOWN` and manual reconciliation; refuse ambiguous create-vs-overwrite when permissions differ and preconditions are unavailable |
| `read-only` | Read paths allowed by content/endpoint policy; verification status reported independently | All mutations refused at the service boundary |

3. **SFTP strict requires an operator-verified pin.** Existing explicitly enabled, audited TOFU runs
   within its approved policy; promoting a captured pin to strict requires out-of-band verification.
   First-use capture is compare-and-set (SEC-025), and the journal binds actions to a pin revision.
4. **Provider brand, TLS/SSH transport, a ping, a size or an mtime does not establish content
   verification.** The API says which parts are verified and which are best-effort.
5. **Scan-on-import is the only way to get a local verdict.** It copies bytes into the normal
   publish+scan lifecycle (source download + destination create permissions), records the mount,
   remote path and observed revision as provenance, and applies the verdict to the copied bytes only.
   A live remote path can change after import.
6. **No new write-capable provider** is added before its consistency and authentication semantics are
   understood and declared.

## Alternatives

- **Treat remote content as equivalent to local.** Rejected: mutable paths, no content address, no
  scan verdict. It would make the documentation false.
- **Read-only for every mount.** Rejected: removes supported editing and still does not establish
  byte trust.
- **Mirror everything locally.** Rejected: adds storage and drift for a mount that promises not to
  copy.

## Consequences

Strict mode may be available for only a subset of verbs on a given provider. Mount entries stay
virtual (listing ids are not content hashes). The limitations page, API and UI must describe mode,
capabilities, verification status, and import behaviour consistently.

## Migration

Existing read-only mounts map to `read-only`; existing writable mounts map to legacy `best-effort`.
Do not infer strict from protocol or a successful ping. Keep `read_only` and virtual ids for
compatibility while adding mode, effective capabilities, endpoint-authentication status and
content-verification status. Writable-mode rollout is gated on journal coverage (ADR-0023).

## Verification

REST/WebDAV parity across modes; ACL enforcement; real-provider capability probes per verb; refusal
when evidence is missing; pin mismatch, concurrent first-use capture, audited rotation, endpoint
change during reconciliation; remote object changed after import leaves only the local copy with its
verdict; API and limitations make the same claims, and no listing id or validator is presented as a
content hash.
