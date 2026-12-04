// The upload engine's tests.
//
// These are not component tests and not browser tests: they drive the engine's decisions with a
// scripted fake tus server, which is the level where the properties the migration had to keep
// actually live. A browser test can tell you the button is drawn; it cannot tell you that a resume
// with different bytes restarts rather than appends, because a real server does not make that easy
// to arrange and the failure is silent when it happens.
//
// The fake server implements exactly the contract `internal/server/tus.go` does:
//
//   * creation returns `Location`, offset 0, the declared length, and `Upload-Expires`;
//   * PATCH requires the offset the server holds; a stale one is 409 carrying the true offset;
//   * `Upload-Checksum` is verified and a mismatch is 460 with the offset NOT advanced;
//   * a final PATCH publishes and answers 204 with `OC-Checksum`;
//   * HEAD reports the session, 404 once published, and 423 when locked;
//   * DELETE terminates.

import test from "node:test";
import assert from "node:assert/strict";
import { createHash } from "node:crypto";

import { Upload, DetailedError } from "tus-js-client";

import { accountScopedFingerprint, pendingKey, readTusPending, removeTusPending } from "../src/upload-protocol";
import { runTusUpload, isUploadError, type UploadTransport } from "../src/upload-tus";
import { readLegacyPending } from "../src/upload-legacy";

/* ------------------------------------------------------------ fake storage --- */

/** A Map-backed localStorage, installed per test because the module reads it at call time. */
function installStorage() {
  const store = new Map<string, string>();
  const storage = {
    get length() {
      return store.size;
    },
    key: (i: number) => [...store.keys()][i] ?? null,
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => {
      store.set(k, String(v));
    },
    removeItem: (k: string) => {
      store.delete(k);
    },
    clear: () => store.clear(),
  };
  Object.defineProperty(globalThis, "localStorage", { value: storage, configurable: true });
  return storage;
}

/* --------------------------------------------------------------- fake tus --- */

interface FakeFile {
  offset: number;
  length: number;
  bytes: Uint8Array;
  expiresAt: number;
  published: boolean;
  dir: string;
  name: string;
}

interface FakeServerOptions {
  /** Answer a HEAD as 423 (a lock) once. */
  locked?: boolean;
  /** Refuse PATCHes above this size with 413, like limits.upload_chunk_bytes. */
  chunkLimit?: number;
  /** The max file size, like limits.max_file_bytes. */
  maxFile?: number;
  /** The quota, refused at creation with 507. */
  quotaFull?: boolean;
  /** Report a different hash on publish, to exercise the verification failure. */
  corruptOnPublish?: boolean;
  /** How long a session lives. */
  ttlMs?: number;
  /** Fail the first N PATCHes with a network error, to exercise retry. */
  networkFailures?: number;
  /** Refuse creation with this status. */
  createStatus?: number;
  /** Refuse every PATCH with this status. */
  patchStatus?: number;
}

