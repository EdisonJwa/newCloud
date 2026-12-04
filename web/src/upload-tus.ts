// tus uploads.
//
// This is the resumable path from ADR-0016. It drives `tus-js-client` (v4) rather than the wire
// protocol by hand, and the places where that client does NOT do what this server needs are handled
// explicitly below rather than assumed:
//
//   * **Checksums.** tus-js-client has no checksum support: `onBeforeRequest` sees the request but
//     never the body, so it cannot digest the chunk it is about to send. The upload therefore
//     supplies its own `httpStack`, whose `send(body)` computes the SHA-256 of the exact Blob and
//     sets `Upload-Checksum: sha256 <base64>` before the request leaves. That is the only place the
//     body and the headers are both available.
//   * **Account scoping.** The client's default fingerprint is name/type/size/mtime/endpoint, which
//     two accounts on one browser would share. The fingerprint here is account-scoped and includes
//     the file digest, so a resumed upload cannot be fed different bytes.
//   * **URL storage.** Records are kept by `upload-protocol.ts` (account + destination + name), not
//     by tus-js-client's storage, so a reload can find the URL by the same identity the UI uses.
//   * **Creation-with-upload is left off.** A POST that carries the body can finalize the upload
//     inside the POST; its `Location` then names a session that no longer exists, and a client that
//     trusts it resumes into a 404. Creation is a separate, empty POST.
//   * **Retry is bounded and selective.** 5xx and network failures are retried by the client; 409 is
//     not, because retrying a stale offset would loop. It is resynced by a HEAD instead, which is
//     what the 409 exists for.

import { Upload, DetailedError, type HttpRequest, type HttpResponse, type HttpStack } from "tus-js-client";

import { api, APIError } from "./api";
import type { FileNode } from "./types";
import { base64Encode, hashFile, hexEncode, sha256Bytes } from "./sha256";
import {
  accountScopedFingerprint,
  classifyScanResponse,
  classifyTusFailure,
  parseUploadExpires,
  pendingKey,
  planResume,
  readTusPending,
  removeTusPending,
  serverContentHash,
  upsertTusPending,
  type ScanState,
  type TusPendingRecord,
  type UploadFailure,
} from "./upload-protocol";

/** The default chunk. 8 MiB keeps a request short on a poor link and the per-request overhead small. */
export const TUS_CHUNK_BYTES = 8 * 1024 * 1024;

/**
 * The smallest chunk a 413-for-chunk-size retry will shrink to.
 *
 * A floor rather than "1 byte": below a few hundred kilobytes the per-request overhead of a unique
 * session PATCH dominates and a badly configured server would turn one upload into thousands of
 * requests. 64 KiB is small enough to fit any sane `limits.upload_chunk_bytes` and large enough that
 * the retry still makes progress.
 */
const MIN_CHUNK_BYTES = 64 * 1024;

/** How many times one upload may be retried after resyncing or shrinking its chunks. */
const MAX_ROUNDS = 4;

/** The endpoint. Relative, like every other call in the client, so it follows the origin. */
export const TUS_ENDPOINT = "/api/files/tus";

export interface UploadOutcome {
  /** The published node, when it could be resolved. */
  node: FileNode | null;
  dir: string;
  name: string;
  /** Hex SHA-256 of the bytes that were read locally. */
  sha256: string;
  /** True when the server reported the same digest on the response that published the file. */
  verified: boolean;
  /** The content-security state, as far as the client can see it. */
  scan: ScanState;
  /** True when the upload continued an existing session rather than starting a new one. */
  resumed: boolean;
}

export interface UploadHandleOptions {
  accountId: string;
  dir: string;
  file: File;
  signal?: AbortSignal;
  /** Bytes accepted by the server, for the progress bar. */
  onProgress?: (sent: number, total: number) => void;
  /** Bytes read for the local digest, before the upload starts. */
  onHashing?: (hashed: number, total: number) => void;
  /** The digest, when the caller has already computed it. */
  sha256?: string;
  endpoint?: string;
  chunkSize?: number;
  /**
   * Transport overrides. Production passes nothing and the engine uses the browser's `fetch`,
   * `api.list` and tus-js-client's `Upload`. Tests inject fakes, which is what makes the resume,
   * expiry, checksum and classification logic testable without a browser or a server.
   */
  transport?: Partial<UploadTransport>;
}

/** The three things the engine talks to. Naming them makes the seams explicit. */
export interface UploadTransport {
  fetch: typeof fetch;
  list: (dir: string) => Promise<{ children?: FileNode[] }>;
  Upload: typeof Upload;
}

