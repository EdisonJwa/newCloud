// Uploads: the protocol switch and the one entry point the views call.
//
// ADR-0016 moved resumable uploads to tus and keeps the bespoke `/api/files/uploads` protocol for
// one release. That means two working paths, and this file is the switch between them:
//
//   * `wc.uploadProtocol` in `localStorage` selects "tus" (the default) or "legacy";
//   * `VITE_UPLOAD_PROTOCOL` sets the default for a build, so a deployment can pin the old path
//     without every user changing a setting;
//   * `setUploadProtocol` changes it at runtime, which is what makes a rollback a switch rather
//     than a redeploy.
//
// The two paths differ in what they can promise, and the result shape says which promises were
// kept rather than pretending they are equal:
//
//   | property                    | tus              | legacy            |
//   |-----------------------------|------------------|-------------------|
//   | account-scoped resume       | yes              | no (name+size+mtime) |
//   | changed-file detection      | whole-file digest| name+size+mtime   |
//   | checksum on every chunk     | yes (server checks) | no             |
//   | cancel mid-upload           | yes              | between chunks    |
//   | expiry from the server      | Upload-Expires   | none              |
//
// The legacy module is kept verbatim in `upload-legacy.ts` on purpose: it is code on borrowed time,
// and refactoring a fallback nobody will maintain again is how it grows bugs nobody is looking for.

import { api, APIError } from "./api";
import type { FileNode } from "./types";
import { CHUNK_THRESHOLD, discardLegacy, readLegacyPending, resumeLegacy, uploadLegacy } from "./upload-legacy";
import { runTusUpload, isUploadError, UploadError, TUS_CHUNK_BYTES } from "./upload-tus";
import {
  clearTusPending,
  findTusPending,
  readTusPending,
  removeTusPending,
  type ScanState,
} from "./upload-protocol";

export { CHUNK_THRESHOLD, isUploadError, UploadError, TUS_CHUNK_BYTES };
export type { ScanState };

/** The protocols this client can speak. */
export type UploadProtocol = "tus" | "legacy";

const PROTOCOL_KEY = "wc.uploadProtocol";

function buildDefault(): UploadProtocol {
  try {
    // Vite replaces `import.meta.env` with its static object at build time. The `typeof` guard keeps
    // this module loadable by the Node test runner, which has no `import.meta.env`.
    const env =
      typeof import.meta !== "undefined"
        ? (import.meta as { env?: Record<string, string | undefined> }).env
        : undefined;
    const value = env?.VITE_UPLOAD_PROTOCOL;
    if (value === "legacy" || value === "tus") return value;
  } catch {
    /* no build-time value: the default below applies */
  }
  return "tus";
}

let current: UploadProtocol | null = null;

/** uploadProtocol reports the active protocol: the stored choice, else the build default, else tus. */
export function uploadProtocol(): UploadProtocol {
  if (current) return current;
  try {
    const stored = typeof localStorage === "undefined" ? null : localStorage.getItem(PROTOCOL_KEY);
    if (stored === "legacy" || stored === "tus") {
      current = stored;
      return stored;
    }
  } catch {
    /* private mode */
  }
  current = buildDefault();
  return current;
}

/** setUploadProtocol switches the path for this browser. It is the rollback switch, not a migration. */
export function setUploadProtocol(protocol: UploadProtocol): void {
  current = protocol;
  try {
    localStorage.setItem(PROTOCOL_KEY, protocol);
  } catch {
    /* the in-memory value still applies for this tab */
  }
}

/** The outcome both protocols report, with the properties each one actually delivered. */
export interface UploadResult {
  node: FileNode | null;
  dir: string;
  name: string;
  sha256: string;
  /** True when the server reported the same digest on the response that published the file. */
  verified: boolean;
  /** The content-security state, as far as the client can see it. */
  scan: ScanState;
  resumed: boolean;
  protocol: UploadProtocol;
}

/** The stored record either protocol might have, for the resume panel. */
export interface PendingSummary {
  protocol: UploadProtocol;
  key: string;
  name: string;
  dir: string;
  size: number;
  /** Bytes the server is believed to have, for a progress hint. 0 when unknown. */
  offset: number;
  /** Absolute expiry, when the server told us one. */
  expiresAt: number | null;
  /** Hex digest, empty on the legacy path. */
  sha256: string;
}

export interface RunOptions {
  dir: string;
  file: File;
  accountId?: string;
  signal?: AbortSignal;
  onProgress?: (sent: number, total: number) => void;
  onHashing?: (hashed: number, total: number) => void;
}

/**
 * resolveAccountId returns the signed-in account's id.
 *
 * A missing id is not a reason to refuse an upload: it is fetched. The id is what makes the
 * fingerprint account-scoped, so guessing or omitting it would defeat the property the tus path
 * exists to provide.
 */