function makeFakeServer(options: FakeServerOptions = {}) {
  const sessions = new Map<string, FakeFile>();
  const published: { dir: string; name: string; bytes: Uint8Array; sha256: string }[] = [];
  const requests: { method: string; url: string; checksum?: string; offset?: string; bytes?: number }[] = [];
  let nextId = 1;
  let networkFailuresLeft = options.networkFailures ?? 0;
  let lockedLeft = options.locked ? 1 : 0;

  const sha256 = (bytes: Uint8Array) => createHash("sha256").update(bytes).digest();
  const b64 = (bytes: Uint8Array) => Buffer.from(bytes).toString("base64");
  const hex = (bytes: Uint8Array) => Buffer.from(bytes).toString("hex");

  const fetchImpl = (async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const method = (init?.method ?? "GET").toUpperCase();
    const headers = new Headers(init?.headers ?? {});
    const path = url.startsWith("http") ? new URL(url).pathname : url;
    const id = path.slice(path.lastIndexOf("/") + 1);
    const entry: { method: string; url: string; checksum?: string; offset?: string; bytes?: number } = {
      method,
      url: path,
      checksum: headers.get("Upload-Checksum") ?? undefined,
      offset: headers.get("Upload-Offset") ?? undefined,
    };
    requests.push(entry);

    if (method === "POST" && path === "/api/files/tus") {
      if (options.createStatus) {
        return new Response("refused", { status: options.createStatus });
      }
      if (options.quotaFull) return new Response("your storage quota is full", { status: 507 });
      const length = Number(headers.get("Upload-Length") ?? "0");
      if (options.maxFile !== undefined && length > options.maxFile) {
        return new Response("the file exceeds the configured limit", { status: 413 });
      }
      const meta = headers.get("Upload-Metadata") ?? "";
      const decode = (key: string) => {
        for (const pair of meta.split(",")) {
          const [k, v] = pair.trim().split(" ");
          if (k === key && v) return Buffer.from(v, "base64").toString("utf8");
        }
        return "";
      };
      const sessionId = String(nextId++);
      sessions.set(sessionId, {
        offset: 0,
        length,
        bytes: new Uint8Array(length),
        expiresAt: Date.now() + (options.ttlMs ?? 24 * 3600 * 1000),
        published: false,
        dir: decode("destination"),
        name: decode("filename"),
      });
      return new Response(null, {
        status: 201,
        headers: {
          Location: `/api/files/tus/${sessionId}`,
          "Upload-Offset": "0",
          "Upload-Length": String(length),
          "Upload-Expires": new Date(Date.now() + (options.ttlMs ?? 24 * 3600 * 1000)).toUTCString(),
          "Tus-Resumable": "1.0.0",
        },
      });
    }

    if (method === "HEAD") {
      const session = sessions.get(id);
      if (!session || session.published) return new Response("no such upload", { status: 404 });
      if (lockedLeft > 0) {
        lockedLeft -= 1;
        return new Response("the destination is locked", { status: 423 });
      }
      return new Response(null, {
        status: 200,
        headers: {
          "Upload-Offset": String(session.offset),
          "Upload-Length": String(session.length),
          "Upload-Expires": new Date(session.expiresAt).toUTCString(),
          "Tus-Resumable": "1.0.0",
        },
      });
    }

    if (method === "PATCH") {
      const session = sessions.get(id);
      if (!session || session.published) return new Response("no such upload", { status: 404 });
      if (networkFailuresLeft > 0) {
        networkFailuresLeft -= 1;
        throw new TypeError("network error");
      }
      if (options.patchStatus) return new Response("refused", { status: options.patchStatus });
      const offset = Number(headers.get("Upload-Offset") ?? "-1");
      if (offset !== session.offset) {
        return new Response("the offset does not match the server's", {
          status: 409,
          headers: { "Upload-Offset": String(session.offset), "Tus-Resumable": "1.0.0" },
        });
      }
      const body = init?.body instanceof Blob ? new Uint8Array(await init.body.arrayBuffer()) : new Uint8Array();
      entry.bytes = body.length;
      if (options.chunkLimit !== undefined && body.length > options.chunkLimit) {
        return new Response(`the chunk exceeds limits.upload_chunk_bytes (${options.chunkLimit})`, { status: 413 });
      }
      const checksum = headers.get("Upload-Checksum");
      if (checksum) {
        const [algorithm, value] = checksum.split(" ");
        assert.equal(algorithm, "sha256", "the client must only ever send sha256");
        if (value !== b64(sha256(body))) {
          return new Response("the chunk does not match Upload-Checksum", { status: 460 });
        }
      }
      session.bytes.set(body, session.offset);
      session.offset += body.length;
      if (session.offset === session.length && !session.published) {
        session.published = true;
        const digest = sha256(session.bytes);
        published.push({ dir: session.dir, name: session.name, bytes: session.bytes, sha256: hex(digest) });
        return new Response(null, {
          status: 204,
          headers: {
            "Upload-Offset": String(session.offset),
            "OC-Checksum": "SHA256:" + (options.corruptOnPublish ? "00".repeat(32) : hex(digest)),
            "Tus-Resumable": "1.0.0",
          },
        });
      }
      return new Response(null, {
        status: 204,
        headers: { "Upload-Offset": String(session.offset), "Tus-Resumable": "1.0.0" },
      });
    }

    if (method === "DELETE") {
      sessions.delete(id);
      return new Response(null, { status: 204, headers: { "Tus-Resumable": "1.0.0" } });
    }

    if (method === "GET" && path.startsWith("/api/files/download")) {
      return new Response("first byte", { status: 206 });
    }

    return new Response("not found", { status: 404 });
  }) as typeof fetch;

  return {
    fetch: fetchImpl,
    requests,
    sessions,
    published,
  };
}