function defaultTransport(): UploadTransport {
  return {
    fetch: (...args) => fetch(...args),
    list: (dir) => api.list(dir),
    Upload,
  };
}

/** A classified failure, carrying the vocabulary the UI translates. */
export class UploadError extends Error {
  readonly code: UploadFailure["code"];
  readonly status: number;

  constructor(failure: UploadFailure) {
    super(failure.message || failure.code);
    this.name = "UploadError";
    this.code = failure.code;
    this.status = failure.status;
  }
}

export function isUploadError(err: unknown): err is UploadError {
  return err instanceof UploadError;
}

/* ------------------------------------------------------------------ http --- */

/**
 * FetchHttpStack is a tus HttpStack over `fetch`.
 *
 * It exists for one reason the library's own stack cannot serve: the chunk digest. `send` is the
 * only point where the body of the request is known, so it computes the digest there and sets the
 * header before the request is made. It also keeps an AbortController per request, because an
 * aborted `fetch` is how cancellation actually stops the bytes.
 */
export class FetchHttpStack implements HttpStack {
  /** The most recent request, so an abort can reach the one in flight. */
  private last: FetchRequest | null = null;

  private readonly fetchImpl: typeof fetch;

  constructor(fetchImpl: typeof fetch = fetch) {
    this.fetchImpl = fetchImpl;
  }

  getName(): string {
    return "fetch";
  }

  createRequest(method: string, url: string): HttpRequest {
    const req = new FetchRequest(method, url, this.fetchImpl);
    this.last = req;
    return req;
  }

  abortAll(): void {
    this.last?.abort();
  }
}

class FetchRequest implements HttpRequest {
  private readonly headers = new Map<string, string>();
  private controller: AbortController | null = null;
  private progressHandler: ((bytesSent: number) => void) | null = null;

  private readonly method: string;
  private readonly url: string;
  private readonly fetchImpl: typeof fetch;

  constructor(method: string, url: string, fetchImpl: typeof fetch) {
    this.method = method;
    this.url = url;
    this.fetchImpl = fetchImpl;
  }

  getMethod(): string {
    return this.method;
  }

  getURL(): string {
    return this.url;
  }

  setHeader(header: string, value: string): void {
    this.headers.set(header, value);
  }

  getHeader(header: string): string | undefined {
    return this.headers.get(header);
  }

  setProgressHandler(handler: (bytesSent: number) => void): void {
    this.progressHandler = handler;
  }

  async send(body: unknown): Promise<HttpResponse> {
    this.controller = new AbortController();
    const blob = body instanceof Blob ? body : null;

    // The checksum extension, and the ordering the server relies on: the digest describes the bytes
    // in THIS request. A mismatch is 460 and the range is not acknowledged, so the retry sends the
    // same range rather than skipping a corrupt chunk.
    if (this.method === "PATCH" && blob) {
      if (!this.headers.has("Upload-Checksum")) {
        const digest = sha256Bytes(new Uint8Array(await blob.arrayBuffer()));
        this.headers.set("Upload-Checksum", "sha256 " + base64Encode(digest));
      }
    }

    // Progress for a browser `fetch` upload is not observable without a streaming body, and the
    // library already reports the accepted offset after each PATCH. Reporting the whole chunk here
    // would be a lie about when it was accepted, so progress is driven by the response instead.
    void this.progressHandler;

    let resp: Response;
    try {
      resp = await this.fetchImpl(this.url, {
        method: this.method,
        headers: Object.fromEntries(this.headers),
        body: blob,
        credentials: "same-origin",
        signal: this.controller.signal,
      });
    } catch (err) {
      // A transport failure has no status. The library treats status 0 as retryable, which is what
      // an interrupted connection is.
      throw err;
    }
    const text = await resp.text().catch(() => "");
    return new FetchResponse(resp, text);
  }

  abort(): Promise<void> {
    this.controller?.abort();
    return Promise.resolve();
  }

  getUnderlyingObject(): unknown {
    return this.controller;
  }
}

class FetchResponse implements HttpResponse {
  private readonly resp: Response;
  private readonly body: string;

  constructor(resp: Response, body: string) {
    this.resp = resp;
    this.body = body;
  }

  getStatus(): number {
    return this.resp.status;
  }

  getHeader(header: string): string | undefined {
    return this.resp.headers.get(header) ?? undefined;
  }

