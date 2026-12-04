// Upload protocol helpers.
//
// Everything here is pure or storage-only, so the decisions that matter can be tested without a
// browser or a server: what identifies an upload, whether a picked file is the one that was being
// uploaded, and how a tus failure is named.
//
// The tus path stores no session in `localStorage` as "the truth". The record is a hint that says
// "there is probably a session at this URL, for this account, holding these bytes"; the server's
// HEAD response is what decides. That is the same rule the legacy pump documented, kept because it
// is still the right one — and the reason a restart can delete a record at any time without losing
// the user's file.

/** A stored tus upload, keyed by account + destination + name. */
export interface TusPendingRecord {
  protocol: "tus";
  /** Stable identity of the record. One in-flight upload per (account, dir, name). */
  key: string;
  accountId: string;
  dir: string;
  name: string;
  size: number;
  /** The File's lastModified. Advisory: the digest is what decides identity. */
  lastModified: number;
  /** Hex SHA-256 of the whole file, computed before the first byte is sent. */
  sha256: string;
  /** Absolute tus upload URL from the creation `Location` header. Empty until creation answered. */
  uploadUrl: string;
  /** Absolute expiry from `Upload-Expires`, or null when the server sent none. */
  expiresAt: number | null;
  /** The chunk size this record was started with, so a resume does not trip the server's cap. */
  chunk: number;
  updatedAt: number;
}

/** The server's scan state for the published content, as far as the client can see it. */
export type ScanState = "clean" | "pending" | "blocked" | "unknown";

const TUS_KEY = "wc.pendingTus.v2";

/** A week, the same window the legacy records use: long enough to return to, short enough to prune. */
const MAX_AGE_MS = 7 * 24 * 60 * 60 * 1000;

/**
 * accountScopedFingerprint is the identity of "this account's upload of these bytes to this place".
 *
 * The account is the FIRST component on purpose. Two accounts uploading the same file on one browser
 * must not see each other's session: the server would refuse the resume anyway (a session is owned),
 * but a client that offers the wrong entry turns a refusal into a confusing restart. Including the
 * digest makes "the same file, edited" a different upload, which is what makes an in-place rewrite
 * restart rather than append.
 */
export function accountScopedFingerprint(
  accountId: string,
  dir: string,
  name: string,
  size: number,
  sha256: string,
): string {
  return ["tus", accountId, dir, name, String(size), sha256.toLowerCase()].join("|");
}

/** pendingKey is the storage key: one in-flight upload per (account, destination, name). */
export function pendingKey(accountId: string, dir: string, name: string): string {
  return ["tus", accountId, dir, name].join("|");
}

function getStorage(): Storage | null {
  try {
    return typeof localStorage === "undefined" ? null : localStorage;
  } catch {
    // Private mode and sandboxed frames throw on access rather than returning null.
    return null;
  }
}

function isRecord(value: unknown): value is TusPendingRecord {
  if (typeof value !== "object" || value === null) return false;
  const r = value as Partial<TusPendingRecord>;
  return (
    r.protocol === "tus" &&
    typeof r.key === "string" &&
    typeof r.accountId === "string" &&
    typeof r.dir === "string" &&
    typeof r.name === "string" &&
    typeof r.size === "number" &&
    Number.isFinite(r.size) &&
    typeof r.lastModified === "number" &&
    typeof r.sha256 === "string" &&
    /^[0-9a-f]{64}$/i.test(r.sha256) &&
    typeof r.uploadUrl === "string" &&
    (r.expiresAt === null || typeof r.expiresAt === "number") &&
    typeof r.chunk === "number" &&
    typeof r.updatedAt === "number"
  );
}

/**
 * readTusPending returns the stored records, dropping malformed and stale ones.
 *
 * Parsed field by field rather than cast: this is `localStorage`, which another tab, an extension
 * or an older build can write to.
 */
export function readTusPending(now = Date.now()): TusPendingRecord[] {
  const storage = getStorage();
  if (!storage) return [];
  try {
    const raw = storage.getItem(TUS_KEY);
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed.filter(
      (item): item is TusPendingRecord => isRecord(item) && item.updatedAt >= now - MAX_AGE_MS,
    );
  } catch {
    return [];
  }
}

