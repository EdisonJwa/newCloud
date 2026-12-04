# Security review — method and scope, 2026-12-04

## Scope

Phase 0 of the program: content security (antivirus lifecycle), sharing-policy enforcement,
external-storage audit consistency, and the access-control edges those touch. The baseline is
`d14ada04e80ee5d6fe73d3bdccba100e5b57e628`; findings and fixes are in
[security-findings.md](security-findings.md).

Out of scope for this pass, and **not to be treated as accepted because Phase 0 was reviewed**:

| Area | Why it was excluded | Where it is tracked |
| --- | --- | --- |
| IDOR/BOLA sweep | Phase 0 covered the routes it changed; a systematic sweep of every id-addressed route and every cross-namespace read is separate work. The route-coverage guard (`TestIDORTableCoversEveryIdRoute`) proves every id route has *a* case or a written exemption, not that every case is exhaustive. | CS-21 |
| Cross-namespace authorization | Team Spaces do not exist yet as a first-class namespace; the current creator-bound space inherits personal-tree authorization. | CS-06 (design), CS-21 |
| OIDC and session lifecycle | Only touched where content routes depend on it. Discovery, JWKS rotation, back-channel logout, session fixation and token replay were not re-audited. | CS-22 |
| Audit cryptography | Hash chain and Ed25519 anchors were not re-reviewed; the program's PQC workstream does the inventory. See `docs/research/pqc/`. | CS-23 |
| Thumbnail and document-processing isolation | The decoder sandbox, resource limits and malformed-input behaviour were not audited. | CS-24 |
| SSRF | The mount SSRF guard was read; a full review of every outbound request (webhooks, mail, search, S3, OIDC, mounts) was not performed. | CS-25 |
| Resource exhaustion | No systematic review of memory/CPU/disk amplification per request. | CS-26 |
| Content integrity | Blob corruption detection is covered by the scrub and the content-missing path, but a full integrity model (end-to-end hash verification on every read) was not audited. | CS-27 |
| External storage trust boundaries | Mount semantics, credential handling and the new SFTP pin were reviewed narrowly; provider-specific trust is not accepted as a class. | CS-05 / CS-09 |
| PQC and cryptographic agility | New research workstream; see `docs/research/pqc/`. | PQC-01 |

Prior reviews exist in `docs/reference/review-2026-10-24.md`; their claims were not re-litigated
here unless they touched the files above.

## Method

1. **Source first.** Every claim in the program brief was re-derived from the tree at HEAD. README,
   ADRs, and prior review documents were treated as hypotheses.
2. **Reproduce, then fix.** Each confirmed issue got a regression test that fails on the old
   behaviour before the fix landed. Tests that encoded the old (unsafe) outcome were updated only
   when the new outcome is strictly stronger, and the reason is in the test comment.
3. **Both backends.** New store behaviour is exercised by `internal/storetest`'s shared suite, which
   runs the in-memory and PostgreSQL implementations against the same cases. The suite caught one
   real omission (the memory commit path dropped the new map).
4. **Independent review.** The changes are queued for the independent reviewer agent; its verdict is
   recorded in the final report, not asserted here.

## Constraints and what they mean

- **No PostgreSQL instance was reachable.** Migration `0027` and `scan_pg.go` are unexecuted at
  runtime. The conformance test skips the PG half; CI must run it. Findings that depend on SQL
  semantics are marked as needing that run.
- **No Docker and no clamd.** The protocol tests use a real TCP listener speaking INSTREAM and the
  worker tests use the `av.Scanner` interface. That proves framing and consequences, not
  interoperability with a live ClamAV build.
- **No real external storage.** The external-mount audit change is verified by code inspection and
  the existing mount tests, not by fault injection against a remote server.

## Properties the fixes are meant to establish

- A stored byte sequence has exactly one verdict, identified by its SHA-256.
- `clean` implies the scanner consumed every byte and those bytes hashed to the recorded address.
- No local read path serves bytes whose verdict is not `clean` under the default posture.
- A detection cannot be erased by a retry, a duplicate job, or a later clean write; only an
  audited administrator release can replace it.
- A sharing-policy refusal is decided on the server for create and every mutation shape.
- A remote write whose audit record failed is never reported as a success.

## Residual risk

Stated plainly, because the product's claim is honest failure semantics:

- Infected bytes remain in the content store; there is no forensic quarantine namespace.
- External mounts and `newcloud export` read bytes outside the lifecycle.
- Search indexes pending content before a verdict; query-time filtering prevents disclosure but an
  index operator can read the text.
- A ClamAV signature update does not invalidate prior clean verdicts.
- The remote-audit fix reports failure but cannot make the remote operation and the audit append
  atomic; reconciliation is manual until an intent journal exists.
