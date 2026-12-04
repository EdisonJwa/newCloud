# ADR-0029: Encrypted backup and restore

- **Status:** Proposed
- **Date:** 2026-12-04
- **Implementation status:** This is a proposal. Encrypted backup/restore is an operator practice today, not a verified product capability.
- **Related:** ADR-0025, ADR-0026, deploy/backup/restore-drill.md, PQC D5

## Context

Backups are a shell/`pg_dump`/restic practice, not a product capability: PostgreSQL logical dumps
and WAL archives are plaintext unless the operator happens to encrypt them, blob/tree content is
copied by whatever tool the operator chooses, and there is no documented restore on a fresh
deployment that includes the audit anchors and mount credentials. The directive makes encrypted
backup and restore a first-class supported capability, using established formats and reviewed
tooling rather than a proprietary format.

## Decision

1. **Support two reviewed backends, not a new format:** (a) restic repositories over local/S3/SFTP
   targets, and (b) `age`-encrypted `pg_dump` archives plus an encrypted content-store archive. Both
   use maintained implementations and standard formats; the product adds orchestration, manifest,
   verification and documentation, not cryptography.
2. **Coverage is explicit.** A complete backup contains: PostgreSQL dump (schema + data), WAL/PITR
   archive when PITR is enabled, blob or tree content, audit anchors (including signature/public-key
   material), mount credential ciphertext *and* the `mounts.secret_file` key, configuration, and any
   required secrets (break-glass file, anchor signing key in its offline custody). A backup missing
   any of these is reported incomplete, not "best effort".
3. **Manifest and verification.** `newcloud backup` (and the documented shell path) writes a signed
   manifest binding dump digest, content archive digest, anchor head, schema migration version, and
   tool versions. Restore verifies the manifest before writing anything.
4. **Key custody.** The backup-encryption key is never stored in the backup. It is provisioned out of
   band and must not be recoverable from the encrypted artifact alone. Key rotation re-encrypts new
   backups; old backups remain restorable with the retired key for the documented horizon (ADR-0025).
5. **A backup is not accepted until restored.** The restore drill (existing `newcloud drill`, extended)
   restores into a fresh deployment, runs migrations to the recorded version, verifies the audit
   chain and anchors, samples blob hashes, and starts the binary against it. The drill result is the
   acceptance evidence.
6. **Restore ordering:** schema dump first, then content, then WAL replay if PITR, then anchors and
   configuration, then mount credentials and their key. The binary must refuse to serve if the
   schema is behind or the audit chain fails verification (existing startup checks).
7. **Application-managed file encryption remains a separate decision.** This ADR protects backups in
   transit and at rest; it is not E2EE (D7 non-goal).

## Alternatives

- **A proprietary encrypted backup format.** Rejected: new cryptography, new failure modes, new
  tooling; no product requirement justifies it.
- **Plaintext dumps with documented encryption advice (current).** Rejected by D5: the insecure path
  becomes the default path.
- **Only database backups.** Rejected: content, anchors and keys are part of the system of record.

## Consequences

Operators must manage a backup key and a restore drill; in exchange, backups are confidential at
rest, restorable on a fresh host, and verifiable. Backup size/time grows with content and WAL
retention.

## Migration

Existing plaintext backup scripts keep working but are marked unsupported for the encrypted profile.
The runbook gains the key-provisioning step and the restore verification. No database schema change.

## Verification

Restore from (a) a full encrypted backup, (b) a PITR point, (c) a backup missing one component
(must be detected); wrong key fails closed; tampered manifest fails; audit chain and anchors verify
after restore; mount credentials work after restore with the restored key; WAL replay stops at the
target; a fresh deployment serves after restore; drill records raw timings and hashes.
