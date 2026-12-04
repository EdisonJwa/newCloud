# ADR-0023: Durable external-operation journal

- **Status:** Proposed
- **Date:** 2026-12-04
- **Implementation status:** This is a proposal. Current external mutations still audit after the remote operation and answer 503 when the audit fails; there is no journal.
- **Related:** ADR-0014 (external mounts), ADR-0024 (external trust), CS-05, CS-09

## Context

REST and WebDAV perform remote mutations first and write the success audit row afterwards. When the
audit append fails, the client gets `503 audit_unavailable_after_remote_write` — honest, but the
remote change already happened and exists nowhere in the chain. There is no durable intent, no
operation identifier, no idempotency, and no reconciliation path. PostgreSQL and a remote provider
cannot commit atomically; any design that claims otherwise is wrong.

## Decision

1. **Intent before mutation.** Every remote mutation goes through one journal and dispatcher.
   Authorization, size/policy checks and provider-capability checks run first. The operation intent
   and its audit entry commit in one local transaction **before** dispatch. If the local commit
   fails, nothing is sent. Credentials and raw payloads never enter the journal.
2. **Stable operation ID** used for dispatch, status, duplicate detection and reconciliation. The
   journal records actor, mount and authenticated endpoint revision (including the SFTP host-key
   pin revision), normalized source/destination, operation type, intended preconditions, capability
   and policy snapshot, and replay information.
3. **Idempotency.** Where the provider or client supports it, a client idempotency key is bound to
   actor + mount + request fingerprint; a duplicate returns the existing status, and a mismatched
   fingerprint is a conflict. Dispatch is durably claimed before sending.
4. **Outcomes are three-valued:** `CONFIRMED_SUCCESS` (with provider evidence),
   `CONFIRMED_FAILURE` (evidence establishes no mutation), `UNKNOWN` (a mutation or partial effect
   may have occurred). The final state and its audit event commit together; success is reported only
   after that commit.
5. **Recovery.** On restart, incomplete dispatches are reconciled with authenticated provider
   receipts, operation IDs or binding preconditions. Path existence, size or mtime alone cannot
   prove attribution. Every reconciliation attempt and operator resolution is audited. Retry only
   with an enforceable replay guarantee and the required payload. Never redirect reconciliation to a
   changed endpoint or a different SFTP identity without an audited operator decision.
6. **Modes.** `strict` permits a mutation only when the authorized operation and its recovery
   outcome can be established; `best-effort` still requires intent and allows explicit `UNKNOWN`
   with manual reconciliation; `read-only` never dispatches. See ADR-0024.
7. **No false atomicity claim.** The API and docs say PostgreSQL and the remote commit
   independently, and `UNKNOWN` is a first-class answer with an operation ID.

## Alternatives

- **Post-mutation logging (current).** Rejected: loses the only durable attribution exactly when it
  is needed.
- **Outbox with unconditional retry.** Rejected: retrying a non-idempotent remote operation can
  duplicate the effect.
- **Two-phase commit across PostgreSQL and the provider.** Not available; claiming it would be
  fiction.

## Consequences

Some operations will return `UNKNOWN` and require an operator, and strict mode will refuse verb
combinations whose guarantees cannot be established. That is the price of never reporting a change
that may not exist as success, and never overflowing an unrecorded remote mutation.

## Migration

Additive journal and status fields; existing completed audit history is untouched. Both protocol
surfaces cut over together per mount. Existing success responses stay where the outcome is
confirmed. The audit-failure `503` becomes the `UNKNOWN` path.

## Verification

Inject failure before intent commit, after claim before send, after provider commit before
acknowledgement, and after acknowledgement before outcome commit. Cover duplicate requests, changed
preconditions, concurrent remote writers, oversize uploads of unknown length, partial recursive
mutations, provider outages, SFTP mismatch/rotation, and restart reconciliation. Assert zero remote
mutations when intent fails and no automatic replay without a proven guarantee.