  getBody(): string {
    return this.body;
  }

  getUnderlyingObject(): unknown {
    return this.resp;
  }
}

/* -------------------------------------------------------------- file reading --- */

/**
 * blobFileReader slices a Blob/File.
 *
 * Supplied explicitly so the same engine runs against both of tus-js-client's builds: its Node
 * build accepts Buffer/streams only, and its browser build is not what a Node test loads.
 */
const blobFileReader = {
  openFile(input: unknown): Promise<{
    size: number;
    slice(start: number, end: number): Promise<{ value: Blob; done: boolean }>;
    close(): void;
  }> {
    if (!(input instanceof Blob)) {
      return Promise.reject(new Error("tus: the upload source must be a File or Blob"));
    }
    return Promise.resolve({
      size: input.size,
      slice(start: number, end: number) {
        return Promise.resolve({ value: input.slice(start, end), done: end >= input.size });
      },
      close() {
        /* nothing to release */
      },
    });
  },
};

/** A storage that stores nothing: `upload-protocol.ts` owns persistence. */
const noopUrlStorage = {
  findAllUploads: () => Promise.resolve([]),
  findUploadsByFingerprint: () => Promise.resolve([]),
  removeUpload: () => Promise.resolve(),
  addUpload: () => Promise.resolve(""),
};

/* ---------------------------------------------------------------- engine --- */

function statusOf(err: unknown): number | null {
  if (err instanceof DetailedError) {
    return err.originalResponse?.getStatus() ?? null;
  }
  return null;
}

function bodyOf(err: unknown): string {
  if (err instanceof DetailedError) {
    return err.originalResponse?.getBody() ?? err.message;
  }
  return err instanceof Error ? err.message : String(err);
}

function offsetOf(err: unknown): string | null {
  if (err instanceof DetailedError) {
    return err.originalResponse?.getHeader("Upload-Offset") ?? null;
  }
  return null;
}

/**
 * findPublished checks whether the destination already holds these exact bytes.
 *
 * It answers the one case tus cannot: the final PATCH was accepted and the file published, but the
 * response was lost. The session is gone, so a HEAD is 404 and the naive client restarts a
 * multi-gigabyte upload for a file that is already there. Comparing the published node's `sha256`
 * with the local digest turns that into success — and only that, because a same-named file with
 * different bytes is a genuine restart.
 */
async function findPublished(
  dir: string,
  name: string,
  sha256: string,
  t: UploadTransport,
): Promise<FileNode | null> {
  try {
    const listing = await t.list(dir);
    const node = (listing.children ?? []).find((child) => child.name === name && child.kind === "file");
    if (!node) return null;
    return node.sha256?.toLowerCase() === sha256.toLowerCase() ? node : null;
  } catch {
    // A listing that fails (permission, offline) must not turn a successful upload into an error.
    return null;
  }
}

/**
 * probeScan asks the content endpoint whether the published bytes are readable yet.
 *
 * `Range: bytes=0-0` keeps it to one byte when the content is clean, and the gate answers 423
 * `scan_pending` or 409 `content_blocked` before any bytes when it is not. A failure to probe is
 * "unknown", never a failure of the upload: the file is published either way.
 */
async function probeScan(node: FileNode | null, t: UploadTransport): Promise<ScanState> {
  if (!node) return "unknown";
  try {
    const resp = await t.fetch(
      `/api/files/download?path=${encodeURIComponent(node.path)}`,
      {
        method: "GET",
        credentials: "same-origin",
        headers: { Range: "bytes=0-0" },
      },
    );
    const body = resp.ok ? "" : await resp.text().catch(() => "");
    return classifyScanResponse(resp.status, body);
  } catch {
    return "unknown";
  }
}

/** The result of a preflight HEAD. `expiresAt` is null when the server sent no `Upload-Expires`. */
interface Preflight {
  state: "resume" | "gone" | "locked" | "error";
  offset: number;
  length: number | null;
  expiresAt: number | null;
  failure?: UploadFailure;
}