async function resolveAccountId(accountId?: string): Promise<string> {
  if (accountId) return accountId;
  try {
    const me = await api.me();
    return me.id;
  } catch (err) {
    throw new UploadError({
      code: err instanceof APIError && err.status === 401 ? "unauthenticated" : "upload_failed",
      status: err instanceof APIError ? err.status : 0,
      message: err instanceof Error ? err.message : "",
    });
  }
}

/** pendingFor lists the records for one account, newest first. */
export function pendingFor(accountId: string): PendingSummary[] {
  const tus = readTusPending()
    .filter((r) => r.accountId === accountId)
    .map((r) => ({
      protocol: "tus" as const,
      key: r.key,
      name: r.name,
      dir: r.dir,
      size: r.size,
      offset: 0,
      expiresAt: r.expiresAt,
      sha256: r.sha256,
    }));
  // The legacy records carry no account: they predate it. They are listed for every account, which
  // is exactly the shared-browser leak the tus path closes — and the reason the legacy path shows
  // them rather than hiding state it cannot attribute.
  const legacy = readLegacyPending().map((r) => ({
    protocol: "legacy" as const,
    key: r.id,
    name: r.name,
    dir: r.dir,
    size: r.size,
    offset: r.offset,
    expiresAt: null,
    sha256: "",
  }));
  return [...tus, ...legacy].sort((a, b) => a.name.localeCompare(b.name));
}

/** runUpload sends one file, resuming when the account already has a session for those bytes. */
export async function runUpload(options: RunOptions): Promise<UploadResult> {
  if (options.signal?.aborted) {
    throw new UploadError({ code: "cancelled", status: 0, message: "" });
  }
  if (uploadProtocol() === "legacy") {
    const outcome = await uploadLegacy(options.dir, options.file, (sent) => options.onProgress?.(sent, options.file.size), options.signal);
    return { ...outcome, protocol: "legacy" };
  }

  const accountId = await resolveAccountId(options.accountId);
  const outcome = await runTusUpload({
    accountId,
    dir: options.dir,
    file: options.file,
    signal: options.signal,
    onProgress: options.onProgress,
    onHashing: options.onHashing,
  });
  return {
    node: outcome.node,
    dir: outcome.dir,
    name: outcome.name,
    sha256: outcome.sha256,
    verified: outcome.verified,
    scan: outcome.scan,
    resumed: outcome.resumed,
    protocol: "tus",
  };
}

/**
 * resumeUpload continues the upload for a file the person picked again.
 *
 * On the tus path this is `runUpload`: the digest and the account-scoped record are what find the
 * session, so a separate resume path would be the same code with one more place to forget a check.
 * What it adds is the refusal when there is nothing to resume, so picking an unrelated file says so
 * rather than silently starting a fresh upload.
 */
export async function resumeUpload(options: RunOptions): Promise<UploadResult> {
  // The legacy branch resolves no account: its records predate the field, and asking for one would
  // make a working fallback depend on `/api/auth/me` for a property it cannot use anyway.
  if (uploadProtocol() === "legacy") {
    const rec = readLegacyPending().find(
      (r) => r.name === options.file.name && r.size === options.file.size && r.lastModified === options.file.lastModified,
    );
    if (!rec) {
      throw new APIError(0, "no_match", "no unfinished upload matches that file");
    }
    if (options.signal?.aborted) throw new UploadError({ code: "cancelled", status: 0, message: "" });
    const outcome = await resumeLegacy(
      rec,
      options.file,
      (sent) => options.onProgress?.(sent, options.file.size),
      options.signal,
    );
    return { ...outcome, protocol: "legacy" };
  }

  const accountId = await resolveAccountId(options.accountId);
  if (!findTusPending(readTusPending(), accountId, options.file.name)) {
    throw new APIError(0, "no_match", "no unfinished upload matches that file");
  }
  return runUpload({ ...options, accountId });
}

/** cancelPending removes the record for one file, after the engine has terminated its session. */
export function forgetPending(accountId: string, name: string): void {
  const rec = findTusPending(readTusPending(), accountId, name);
  if (rec) removeTusPending(rec.key);
}

/** discardPending terminates every recorded session and clears both stores. */
export async function discardPending(accountId: string): Promise<void> {
  if (uploadProtocol() === "tus") {
    for (const rec of readTusPending().filter((r) => r.accountId === accountId)) {
      if (rec.uploadUrl) {
        try {
          await fetch(rec.uploadUrl, {
            method: "DELETE",
            credentials: "same-origin",
            headers: { "Tus-Resumable": "1.0.0" },
          });
        } catch {
          // The session expires by TTL.
        }
      }
    }
    clearTusPending();
  }
  await discardLegacy();
}