function writeTusPending(list: TusPendingRecord[], now = Date.now()): void {
  const storage = getStorage();
  if (!storage) return;
  try {
    const fresh = list.filter((r) => r.updatedAt >= now - MAX_AGE_MS);
    if (fresh.length === 0) storage.removeItem(TUS_KEY);
    else storage.setItem(TUS_KEY, JSON.stringify(fresh));
  } catch {
    // Quota or private mode: resume across reloads is unavailable, uploads still work.
  }
}

/** upsertTusPending stores one record, replacing the entry with the same key. */
export function upsertTusPending(rec: TusPendingRecord): void {
  const list = readTusPending().filter((r) => r.key !== rec.key);
  list.push({ ...rec, updatedAt: Date.now() });
  writeTusPending(list);
}

/** removeTusPending drops one record. */
export function removeTusPending(key: string): void {
  writeTusPending(readTusPending().filter((r) => r.key !== key));
}

/** clearTusPending drops every record, which is what "discard all" means. */
export function clearTusPending(): void {
  const storage = getStorage();
  try {
    storage?.removeItem(TUS_KEY);
  } catch {
    /* nothing to clear */
  }
}

/** findTusPending picks the record a picked file belongs to: same account, same name, newest first. */
export function findTusPending(
  records: readonly TusPendingRecord[],
  accountId: string,
  name: string,
): TusPendingRecord | null {
  const matches = records
    .filter((r) => r.accountId === accountId && r.name === name)
    .sort((a, b) => b.updatedAt - a.updatedAt);
  return matches[0] ?? null;
}

/** The local description of a picked file. Kept separate from `File` so the decision is testable. */
export interface LocalFile {
  name: string;
  size: number;
  lastModified: number;
}

export type ResumeDecision =
  | { action: "resume" }
  | { action: "restart"; reason: "file_changed" | "session_expired" }
  | { action: "reject"; reason: "no_match"; detail: string };

/**
 * planResume decides what to do with a record and a freshly hashed file.
 *
 * The cases are deliberately different, because the right response to each is different:
 *
 *   * **A different account** is a rejection, never a restart. The session belongs to somebody else;
 *     silently starting a new upload would move another person's half-finished transfer into this
 *     account.
 *   * **A different name** is a rejection too. That is the "picked the wrong file" mistake, and
 *     restarting would upload the wrong bytes under the wrong name.
 *   * **The same name but different bytes** is a RESTART. The server holds bytes from the old file;
 *     continuing would publish a file made of two different versions, so the session is abandoned
 *     and the new content is uploaded from zero. This is the case a size/mtime check cannot see:
 *     a file rewritten in place can keep both.
 *   * **An expired session** is a RESTART as well. The server no longer has the bytes, and the
 *     honest thing is to say so rather than fail the resume.
 *   * **Different mtime with the same digest** is a RESUME. The bytes are identical; a touch is
 *     not a content change.
 */
export function planResume(
  rec: TusPendingRecord,
  file: LocalFile,
  accountId: string,
  sha256: string,
  now = Date.now(),
): ResumeDecision {
  if (rec.accountId !== accountId) {
    return {
      action: "reject",
      reason: "no_match",
      detail: "the unfinished upload belongs to a different account",
    };
  }
  if (rec.name !== file.name) {
    return {
      action: "reject",
      reason: "no_match",
      detail: "the selected file has a different name",
    };
  }
  if (rec.expiresAt !== null && rec.expiresAt <= now) {
    return { action: "restart", reason: "session_expired" };
  }
  if (rec.sha256.toLowerCase() !== sha256.toLowerCase() || rec.size !== file.size) {
    return { action: "restart", reason: "file_changed" };
  }
  return { action: "resume" };
}

/**
 * parseUploadExpires reads `Upload-Expires`, which is an HTTP date.
 *
 * Returns null for an absent or unparseable value: an expiry the client cannot read must not be
 * treated as "expired", or a valid session would be thrown away.
 */
export function parseUploadExpires(raw: string | null | undefined, now = Date.now()): number | null {
  if (!raw) return null;
  const at = Date.parse(raw);
  if (!Number.isFinite(at)) return null;
  // A date in the past is a real answer (the session is gone), not a parse failure.
  return at > 0 ? at : now;
}

/** The stable failure vocabulary the UI translates. */
export type UploadErrorCode =
  | "cancelled"
  | "network"
  | "unauthenticated"
  | "file_too_large"
  | "chunk_too_large"
  | "too_many_uploads"
  | "quota_exceeded"
  | "pending_uploads_full"
  | "checksum_mismatch"
  | "offset_mismatch"
  | "name_conflict"
  | "locked"
  | "not_found"
  | "protocol_version"
  | "server_error"
  | "file_changed"
  | "upload_rejected"
  | "upload_failed";