function transportFor(fake: ReturnType<typeof makeFakeServer>, published: { dir: string; name: string; sha256: string }[] = []) {
  return {
    fetch: fake.fetch,
    Upload,
    list: async (dir: string) => ({
      children: published
        .filter((p) => p.dir === dir)
        .map((p, i) => ({
          id: String(i + 1),
          name: p.name,
          path: p.dir ? `${p.dir}/${p.name}` : p.name,
          kind: "file" as const,
          size: 0,
          modified_at: new Date().toISOString(),
          created_at: new Date().toISOString(),
          sha256: p.sha256,
        })),
    }),
  } satisfies UploadTransport;
}

/**
 * lockedFake wraps a fake server so every PATCH answers 423.
 *
 * A lock is a real refusal this server produces, and it is the cheapest way to stop an upload with a
 * live session — which is the state the resume tests need to arrange.
 */
function lockedFake(fake: ReturnType<typeof makeFakeServer>): ReturnType<typeof makeFakeServer> {
  return {
    ...fake,
    fetch: (async (input: RequestInfo | URL, init?: RequestInit) => {
      if ((init?.method ?? "GET").toUpperCase() === "PATCH") {
        return new Response("the destination is locked", { status: 423 });
      }
      return fake.fetch(input, init);
    }) as typeof fetch,
  };
}

/** makeFile builds a File with the given bytes. Node has File since 20. */
function makeFile(name: string, bytes: Uint8Array, lastModified = 1_700_000_000_000): File {
  // A copy into a plain ArrayBuffer: a `Uint8Array<ArrayBufferLike>` is not a `BlobPart` under the
  // strict DOM types, and the copy is one allocation in a test.
  const exact = new Uint8Array(bytes.length);
  exact.set(bytes);
  return new File([exact.buffer], name, { lastModified });
}

const bytesOf = (text: string) => new TextEncoder().encode(text);

/* ------------------------------------------------------------------ tests --- */

test("a fresh upload creates, sends with a checksum, and verifies the published hash", async () => {
  installStorage();
  const fake = makeFakeServer();
  const file = makeFile("hello.txt", bytesOf("hello world"));

  const result = await runTusUpload({
    accountId: "acct-a",
    dir: "docs",
    file,
    chunkSize: 4,
    transport: transportFor(fake, fake.published),
  });

  assert.equal(result.verified, true, "the server's OC-Checksum must match the local digest");
  assert.equal(result.sha256, createHash("sha256").update(Buffer.from(bytesOf("hello world"))).digest("hex"));
  assert.equal(fake.published.length, 1);
  assert.equal(new TextDecoder().decode(fake.published[0]!.bytes), "hello world");
  assert.equal(fake.published[0]!.name, "hello.txt");
  assert.equal(fake.published[0]!.dir, "docs");

  // Every PATCH carried a checksum, and every one was sha256.
  const patches = fake.requests.filter((r) => r.method === "PATCH");
  assert.ok(patches.length >= 3, `expected several chunks, saw ${patches.length}`);
  for (const patch of patches) {
    assert.ok(patch.checksum?.startsWith("sha256 "), "every PATCH must carry its chunk digest");
  }
  assert.equal(readTusPending().length, 0, "a completed upload leaves no record");
});

