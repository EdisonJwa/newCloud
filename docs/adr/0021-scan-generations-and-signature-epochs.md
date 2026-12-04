# ADR-0021: Scan generations, engine identity, and signature epochs

- **Status:** Proposed
- **Date:** 2026-12-04
- **Implementation status:** This is a proposal. Scan generations are absent, and a rescan resets the row to `pending` (`ResetBlobScan`); last-verdict availability during re-evaluation is not implemented.
- **Related:** ADR-0018, ADR-0020, CS-04

## Context

The verdict store enforces monotonic state precedence, which stops a late retry from erasing a
detection and stops a clean write from replacing an infection. It does not order *executions*: a
rescan resets the row to `pending`, an older in-flight completion can then write the new row, and a
release can be followed by a stale infected result re-quarantining the content. The verdict also
records only `engine: clamd`, with no engine build or signature-database epoch, so a signature
update cannot be acted on systematically.

## Decision

Track six facts separately:

| Fact | Meaning |
| --- | --- |
| Content identity | SHA-256 plus verified byte count |
| Execution generation | one request to evaluate the content under a target scanner configuration |
| Engine identity | scanner implementation and build/version |
| Signature epoch | signature-database set used |
| Administrative override | release decision with actor, reason, and scope |
| Effective access | derived from accepted evidence, release state, and current policy |

1. **Schedule a generation in one transaction** with its job. Coalesce equivalent concurrent
   requests for the same active target; an explicit replacement request or epoch change advances
   the generation.
2. **Jobs dedupe by (hash, generation).** A worker completion performs a compare-and-set on the
   hash, the active generation, the expected decision revision, and its attempt token. It reports
   `applied`, `stale`, or `duplicate`. Only `applied` may change access, quarantine, notifications
   or derivative eligibility. Stale evidence is retained for investigation, and a stale detection
   may raise an alert or schedule a current-generation rescan.
3. **The last authoritative decision stays in force during re-evaluation.** Previously clean
   content remains readable under the current policy while a new generation is pending, skipped or
   errored; first-time content follows the existing unscanned/oversize policy. An accepted detection
   blocks immediately. A clean rescan alone cannot clear an active quarantine — release is explicit.
4. **Release fences the revision it reviewed.** The release names the detection generation and the
   decision revision; it advances the revision and invalidates outstanding attempts based on the
   prior decision.
5. **Record the engine and epoch actually used.** If a clamd reload/restart leaves provenance
   ambiguous, the execution is recorded unverified for the target epoch and requeued only after a
   stable configuration is observed. A database change schedules a bounded, resumable sweep without
   clearing prior decisions.
6. **Policy is explicit.** Whether content must be re-verified under the newest epoch before being
   served is a deployment policy, not an assumption. The default keeps last-verdict availability.

## Alternatives

- **State precedence alone.** Rejected: cannot order same-epoch requests or fence a release.
- **A global per-hash lock for the whole scan.** Rejected: read and write latency would depend on
  scanner latency.
- **Timestamp-only ordering.** Rejected: clock skew and same-second completions make it ambiguous.

## Consequences

The admin screen can show "last verified verdict" and "re-evaluation in progress" simultaneously,
including the age of the verdict. A deployment choosing newest-epoch-only availability accepts a
read outage during sweeps; that is a documented policy choice.

## Migration

Legacy complete-clean records are adopted with unspecified historical engine/epoch provenance and
marked as such. Infected decisions and legacy releases are preserved. Generation-less jobs are
drained or replaced before the new completion path becomes authoritative; a legacy node-only job may
schedule a scan but cannot write an authoritative verdict.

## Verification

PostgreSQL and in-memory: competing rescans, overlapping retries, release racing completion, stale
clean and infected results, audit rollback; no read outage during a sweep; immediate block on an
accepted detection; live clamd restart/reload; rejected completions cause no side effects.