async function preflight(url: string, t: UploadTransport): Promise<Preflight> {
  let resp: Response;
  try {
    resp = await t.fetch(url, {
      method: "HEAD",
      credentials: "same-origin",
      headers: { "Tus-Resumable": "1.0.0" },
    });
  } catch {
    return { state: "error", offset: 0, length: null, expiresAt: null, failure: { code: "network", status: 0, message: "" } };
  }
  const lengthRaw = resp.headers.get("Upload-Length");
  const length = lengthRaw === null ? null : Number.parseInt(lengthRaw, 10);
  const expiresAt = parseUploadExpires(resp.headers.get("Upload-Expires"));
  if (resp.ok) {
    const offset = Number.parseInt(resp.headers.get("Upload-Offset") ?? "0", 10);
    return {
      state: "resume",
      offset: Number.isFinite(offset) ? offset : 0,
      length: Number.isFinite(length ?? NaN) ? length : null,
      expiresAt,
    };
  }
  if (resp.status === 404 || resp.status === 403) {
    return { state: "gone", offset: 0, length: null, expiresAt };
  }
  const body = await resp.text().catch(() => "");
  const failure = classifyTusFailure({
    status: resp.status,
    body,
    hasOffsetHeader: resp.headers.has("Upload-Offset"),
  });
  return { state: failure.code === "locked" ? "locked" : "error", offset: 0, length: null, expiresAt, failure };
}

/**
 * terminateSession deletes a session with the termination extension.
 *
 * Failures are ignored deliberately: this runs on the path where the record is being thrown away,
 * and a session that cannot be deleted expires on its own. Making cleanup failure visible would turn
 * "the upload was abandoned" into an error the user cannot act on.
 */
async function terminateSession(url: string, t: UploadTransport): Promise<void> {
  if (!url) return;
  try {
    await t.fetch(url, { method: "DELETE", credentials: "same-origin", headers: { "Tus-Resumable": "1.0.0" } });
  } catch {
    /* expires by TTL */
  }
}

/** A text message from an APIError, used only when a whole-file listing lookup fails. */
function apiErrorText(err: unknown): string {
  return err instanceof APIError ? err.message : err instanceof Error ? err.message : String(err);
}

export type RunUploadResult = UploadOutcome;

/**
 * runTusUpload performs one upload, resuming when the account already has a session for these bytes.
 *
 * The flow, in the order the invariants require:
 *
 *  1. Hash the file. The digest IS the file's identity, so a resumed upload cannot be fed different
 *     bytes (name, size and mtime are all preservable by an in-place rewrite).
 *  2. Look for a record for this (account, destination, name). A record whose digest differs means
 *     the local file changed: its session is abandoned, because appending would publish a file made
 *     of two versions.
 *  3. If a record exists, HEAD its URL. 200 means resume from the reported offset; 404 means the
 *     session expired (or the final response was lost), so check whether the file is already
 *     published with this digest before starting over.
 *  4. Create when needed, then PATCH in chunks with the checksum header.
 *  5. On the final PATCH, compare the server's `OC-Checksum` with the local digest.
 *  6. Probe whether the content is readable yet, which is how "awaiting scan" reaches the UI.
 */