test("two accounts uploading the same file do not resume each other's session", async () => {
  installStorage();
  const fake = makeFakeServer();
  const bytes = bytesOf("the same bytes, two accounts");
  const file = makeFile("shared.bin", bytes);

  // Account A starts and is interrupted by a lock the fake reports on PATCH, which is where the
  // server's finalization re-check answers 423.
  await assert.rejects(
    runTusUpload({
      accountId: "acct-a",
      dir: "",
      file,
      chunkSize: 8,
      transport: transportFor(lockedFake(fake)),
    }),
    (err: unknown) => isUploadError(err) && err.code === "locked",
  );
  const aRecords = readTusPending();
  assert.equal(aRecords.length, 1, "the interrupted upload is recorded for account A");
  assert.match(aRecords[0]!.key, /^tus\|acct-a\|/);

  // Account B uploads the same file. It must create a SECOND session, not adopt A's.
  const before = fake.requests.filter((r) => r.method === "POST").length;
  const result = await runTusUpload({
    accountId: "acct-b",
    dir: "",
    file,
    chunkSize: 8,
    transport: transportFor(fake, fake.published),
  });
  const after = fake.requests.filter((r) => r.method === "POST").length;
  assert.equal(after, before + 1, "account B must create its own session");
  assert.equal(result.resumed, false);
  assert.equal(readTusPending().filter((r) => r.accountId === "acct-a").length, 1, "A's record survives");
});

test("the fingerprint is account-scoped and content-bearing", () => {
  const a = accountScopedFingerprint("a", "docs", "f.txt", 3, "aa".repeat(32));
  const b = accountScopedFingerprint("b", "docs", "f.txt", 3, "aa".repeat(32));
  const changed = accountScopedFingerprint("a", "docs", "f.txt", 3, "bb".repeat(32));
  assert.notEqual(a, b, "two accounts must not share a fingerprint");
  assert.notEqual(a, changed, "different bytes must not share a fingerprint");
  assert.equal(a, accountScopedFingerprint("a", "docs", "f.txt", 3, "AA".repeat(32)), "hex case is normalised");
});

test("a resumed upload whose bytes changed is restarted, not appended to", async () => {
  installStorage();
  const fake = makeFakeServer();
  const name = "report.txt";

  // First attempt: interrupted by a lock, so a session exists with the OLD bytes.
  await assert.rejects(
    runTusUpload({
      accountId: "acct",
      dir: "",
      file: makeFile(name, bytesOf("old content")),
      chunkSize: 4,
      transport: transportFor(lockedFake(fake)),
    }),
    (err: unknown) => isUploadError(err) && err.code === "locked",
  );
  assert.equal(readTusPending().length, 1);

  // Second attempt: same name and size, DIFFERENT bytes. A size/mtime check cannot see this.
  const result = await runTusUpload({
    accountId: "acct",
    dir: "",
    file: makeFile(name, bytesOf("new content")),
    chunkSize: 4,
    transport: transportFor(fake, fake.published),
  });

  assert.equal(result.resumed, false, "changed bytes must restart rather than resume");
  assert.equal(fake.published.length, 1);
  assert.equal(
    new TextDecoder().decode(fake.published[0]!.bytes),
    "new content",
    "the published file must be exactly the new bytes, never a mixture",
  );
  // The old session was terminated, not left holding staging space.
  assert.ok(fake.requests.some((r) => r.method === "DELETE"), "the stale session is terminated");
});

test("resume continues from the server's offset after a reload", async () => {
  installStorage();
  const fake = makeFakeServer();
  const file = makeFile("big.bin", bytesOf("0123456789abcdef"));
  const key = pendingKey("acct", "", "big.bin");
  const sha = createHash("sha256").update(Buffer.from(bytesOf("0123456789abcdef"))).digest("hex");

  // Simulate a session that exists on the server with the first 8 bytes acknowledged, and the
  // record a reload would have left behind.
  const create = await fake.fetch("/api/files/tus", {
    method: "POST",
    headers: new Headers({
      "Upload-Length": "16",
      "Upload-Metadata": `filename ${Buffer.from("big.bin").toString("base64")},destination ${Buffer.from("").toString("base64")}`,
    }),
  });
  const location = create.headers.get("Location")!;
  const first = await fake.fetch(location, {
    method: "PATCH",
    headers: new Headers({ "Upload-Offset": "0", "Upload-Checksum": "sha256 " + Buffer.from(createHash("sha256").update(Buffer.from(bytesOf("01234567"))).digest()).toString("base64") }),
    body: new Blob([bytesOf("01234567")]),
  });
  assert.equal(first.status, 204);

  const { upsertTusPending } = await import("../src/upload-protocol");
  upsertTusPending({
    protocol: "tus",
    key,
    accountId: "acct",
    dir: "",
    name: "big.bin",
    size: 16,
    lastModified: file.lastModified,
    sha256: sha,
    uploadUrl: location,
    expiresAt: null,
    chunk: 8,
    updatedAt: Date.now(),
  });

  const result = await runTusUpload({
    accountId: "acct",
    dir: "",
    file,
    chunkSize: 8,
    transport: transportFor(fake, fake.published),
  });

  assert.equal(result.resumed, true, "the stored URL must be reused");
  assert.equal(new TextDecoder().decode(fake.published[0]!.bytes), "0123456789abcdef");
  const patchOffsets = fake.requests.filter((r) => r.method === "PATCH").map((r) => r.offset);
  assert.deepEqual(patchOffsets, ["0", "8"], "the resume must start at the server's offset, not zero again");
});

