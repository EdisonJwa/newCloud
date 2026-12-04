# ADR-0027: Evidence renewal for long-lived audit claims

- **Status:** Proposed
- **Date:** 2026-12-04
- **Implementation status:** This is a proposal. No renewal format or timestamping exists yet.
- **Related:** ADR-0026, ADR-0025, PQC-C

## Context

Checkpoints and their Ed25519/ML-DSA signatures are the durable evidence that an audit chain existed
in a given state on a given day. Algorithms age, keys retire, and timestamp trust chains expire. A
new signature produced today does not prove that the evidence existed earlier, and cannot repair an
already compromised chain. Renewal must therefore happen **while the original evidence is still
trustworthy**, and it must preserve the original bytes rather than replace them.

## Decision

1. **A renewal package is additive.** It contains a canonical inventory of the exact checkpoint
   files covered: chain id, covered interval, ordered artifact identities, byte lengths and digests,
   latest head and count, the verification policy and signer ids. Original checkpoint and event bytes
   are never modified.
2. **Signed by a dedicated renewal key** (ADR-0025), separate from the live checkpoint signer, with
   independent custody/operators and its own verification trust.
3. **Independently timestamped.** Obtain a trusted RFC 3161 timestamp over the complete signed
   package and publish its digest and receipt to separately controlled append-only storage.
4. **Preserve everything needed to judge later:** original public keys, trust policies, anchor
   receipts, timestamp chain/validation material, and any archived events needed to substantiate an
   event-level claim. Renewal packages live outside the checkpoint reader's input directory so they
   cannot be mistaken for checkpoints.
5. **Cadence:** at least annually, and sooner when an algorithm, trust anchor, timestamp service or
   key approaches the end of its trustworthy life. When migrating digest algorithms, rehash original
   evidence and prior renewal material while the old digest is still trustworthy.
6. **Report gaps:** missing/late renewals, missing objects, untrusted timestamps, and compromise
   intervals are findings, not silent pass. The verifier distinguishes "checkpoint evidence
   verified" from "full event chain verified".

## Alternatives

- **Re-sign the live directory periodically.** Simpler, but gives the live system control over what
  is presented as historical evidence and adds nothing independent.
- **Rely on the original signatures alone.** They age out; when the algorithm or key is no longer
  trustworthy there is no later attestation.
- **Replace old checkpoints with renewed ones.** Prohibited: destroys the original evidence.

## Consequences

Operational cost: annual ceremony, timestamp service dependency, independent custody, and archive
maintenance. In exchange, the chain's existence can be attested by evidence produced while the
original trust was intact.

## Migration

Start by renewing the existing chain with an Ed25519 renewal key under the current policy; the
package format is versioned so a later ML-DSA renewal can cover both the original checkpoints and
the earlier renewal packages. No historical file changes.

## Verification

Renewal of a synthetic chain with known checkpoints; tampered/missing checkpoint detected; expired
timestamp rejected; untrusted renewal key rejected; original bytes unchanged (digest comparison);
historical verification still works without the renewal key; compromise-interval reporting;
offline verification with archived timestamp material; independent cryptography review.
