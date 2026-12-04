# Security review — method and scope, 2026-12-04

## Scope

Phase 0 of the program: content security (antivirus lifecycle), sharing-policy enforcement,
external-storage audit consistency, and the access-control edges those touch. The baseline is
`d14ada04e80ee5d6fe73d3bdccba100e5b57e628`; findings and fixes are in
[security-findings.md](security-findings.md).

Out of scope for this pass: cryptographic review of the audit chain, OIDC implementation review,
the thumbnail decoder sandbox, and a full IDOR sweep. Prior reviews exist in
`docs/reference/review-2026-10-24.md`; their claims were not re-litigated here unless they touched
the files above.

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