test("a session that expired server-side restarts rather than failing", async () => {
  installStorage();
  const fake = makeFakeServer();
  const file = makeFile("expired.txt", bytesOf("content"));
  const key = pendingKey("acct", "", "expired.txt");
  const sha = createHash("sha256").update(Buffer.from(bytesOf("content"))).digest("hex");

  const { upsertTusPending } = await import("../src/upload-protocol");
  upsertTusPending({
    protocol: "tus",
    key,
    accountId: "acct",
    dir: "",
    name: "expired.txt",
    size: 7,
    lastModified: file.lastModified,
    sha256: sha,
    // A URL the fake does not know: HEAD answers 404, which is what an expired session looks like.
    uploadUrl: "/api/files/tus/999",
    expiresAt: null,
    chunk: 7,
    updatedAt: Date.now(),
  });

  const result = await runTusUpload({
    accountId: "acct",
    dir: "",
    file,
    chunkSize: 7,
    transport: transportFor(fake, fake.published),
  });

  assert.equal(result.resumed, false);
  assert.equal(fake.published.length, 1, "the upload completed by starting a new session");
  assert.equal(readTusPending().length, 0);
});

test("an expired Upload-Expires restarts without asking the server", async () => {
  installStorage();
  const fake = makeFakeServer();
  const file = makeFile("stale.txt", bytesOf("abc"));
  const key = pendingKey("acct", "", "stale.txt");
  const sha = createHash("sha256").update(Buffer.from(bytesOf("abc"))).digest("hex");

  const { upsertTusPending } = await import("../src/upload-protocol");
  upsertTusPending({
    protocol: "tus",
    key,
    accountId: "acct",
    dir: "",
    name: "stale.txt",
    size: 3,
    lastModified: file.lastModified,
    sha256: sha,
    uploadUrl: "/api/files/tus/1",
    expiresAt: Date.now() - 1000,
    chunk: 3,
    updatedAt: Date.now(),
  });

  await runTusUpload({ accountId: "acct", dir: "", file, chunkSize: 3, transport: transportFor(fake, fake.published) });
  assert.ok(
    fake.requests.some((r) => r.method === "DELETE"),
    "a session past Upload-Expires is terminated before a new one is created",
  );
});

test("a network interruption is retried and the upload still completes", async () => {
  installStorage();
  const fake = makeFakeServer({ networkFailures: 2 });
  const file = makeFile("flaky.bin", bytesOf("0123456789abcdef0123456789abcdef"));

  const result = await runTusUpload({
    accountId: "acct",
    dir: "",
    file,
    chunkSize: 8,
    transport: transportFor(fake, fake.published),
  });

  assert.equal(result.verified, true);
  assert.equal(fake.published.length, 1);
  assert.equal(
    new TextDecoder().decode(fake.published[0]!.bytes),
    "0123456789abcdef0123456789abcdef",
    "a retried chunk must not duplicate or drop bytes",
  );
});

