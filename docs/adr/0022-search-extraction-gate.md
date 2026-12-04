# ADR-0022: Extraction gate for search and previews

- **Status:** Proposed
- **Date:** 2026-12-04
- **Implementation status:** This is a proposal. Current search indexing and backfill still open bytes without a verdict check; only query-time filtering exists (SEC-011/CS-10). Do not read this ADR as a current guarantee.
- **Related:** ADR-0017 (search posture), ADR-0018, ADR-0021, CS-10

## Context

Query-time filtering hides forbidden content from search results, but it does not stop that content
from being extracted, parsed and stored: the index worker and the backfill path open bytes without
consulting the scan verdict. The same is true of thumbnail generation and, by extension, any
document-preview pipeline. This matters for two reasons beyond disclosure: parsers run on
unverified, possibly malicious bytes, and derived text/renditions outlive the state that produced
them.

The search handler also matched a hit's node ID against the *current* node. A result for a previous
body can survive when the node now points at different, clean bytes. That is addressed here by
binding hits to a content identity.

## Decision

1. **Extraction eligibility is checked before bytes are opened** on every indexing, backfill,
   preview, thumbnail, retry and regeneration path. Eligibility requires an authoritative, complete,
   digest-matched `clean` decision for the exact source hash and node revision, with no active
   quarantine, and a caller that holds the content-read capability. Pending, skipped, errored,
   infected, missing and released-only content is metadata-only.
2. **Download availability policy does not grant extraction.** `unscanned_access: allow` may permit
   a download; it never permits a parser to consume the bytes or a rendition to be produced.
3. **Derivatives are state machines.** A derivative is metadata-only/absent → eligible → published →
   invalidated with removal pending. An accepted detection immediately rejects derived output at
   serving time and durably schedules stripping every affected rendition. A clean transition
   schedules extraction or regeneration only for currently eligible references.
4. **Binding.** Each indexed document stores the source content hash (and the derivative revision).
   A body-match hit is returned only if the indexed hash equals the current authorized source's
   hash, the derivative revision matches, and the caller may download. Stale hits disclose nothing.
5. **Invalidation is monotonic.** Derivative revisions increase; engine writes are conditional on
   the revision they indexed. A delayed job cannot overwrite a completed invalidation. If the engine
   is unavailable during revocation, application access is already denied and engine cleanup is
   reconciled on recovery; the lag is observable.
6. **Caches revalidate.** Thumbnail and preview responses for security-sensitive content must not
   carry an immutable private cache lifetime; they revalidate so a state change is not masked by a
   client cache. Already delivered copies cannot be recalled and are documented.

## Alternatives

- **Query-time filtering only.** Rejected: forbidden bytes still enter parsers and the index, and
  stale hits cannot be detected without a content identity.
- **Synchronous extraction on publish.** Rejected: couples upload availability to the parser.
- **Delete the whole index on any detection.** Rejected: disproportionate and loses unrelated data;
  targeted invalidation is both cheaper and auditable.

## Consequences

Files without verified-clean evidence remain downloadable under deployment policy while body search
and previews are unavailable; the UI must say "metadata only" rather than "no results". Existing
body documents without source provenance are ineligible and must be reconciled or stripped through a
bounded, audited migration.

## Migration

Gate producers and serving paths first; then mark existing body documents ineligible and rebuild
from eligible sources in bounded batches. Preserve the engine-disabled and name-only modes.

## Verification

Instrumented readers/renderers prove forbidden states never open source bytes or publish
derivatives. Test node overwrite, deduplicated references, clean→infected between open and publish,
stale backfill after invalidation, engine outage/recovery, subsequent clean regeneration, ACL
revocation, cache revalidation, and that a stale hit reveals no body match.