/** A classified tus failure: the code the UI branches on plus the server's own words. */
export interface UploadFailure {
  code: UploadErrorCode;
  status: number;
  message: string;
}

/** bodyMessage extracts a server message from either error shape the server produces. */
export function bodyMessage(body: string): string {
  const text = body.trim();
  if (!text) return "";
  try {
    const parsed: unknown = JSON.parse(text);
    if (typeof parsed === "object" && parsed !== null) {
      const body = parsed as { error?: unknown; message?: unknown };
      if (typeof body.message === "string" && body.message) return body.message;
      if (typeof body.error === "string" && body.error) return body.error;
    }
  } catch {
    // Plain text: the tus handlers answer with `http.Error`, not JSON.
  }
  return text;
}

/**
 * classifyTusFailure maps a tus error status to the UI's vocabulary.
 *
 * The distinctions are not cosmetic. `413` can mean the FILE is over `limits.max_file_bytes` or that
 * one CHUNK is over `limits.upload_chunk_bytes`; the first is final, the second is recoverable by
 * sending smaller chunks. `507` can mean the account's quota or its staging allowance; one asks for
 * a cleanup, the other for a bigger plan. `409` carries the true offset when it is an offset
 * mismatch (the server sets `Upload-Offset`), and is a name collision when it is not.
 */
export function classifyTusFailure(input: {
  status: number;
  body?: string;
  hasOffsetHeader: boolean;
}): UploadFailure {
  const { status, hasOffsetHeader } = input;
  const body = bodyMessage(input.body ?? "");
  switch (status) {
    case 0:
      return { code: "network", status, message: body };
    case 401:
      return { code: "unauthenticated", status, message: body };
    case 403:
    case 404:
      return { code: "not_found", status, message: body };
    case 409:
      return hasOffsetHeader
        ? { code: "offset_mismatch", status, message: body }
        : { code: "name_conflict", status, message: body };
    case 412:
      return { code: "protocol_version", status, message: body };
    case 413:
      return body.toLowerCase().includes("upload_chunk_bytes")
        ? { code: "chunk_too_large", status, message: body }
        : { code: "file_too_large", status, message: body };
    case 423:
      return { code: "locked", status, message: body };
    case 429:
      return { code: "too_many_uploads", status, message: body };
    case 460:
      return { code: "checksum_mismatch", status, message: body };
    case 507:
      return body.toLowerCase().includes("staging")
        ? { code: "pending_uploads_full", status, message: body }
        : { code: "quota_exceeded", status, message: body };
    default:
      if (status >= 500) return { code: "server_error", status, message: body };
      if (status >= 400) return { code: "upload_rejected", status, message: body };
      return { code: "upload_failed", status, message: body };
  }
}

/**
 * classifyScanResponse turns the download probe's answer into a scan state.
 *
 * `423` is overloaded on this server: `scan_pending` for content awaiting a verdict, `locked` for a
 * WebDAV lock. The JSON code is what separates them, which is why the probe reads the body instead
 * of branching on the status alone.
 */
export function classifyScanResponse(status: number, body: string): ScanState {
  if (status >= 200 && status < 300) return "clean";
  let code = "";
  try {
    const parsed: unknown = JSON.parse(body);
    if (typeof parsed === "object" && parsed !== null) {
      const shape = parsed as { error?: unknown };
      if (typeof shape.error === "string") code = shape.error;
    }
  } catch {
    // Not JSON; leave the state unknown.
  }
  if (status === 423 && code === "scan_pending") return "pending";
  if (status === 409 && code === "content_blocked") return "blocked";
  return "unknown";
}

/**
 * serverContentHash reads `OC-Checksum: SHA256:<hex>` from the response that published the file.
 *
 * The final tus PATCH carries it, which gives the client a check the protocol alone does not: the
 * server reports the hash of the bytes it actually stored, and a client that computed the same digest
 * locally can tell a complete upload from a corrupted one.
 */
export function serverContentHash(raw: string | null | undefined): string | null {
  if (!raw) return null;
  const value = raw.trim();
  const colon = value.indexOf(":");
  const hex = colon >= 0 ? value.slice(colon + 1) : value;
  return /^[0-9a-f]{64}$/i.test(hex) ? hex.toLowerCase() : null;
}