test("a checksum mismatch is reported and leaves the session resumable", async () => {
  installStorage();
  const fake = makeFakeServer({ patchStatus: 460 });
  const file = makeFile("bad.bin", bytesOf("bytes"));

  await assert.rejects(
    runTusUpload({ accountId: "acct", dir: "", file, chunkSize: 4, transport: transportFor(fake) }),
    (err: unknown) => isUploadError(err) && err.code === "checksum_mismatch",
  );
  const records = readTusPending();
  assert.equal(records.length, 1, "a checksum failure keeps the record: the chunk can be resent");
});

test("a file over limits.max_file_bytes is reported as too large, not as a generic failure", async () => {
  installStorage();
  const fake = makeFakeServer({ maxFile: 2 });
  const file = makeFile("big.bin", bytesOf("three"));

  await assert.rejects(
    runTusUpload({ accountId: "acct", dir: "", file, chunkSize: 4, transport: transportFor(fake) }),
    (err: unknown) => isUploadError(err) && err.code === "file_too_large" && err.status === 413,
  );
  assert.equal(readTusPending().length, 0, "a refused creation leaves nothing to resume");
});

test("a chunk over limits.upload_chunk_bytes is retried with a smaller chunk", async () => {
  installStorage();
  // The server refuses anything above 4 bytes; the client starts at 8.
  const fake = makeFakeServer({ chunkLimit: 4 });
  const file = makeFile("chunky.bin", bytesOf("0123456789abcdef"));

  const result = await runTusUpload({
    accountId: "acct",
    dir: "",
    file,
    chunkSize: 8,
    transport: transportFor(fake, fake.published),
  });

  assert.equal(result.verified, true);
  const sizes = fake.requests.filter((r) => r.method === "PATCH" && (r.bytes ?? 0) > 0).map((r) => r.bytes);
  assert.ok(sizes.some((n) => (n ?? 0) <= 4), `expected the chunk to shrink, saw ${sizes.join(",")}`);
  assert.equal(new TextDecoder().decode(fake.published[0]!.bytes), "0123456789abcdef");
});

test("a full quota is surfaced as quota_exceeded, not as a failed upload", async () => {
  installStorage();
  const fake = makeFakeServer({ quotaFull: true });
  const file = makeFile("q.bin", bytesOf("x"));

  await assert.rejects(
    runTusUpload({ accountId: "acct", dir: "", file, chunkSize: 1, transport: transportFor(fake) }),
    (err: unknown) => isUploadError(err) && err.code === "quota_exceeded" && err.status === 507,
  );
});

test("a published file whose checksum differs is not reported as verified", async () => {
  installStorage();
  const fake = makeFakeServer({ corruptOnPublish: true });
  const file = makeFile("corrupt.bin", bytesOf("content"));

  const result = await runTusUpload({
    accountId: "acct",
    dir: "",
    file,
    chunkSize: 4,
    transport: transportFor(fake, fake.published),
  });

  assert.equal(result.verified, false, "a mismatched OC-Checksum must never be reported as verified");
});

test("cancelling terminates the session and leaves no record", async () => {
  installStorage();
  const fake = makeFakeServer();
  const controller = new AbortController();
  const file = makeFile("cancel.bin", bytesOf("0123456789abcdef"));

  const promise = runTusUpload({
    accountId: "acct",
    dir: "",
    file,
    chunkSize: 4,
    signal: controller.signal,
    transport: transportFor(fake),
  });
  controller.abort();
  await assert.rejects(promise, (err: unknown) => isUploadError(err) && err.code === "cancelled");
  assert.equal(readTusPending().length, 0, "a cancelled upload is not offered for resume");
});

test("a pending scan is reported as a state, and the upload is still a success", async () => {
  installStorage();
  const fake = makeFakeServer();
  const file = makeFile("scanned.bin", bytesOf("content"));
  const transport = transportFor(fake, fake.published);
  // The content gate holds the bytes: 423 with the JSON code the server uses for this case.
  transport.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input.toString();
    if (url.includes("/api/files/download")) {
      return new Response(JSON.stringify({ error: "scan_pending", message: "awaiting a scan" }), { status: 423 });
    }
    return fake.fetch(input, init);
  }) as typeof fetch;

  const result = await runTusUpload({ accountId: "acct", dir: "", file, chunkSize: 7, transport });

  assert.equal(result.scan, "pending", "the gate's 423 scan_pending must surface as awaiting a scan");
  assert.equal(fake.published.length, 1, "the file is published even though it is not readable yet");
});

