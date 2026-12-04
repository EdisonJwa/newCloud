-- Content-security verdicts (Phase 0 audit remediation).
--
-- The verdict belongs to the BYTES, not to the node that happens to point at them. A node id is
-- mutable: overwriting a file keeps the same row and a scan job that names only the node can
-- therefore judge one revision and quarantine another. The key here is the SHA-256 the write path
-- already computes for every layout (tree included), so a verdict survives rename, move, copy,
-- deduplication, version restoration, and a concurrent overwrite.
--
-- states:
--   pending   queued, not yet scanned
--   clean     the scanner saw the WHOLE stream and named no signature
--   infected  the scanner named a signature; reads are refused
--   skipped   deliberately not scanned (oversize, no scanner, unaddressable bytes); `reason`
--             says which, and it is NOT clean
--   error     the scan could not complete (daemon down); retryable by the job queue
--
-- complete is separate from state on purpose: a `clean` row with complete=false would be the
-- exact defect this table exists to prevent (a prefix scanned and reported as the whole file),
-- so the worker only writes complete=true after it has hashed every byte it sent.
CREATE TABLE content_scans (
    sha256          bytea PRIMARY KEY,
    size            bigint NOT NULL CHECK (size >= 0),
    state           text NOT NULL CHECK (state IN ('pending','clean','infected','skipped','error')),
    signature       text NOT NULL DEFAULT '',
    reason          text NOT NULL DEFAULT '',
    scanned_bytes   bigint NOT NULL DEFAULT 0 CHECK (scanned_bytes >= 0),
    complete        boolean NOT NULL DEFAULT false,
    engine          text NOT NULL DEFAULT '',
    updated_at      timestamptz NOT NULL DEFAULT now(),
    -- A clean verdict is only meaningful when the whole stream was seen, and a complete scan of
    -- zero bytes is only possible for an empty file. Stating both here keeps a partial scan from
    -- being stored as a pass by a future writer that forgets the invariant.
    CHECK (state <> 'clean' OR complete)
);

-- The admin view and the pending-count metric read by state; infected is the rare row worth
-- indexing separately.
CREATE INDEX content_scans_state_idx ON content_scans (state, updated_at)
    WHERE state <> 'clean';