export async function runTusUpload(options: UploadHandleOptions): Promise<RunUploadResult> {
  const { accountId, dir, file, signal } = options;
  const endpoint = options.endpoint ?? TUS_ENDPOINT;
  const transport: UploadTransport = { ...defaultTransport(), ...options.transport };
  const key = pendingKey(accountId, dir, file.name);

  if (signal?.aborted) throw new UploadError({ code: "cancelled", status: 0, message: "" });

  const sha256 = options.sha256 ?? (await hashFile(file, options.onHashing));
  if (signal?.aborted) throw new UploadError({ code: "cancelled", status: 0, message: "" });

  const fingerprint = accountScopedFingerprint(accountId, dir, file.name, file.size, sha256);
  let chunk = options.chunkSize ?? TUS_CHUNK_BYTES;
  let record = readTusPending().find((r) => r.key === key) ?? null;

  // A record for the same (account, dir, name) but different bytes describes a session that must not
  // be appended to: publishing it would mix two versions of the file.
  if (record && record.uploadUrl) {
    const decision = planResume(record, file, accountId, sha256);
    if (decision.action === "restart") {
      await terminateSession(record.uploadUrl, transport);
      removeTusPending(key);
      record = null;
    }
  }

  let uploadUrl = record?.uploadUrl ?? "";

  if (record && uploadUrl) {
    const head = await preflight(uploadUrl, transport);
    if (signal?.aborted) throw new UploadError({ code: "cancelled", status: 0, message: "" });
    if (head.state === "resume") {
      if (head.length !== null && head.length !== file.size) {
        // The session's declared length disagrees with the file: appending would create a file of
        // the wrong length, so the session is discarded rather than trusted.
        await terminateSession(uploadUrl, transport);
        removeTusPending(key);
        uploadUrl = "";
      } else if (head.offset >= file.size) {
        // A complete session that was never published (the final PATCH's response was lost, or the
        // process stopped between the last chunk and the publish). Cannot be resumed into, so the
        // published check decides between success and a restart.
        await terminateSession(uploadUrl, transport);
        removeTusPending(key);
        uploadUrl = "";
      } else {
        if (head.expiresAt !== null) {
          record = { ...record, expiresAt: head.expiresAt };
          upsertTusPending(record);
        }
      }
    } else if (head.state === "locked" || head.state === "error") {
      if (head.failure) throw new UploadError(head.failure);
      throw new UploadError({ code: "upload_failed", status: 0, message: "" });
    } else {
      // The session is gone. If the bytes are already published, this is the lost-response case; a
      // restart would upload gigabytes that are already there.
      const published = await findPublished(dir, file.name, sha256, transport);
      if (published) {
        removeTusPending(key);
        const scan = await probeScan(published, transport);
        return { node: published, dir, name: file.name, sha256, verified: false, scan, resumed: false };
      }
      removeTusPending(key);
      uploadUrl = "";
    }
  }

  const base: TusPendingRecord = {
    protocol: "tus",
    key,
    accountId,
    dir,
    name: file.name,
    size: file.size,
    lastModified: file.lastModified,
    sha256,
    uploadUrl,
    expiresAt: record?.expiresAt ?? null,
    chunk,
    updatedAt: Date.now(),
  };
  // Written before the first byte so a reload during the upload still finds the session. The URL is
  // empty until creation answers; `onUploadUrlAvailable` fills it in.
  upsertTusPending(base);

  for (let round = 0; round < MAX_ROUNDS; round++) {
    if (signal?.aborted) throw new UploadError({ code: "cancelled", status: 0, message: "" });

    const stored = readTusPending().find((r) => r.key === key);
    const startingUrl = stored?.uploadUrl ?? "";
    const stack = new FetchHttpStack(transport.fetch);
    let createdUrl = startingUrl;

    // Cancellation has to interrupt the engine, not merely reject alongside it: the in-flight
    // request is aborted so the bytes stop, and the promise race below makes the caller see the
    // cancellation even when the engine is between chunks and has nothing to abort.
    let engine: InstanceType<UploadTransport["Upload"]> | null = null;
    let abortReject: ((err: Error) => void) | null = null;
    const aborted = new Promise<never>((_, reject) => {
      abortReject = reject;
    });
    // Attach a handler immediately: a rejection with no handler at the moment it happens is an
    // unhandled-rejection warning in Node, even if a `race` subscribes a microtask later.
    aborted.catch(() => {});
    const onAbort = () => {
      stack.abortAll();
      void engine?.abort(false);
      abortReject?.(new UploadError({ code: "cancelled", status: 0, message: "" }));
    };
    signal?.addEventListener("abort", onAbort, { once: true });

    try {
      const outcome = await Promise.race([new Promise<UploadOutcome>((resolve, reject) => {
        let settled = false;
        const finish = (fn: () => void) => {
          if (settled) return;
          settled = true;
          fn();
        };

        const upload = new transport.Upload(file, {
          endpoint: startingUrl ? undefined : endpoint,
          uploadUrl: startingUrl || undefined,
          metadata: { filename: file.name, destination: dir },
          // The account-scoped, content-bearing fingerprint. It is what makes two accounts' uploads
          // of the same file distinct, and a rewritten file a different upload.
          fingerprint: () => Promise.resolve(fingerprint),
          storeFingerprintForResuming: false,
          removeFingerprintOnSuccess: false,
          urlStorage: noopUrlStorage,
          fileReader: blobFileReader,
          httpStack: stack,
          chunkSize: chunk,
          // Not creation-with-upload: a POST carrying the body can finalize and return a Location
          // for a session that is already gone.
          uploadDataDuringCreation: false,
          retryDelays: [0, 1000, 3000, 5000],
          onShouldRetry: (err, attempt) => {
            const status = statusOf(err) ?? 0;
            // 460: the chunk's bytes did not match their digest. Retrying the same range is exactly
            // right, but only once or twice before reporting corruption.
            if (status === 460) return attempt < 2;
            // 409 means the server's offset moved. Retrying at the same offset loops forever; the
            // caller resyncs with a HEAD instead. 413 is handled by shrinking the chunk.
            if (status === 409 || status === 413) return false;
            if (status === 400 || status === 401 || status === 403 || status === 404) return false;
            if (status === 423 || status === 507) return false;
            return status === 0 || status >= 500;
          },
          onUploadUrlAvailable: () => {
            const url = upload.url;
            if (!url) return;
            createdUrl = url;
            upsertTusPending({
              ...(readTusPending().find((r) => r.key === key) ?? base),
              uploadUrl: url,
              chunk,
              updatedAt: Date.now(),
            });
          },
          onAfterResponse: (_req, res) => {
            const expiresAt = parseUploadExpires(res.getHeader("Upload-Expires"));
            const offsetRaw = res.getHeader("Upload-Offset");
            if (expiresAt !== null || offsetRaw !== null) {
              const current = readTusPending().find((r) => r.key === key);
              if (current) {
                upsertTusPending({
                  ...current,
                  expiresAt: expiresAt ?? current.expiresAt,
                  updatedAt: Date.now(),
                });
              }
            }
          },
          onProgress: (sent, total) => options.onProgress?.(sent, total),
          onSuccess: (payload) => {
            const serverHash = serverContentHash(payload.lastResponse.getHeader("OC-Checksum"));
            const verified = serverHash !== null && serverHash === sha256.toLowerCase();
            finish(() =>
              resolve({
                node: null,
                dir,
                name: file.name,
                sha256,
                verified,
                scan: "unknown",
                resumed: startingUrl !== "",
              }),
            );
          },
          onError: (err) => {
            const status = statusOf(err);
            if (status === null) {
              finish(() => reject(new UploadError({ code: "network", status: 0, message: bodyOf(err) })));
              return;
            }
            const failure = classifyTusFailure({
              status,
              body: bodyOf(err),
              hasOffsetHeader: offsetOf(err) !== null,
            });
            finish(() => reject(new UploadError(failure)));
          },
        });

        engine = upload;
        upload.start();
      }), aborted]);

      // The file is published. Resolve the node and find out whether its bytes are readable yet.
      let node: FileNode | null = null;
      try {
        const listing = await transport.list(dir);
        node = (listing.children ?? []).find((c) => c.name === file.name && c.kind === "file") ?? null;
      } catch (err) {
        // The upload succeeded; a listing failure only costs the caller the node. Do not fail it.
        void apiErrorText(err);
      }
      const scan = await probeScan(node, transport);
      removeTusPending(key);
      return { ...outcome, node, scan };
    } catch (err) {
      // A cancelled upload is final. The session is terminated so the staged bytes are released,
      // which is what the user asking to cancel means.
      if (isUploadError(err) && err.code === "cancelled") {
        await terminateSession(createdUrl || startingUrl, transport);
        removeTusPending(key);
        throw err;
      }
      if (!isUploadError(err)) throw err;

      // 413 for the CHUNK is recoverable: the server refused one request, not the upload. Shrink and
      // continue from the same session; nothing was acknowledged for the refused chunk.
      if (err.code === "chunk_too_large") {
        const smaller = Math.max(1, Math.min(MIN_CHUNK_BYTES, Math.floor(chunk / 2)));
        if (smaller < chunk) {
          chunk = smaller;
          const current = readTusPending().find((r) => r.key === key) ?? base;
          upsertTusPending({ ...current, chunk, updatedAt: Date.now() });
          continue;
        }
      }
      // 409 is the server reporting its true offset. Re-running with the stored URL resumes from it.
      if (err.code === "offset_mismatch" && round < MAX_ROUNDS - 1) continue;
      // A missing session with a stored URL is the expired case: restart once, from zero.
      if (err.code === "not_found" && startingUrl && round < MAX_ROUNDS - 1) {
        removeTusPending(key);
        continue;
      }

      // Everything else is final. The record is kept only for failures where the session is still
      // resumable (network, locked, quota, too many), because those are the ones a retry can finish.
      const resumable: UploadFailure["code"][] = [
        "network",
        "locked",
        "quota_exceeded",
        "pending_uploads_full",
        "too_many_uploads",
        "server_error",
        "checksum_mismatch",
      ];
      if (!resumable.includes(err.code)) removeTusPending(key);
      throw err;
    } finally {
      signal?.removeEventListener("abort", onAbort);
    }
  }

  throw new UploadError({
    code: "upload_failed",
    status: 0,
    message: "the upload did not complete after retrying",
  });
}

/** hashOf exposes the digest computation, so callers can label "checking" versus "uploading". */
export { hashFile, hexEncode };