test("a blocked scan is reported separately from a pending one", async () => {
  installStorage();
  const fake = makeFakeServer();
  const file = makeFile("evil.bin", bytesOf("content"));
  const transport = transportFor(fake, fake.published);
  transport.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input.toString();
    if (url.includes("/api/files/download")) {
      return new Response(JSON.stringify({ error: "content_blocked", message: "blocked" }), { status: 409 });
    }
    return fake.fetch(input, init);
  }) as typeof fetch;

  const result = await runTusUpload({ accountId: "acct", dir: "", file, chunkSize: 7, transport });
  assert.equal(result.scan, "blocked");
});

test("a lost final response is recognised when the bytes are already published", async () => {
  installStorage();
  // The fake knows a published file, but the session behind its URL is gone.
  const published = [{ dir: "", name: "already.txt", sha256: createHash("sha256").update(Buffer.from(bytesOf("present"))).digest("hex") }];
  const fake = makeFakeServer();
  const file = makeFile("already.txt", bytesOf("present"));
  const key = pendingKey("acct", "", "already.txt");
  const { upsertTusPending } = await import("../src/upload-protocol");
  upsertTusPending({
    protocol: "tus",
    key,
    accountId: "acct",
    dir: "",
    name: "already.txt",
    size: 7,
    lastModified: file.lastModified,
    sha256: published[0]!.sha256,
    uploadUrl: "/api/files/tus/404",
    expiresAt: null,
    chunk: 7,
    updatedAt: Date.now(),
  });

  const result = await runTusUpload({ accountId: "acct", dir: "", file, chunkSize: 7, transport: transportFor(fake, published) });

  assert.equal(result.node?.name, "already.txt", "the published node is returned rather than a failure");
  assert.equal(fake.requests.filter((r) => r.method === "POST").length, 0, "no new session was created");
  assert.equal(fake.published.length, 0, "no bytes were re-sent");
});

test("a stored record is written before the first byte so a reload can find the session", async () => {
  installStorage();
  const fake = makeFakeServer();
  const file = makeFile("early.bin", bytesOf("abc"));

  await assert.rejects(
    runTusUpload({ accountId: "acct", dir: "sub", file, chunkSize: 3, transport: transportFor(lockedFake(fake)) }),
    (err: unknown) => isUploadError(err) && err.code === "locked",
  );
  const records = readTusPending();
  assert.equal(records.length, 1);
  assert.equal(records[0]!.uploadUrl, "/api/files/tus/1", "the creation Location is stored");
  assert.equal(records[0]!.dir, "sub");
  removeTusPending(records[0]!.key);
});

test("the legacy store and the tus store do not collide", () => {
  const storage = installStorage();
  storage.setItem("wc.pendingUploads", JSON.stringify([{
    id: "legacy-1", dir: "", name: "old.bin", size: 3, lastModified: 1, offset: 1, chunk: 3, updatedAt: Date.now(),
  }]));
  assert.equal(readLegacyPending().length, 1);
  assert.equal(readTusPending().length, 0, "the two protocols keep separate records");
});

test("DetailedError from the library is classified by status", async () => {
  // The engine depends on `DetailedError` shape for classification; this pins the assumption
  // against the actual library rather than against a hand-made imitation.
  const errorClass = DetailedError as unknown as new (
    message: string,
    cause: unknown,
    request: unknown,
    response: unknown,
  ) => DetailedError;
  const err = new errorClass(
    "test",
    null,
    {
      getHeader: () => "sha256 x",
      getMethod: () => "PATCH",
      getURL: () => "/api/files/tus/1",
    },
    {
      getStatus: () => 460,
      getBody: () => "the chunk does not match Upload-Checksum",
      getHeader: () => undefined,
      getUnderlyingObject: () => ({}),
    },
  );
  assert.equal(err.originalResponse?.getStatus(), 460);
});
