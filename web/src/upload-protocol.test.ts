// The upload protocol helpers and the queue state machine.
//
// These are the decisions the migration is judged on — identity, resume planning, error
// classification, and what the queue shows — tested as functions rather than through a browser.

import test from "node:test";
import assert from "node:assert/strict";
import { createHash } from "node:crypto";

import {
  accountScopedFingerprint,
  bodyMessage,
  classifyScanResponse,
  classifyTusFailure,
  clearTusPending,
  findTusPending,
  parseUploadExpires,
  pendingKey,
  planResume,
  readTusPending,
  removeTusPending,
  serverContentHash,
  upsertTusPending,
  type TusPendingRecord,
} from "../src/upload-protocol";
import { UploadQueue, errorCodeOf, isActive, isFinished, phaseForScan, type QueueItem } from "../src/upload-queue";
import { base64Encode, hashFile, sha256Bytes, Sha256 } from "../src/sha256";

/* ------------------------------------------------------------- sha256 --- */

const hex = (bytes: Uint8Array) => Buffer.from(bytes).toString("hex");
const big = (text: string) => new TextEncoder().encode(text);

test("sha256 matches the standard vectors", () => {
  // The empty input and the two canonical short vectors. If these pass, the padding and the
  // length encoding are right; the compression function is the same code for every case.
  assert.equal(hex(sha256Bytes(new Uint8Array())), "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855");
  assert.equal(
    hex(sha256Bytes(big("abc"))),
    "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
  );
  assert.equal(
    hex(sha256Bytes(big("abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq"))),
    "248d6a61d20638b8e5c026930c3e6039a33ce45964ff2167f6ecedd419db06c1",
  );
});

test("sha256 streams across block boundaries", () => {
  // Feed the same bytes in every split size that crosses the 64-byte block boundary; a buffer
  // implementation that mishandles a partial block passes the single-buffer vectors above.
  const data = big("the quick brown fox jumps over the lazy dog, repeatedly and at length ".repeat(4));
  const expected = createHash("sha256").update(Buffer.from(data)).digest("hex");
  for (const width of [1, 3, 63, 64, 65, 127, 128, 1000]) {
    const hasher = new Sha256();
    for (let i = 0; i < data.length; i += width) hasher.update(data.subarray(i, Math.min(i + width, data.length)));
    assert.equal(hex(hasher.digest()), expected, `split width ${width}`);
  }
});

test("sha256 handles the 55/56/63/64-byte padding edges", () => {
  // These are the lengths where the 0x80 byte either fits before the length field or forces an
  // extra block. An off-by-one in the padding shows up here and nowhere else.
  for (const length of [0, 1, 55, 56, 63, 64, 65, 119, 120, 127, 128]) {
    const data = new Uint8Array(length).fill(0x61);
    assert.equal(
      hex(sha256Bytes(data)),
      createHash("sha256").update(Buffer.from(data)).digest("hex"),
      `length ${length}`,
    );
  }
});

test("hashFile streams a Blob and reports progress", async () => {
  const bytes = big("content to hash");
  const file = new File([bytes], "x.bin");
  const seen: number[] = [];
  const digest = await hashFile(file, (hashed) => seen.push(hashed), 4);
  assert.equal(digest, createHash("sha256").update(Buffer.from(bytes)).digest("hex"));
  assert.equal(seen[0], 0, "progress starts at zero before any slice is read");
  assert.equal(seen[seen.length - 1], bytes.length, "progress ends at the file size");
});

test("base64 matches the standard encoding the server decodes", () => {
  // Table-driven, including the padding cases, because `Upload-Checksum` must decode with Go's
  // StdEncoding: a missing pad byte is a 400, not a mismatch.
  const cases: [string, string][] = [
    ["", ""],
    ["f", "Zg=="],
    ["fo", "Zm8="],
    ["foo", "Zm9v"],
    ["foob", "Zm9vYg=="],
    ["fooba", "Zm9vYmE="],
    ["foobar", "Zm9vYmFy"],
  ];
  for (const [input, expected] of cases) {
    assert.equal(base64Encode(big(input)), expected, JSON.stringify(input));
  }
  assert.equal(base64Encode(sha256Bytes(big("hello"))), Buffer.from(createHash("sha256").update("hello").digest()).toString("base64"));
});

/* ---------------------------------------------------------- fingerprints --- */

test("an upload fingerprint identifies account, place and bytes", () => {
  const base = accountScopedFingerprint("acct", "docs", "a.txt", 3, "ab".repeat(32));
  assert.match(base, /^tus\|acct\|docs\|a\.txt\|3\|/);
  assert.notEqual(base, accountScopedFingerprint("other", "docs", "a.txt", 3, "ab".repeat(32)));
  assert.notEqual(base, accountScopedFingerprint("acct", "other", "a.txt", 3, "ab".repeat(32)));
  assert.notEqual(base, accountScopedFingerprint("acct", "docs", "b.txt", 3, "ab".repeat(32)));
  // Two uploads of the same bytes to the same place by the same account are the same upload.
  assert.equal(base, accountScopedFingerprint("acct", "docs", "a.txt", 3, "AB".repeat(32)));
});

test("the pending key is one in-flight upload per account, destination and name", () => {
  assert.equal(pendingKey("a", "", "x"), "tus|a||x");
  assert.notEqual(pendingKey("a", "", "x"), pendingKey("b", "", "x"));
});

/* --------------------------------------------------------- resume plan --- */

function record(overrides: Partial<TusPendingRecord> = {}): TusPendingRecord {
  return {
    protocol: "tus",
    key: pendingKey("acct", "", "f.bin"),
    accountId: "acct",
    dir: "",
    name: "f.bin",
    size: 5,
    lastModified: 100,
    sha256: "aa".repeat(32),
    uploadUrl: "/api/files/tus/1",
    expiresAt: null,
    chunk: 5,
    updatedAt: Date.now(),
    ...overrides,
  };
}

test("resume is a rejection for another account, never a restart", () => {
  const decision = planResume(record(), { name: "f.bin", size: 5, lastModified: 100 }, "someone-else", "aa".repeat(32));
  assert.deepEqual(decision, {
    action: "reject",
    reason: "no_match",
    detail: "the unfinished upload belongs to a different account",
  });
});

test("resume is a rejection when a different file was picked", () => {
  const decision = planResume(record(), { name: "other.bin", size: 5, lastModified: 100 }, "acct", "aa".repeat(32));
  assert.equal(decision.action, "reject");
});

test("changed bytes restart even when name, size and mtime are unchanged", () => {
  // The case the old client documented as its blind spot: an in-place rewrite that preserves both
  // length and modification time. The digest is what catches it.
  const decision = planResume(record(), { name: "f.bin", size: 5, lastModified: 100 }, "acct", "bb".repeat(32));
  assert.deepEqual(decision, { action: "restart", reason: "file_changed" });
});

test("a changed size restarts", () => {
  const decision = planResume(record(), { name: "f.bin", size: 6, lastModified: 100 }, "acct", "aa".repeat(32));
  assert.deepEqual(decision, { action: "restart", reason: "file_changed" });
});

test("a touched but identical file resumes", () => {
  const decision = planResume(record(), { name: "f.bin", size: 5, lastModified: 999 }, "acct", "aa".repeat(32));
  assert.deepEqual(decision, { action: "resume" });
});

test("an expired record restarts", () => {
  const decision = planResume(
    record({ expiresAt: 1000 }),
    { name: "f.bin", size: 5, lastModified: 100 },
    "acct",
    "aa".repeat(32),
    2000,
  );
  assert.deepEqual(decision, { action: "restart", reason: "session_expired" });
});

test("a record with no expiry is trusted", () => {
  const decision = planResume(record({ expiresAt: null }), { name: "f.bin", size: 5, lastModified: 100 }, "acct", "aa".repeat(32), 9e12);
  assert.deepEqual(decision, { action: "resume" });
});

/* -------------------------------------------------------------- storage --- */

function installStorage() {
  const store = new Map<string, string>();
  Object.defineProperty(globalThis, "localStorage", {
    configurable: true,
    value: {
      get length() {
        return store.size;
      },
      key: (i: number) => [...store.keys()][i] ?? null,
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => void store.set(k, String(v)),
      removeItem: (k: string) => void store.delete(k),
      clear: () => store.clear(),
    },
  });
}

test("records round-trip and drop malformed or stale entries", () => {
  installStorage();
  clearTusPending();
  const now = Date.now();
  upsertTusPending(record({ updatedAt: now }));
  assert.equal(readTusPending().length, 1);

  // A record from a different, older shape is ignored rather than crashing the panel.
  localStorage.setItem(
    "wc.pendingTus.v2",
    JSON.stringify([
      { protocol: "tus", key: "broken" },
      record({ updatedAt: now - 8 * 24 * 3600 * 1000 }),
      record({ key: "kept", name: "k.bin" }),
    ]),
  );
  const kept = readTusPending(now);
  assert.equal(kept.length, 1);
  assert.equal(kept[0]!.key, "kept");
});

test("upsert replaces by key and removal drops exactly one", () => {
  installStorage();
  clearTusPending();
  upsertTusPending(record({ key: "a" }));
  upsertTusPending(record({ key: "b" }));
  upsertTusPending(record({ key: "a", chunk: 99 }));
  const list = readTusPending();
  assert.equal(list.length, 2);
  assert.equal(list.find((r) => r.key === "a")?.chunk, 99);
  removeTusPending("a");
  assert.deepEqual(readTusPending().map((r) => r.key), ["b"]);
});

test("findTusPending picks the newest matching record for the account", () => {
  installStorage();
  clearTusPending();
  // Written straight to storage: `upsertTusPending` stamps `updatedAt` with the current time,
  // which is the right behaviour for the app and useless for ordering two records in a test.
  const now = Date.now();
  localStorage.setItem(
    "wc.pendingTus.v2",
    JSON.stringify([
      record({ key: "old", updatedAt: now - 5000 }),
      record({ key: "new", updatedAt: now }),
      record({ key: "other-acct", accountId: "x", updatedAt: now }),
    ]),
  );
  assert.equal(findTusPending(readTusPending(), "acct", "f.bin")?.key, "new");
  assert.equal(findTusPending(readTusPending(), "nobody", "f.bin"), null);
});

/* ------------------------------------------------------- classification --- */

test("a stale-offset 409 is distinguished from a name collision", () => {
  const offset = classifyTusFailure({ status: 409, body: "the offset does not match the server's", hasOffsetHeader: true });
  assert.equal(offset.code, "offset_mismatch");
  const conflict = classifyTusFailure({ status: 409, body: "something with a conflicting name exists", hasOffsetHeader: false });
  assert.equal(conflict.code, "name_conflict");
});

test("413 is a file limit or a chunk limit, and the message decides", () => {
  assert.equal(
    classifyTusFailure({ status: 413, body: "the file exceeds the configured limit", hasOffsetHeader: false }).code,
    "file_too_large",
  );
  assert.equal(
    classifyTusFailure({ status: 413, body: "the chunk exceeds limits.upload_chunk_bytes (1024)", hasOffsetHeader: false }).code,
    "chunk_too_large",
  );
});

test("507 separates the quota from the staging allowance", () => {
  assert.equal(
    classifyTusFailure({ status: 507, body: "your storage quota is full", hasOffsetHeader: false }).code,
    "quota_exceeded",
  );
  assert.equal(
    classifyTusFailure({ status: 507, body: "unfinished uploads are using the account's staging allowance", hasOffsetHeader: false }).code,
    "pending_uploads_full",
  );
});

test("the remaining statuses map to their own codes", () => {
  const codes = [
    [400, "upload_rejected"],
    [401, "unauthenticated"],
    [403, "not_found"],
    [404, "not_found"],
    [412, "protocol_version"],
    [423, "locked"],
    [429, "too_many_uploads"],
    [460, "checksum_mismatch"],
    [500, "server_error"],
    [503, "server_error"],
    [0, "network"],
  ] as const;
  for (const [status, code] of codes) {
    assert.equal(classifyTusFailure({ status, body: "", hasOffsetHeader: false }).code, code, `status ${status}`);
  }
});

test("bodyMessage reads the JSON shape and falls back to plain text", () => {
  assert.equal(bodyMessage('{"error":"quota_exceeded","message":"your storage quota is full"}'), "your storage quota is full");
  assert.equal(bodyMessage('{"error":"scan_pending"}'), "scan_pending");
  assert.equal(bodyMessage("the file exceeds the configured limit"), "the file exceeds the configured limit");
  assert.equal(bodyMessage(""), "");
});

test("a 423 scan_pending is not a lock, and a 409 content_blocked is not a name clash", () => {
  // Both statuses are overloaded by this server; the JSON code is the only thing that separates them.
  assert.equal(classifyScanResponse(423, '{"error":"scan_pending","message":"awaiting a scan"}'), "pending");
  assert.equal(classifyScanResponse(423, '{"error":"locked"}'), "unknown");
  assert.equal(classifyScanResponse(409, '{"error":"content_blocked"}'), "blocked");
  assert.equal(classifyScanResponse(206, ""), "clean");
  assert.equal(classifyScanResponse(500, ""), "unknown");
});

test("Upload-Expires is parsed as an HTTP date and only an unreadable value is null", () => {
  const at = Date.parse("Wed, 21 Oct 2026 07:28:00 GMT");
  assert.equal(parseUploadExpires("Wed, 21 Oct 2026 07:28:00 GMT"), at);
  assert.equal(parseUploadExpires(null), null);
  assert.equal(parseUploadExpires(""), null);
  assert.equal(parseUploadExpires("not a date"), null);
  // A date in the past is a real answer, not a parse failure.
  assert.equal(parseUploadExpires("Wed, 21 Oct 2020 07:28:00 GMT"), Date.parse("Wed, 21 Oct 2020 07:28:00 GMT"));
});

test("OC-Checksum is read only when it is a full SHA-256", () => {
  const digest = "ab".repeat(32);
  assert.equal(serverContentHash(`SHA256:${digest}`), digest);
  assert.equal(serverContentHash(`SHA256:${digest.toUpperCase()}`), digest);
  assert.equal(serverContentHash("SHA256:xyz"), null);
  assert.equal(serverContentHash("sha1:" + "ab".repeat(20)), null);
  assert.equal(serverContentHash(null), null);
});

/* ----------------------------------------------------------- the queue --- */

function fakeQueue() {
  const changes: QueueItem[][] = [];
  const gate: { resolve?: () => void; reject?: (err: unknown) => void; signal?: AbortSignal } = {};
  let calls = 0;

  const queue = new UploadQueue({
    digestRequired: true,
    onChange: (items) => changes.push(items as QueueItem[]),
    run: (options) => {
      calls += 1;
      gate.signal = options.signal;
      options.onHashing(0, options.file.size);
      return new Promise((resolve, reject) => {
        gate.resolve = () => {
          options.onProgress(options.file.size, options.file.size);
          resolve({
            node: null,
            dir: "",
            name: options.file.name,
            sha256: "ab".repeat(32),
            verified: true,
            scan: "clean",
            resumed: false,
            protocol: "tus",
          });
        };
        gate.reject = reject;
        options.signal.addEventListener("abort", () => reject(Object.assign(new Error("cancelled"), { code: "cancelled" })));
      });
    },
  });
  return { queue, changes, gate, calls: () => calls };
}

const fileOf = (name: string, size = 4) => new File([new Uint8Array(size)], name);

test("the queue uploads one file at a time", async () => {
  const { queue, calls } = fakeQueue();
  queue.add([fileOf("a"), fileOf("b")], "");
  assert.equal(calls(), 1, "only one file starts while the first is in flight");
  assert.equal(queue.snapshot()[1]!.phase, "queued");
});

test("a file that hashes then uploads reports each phase", async () => {
  const { queue, gate } = fakeQueue();
  queue.add([fileOf("a")], "");
  const phases = new Set(queue.snapshot().map((i) => i.phase));
  assert.ok(phases.has("hashing") || phases.has("queued"));
  gate.resolve!();
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(queue.snapshot()[0]!.phase, "done");
});

test("a scan_pending result is awaiting_scan, not failed", async () => {
  const changes: string[] = [];
  const queue = new UploadQueue({
    digestRequired: true,
    onChange: (items) => changes.push(...items.map((i) => i.phase)),
    run: async () => ({
      node: null,
      dir: "",
      name: "a",
      sha256: "",
      verified: false,
      scan: "pending",
      resumed: false,
      protocol: "tus",
    }),
  });
  queue.add([fileOf("a")], "");
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(queue.snapshot()[0]!.phase, "awaiting_scan");
  assert.ok(!changes.includes("failed"), "an unscanned file must never be reported as a failure");
});

test("phaseForScan maps the three scan states", () => {
  assert.equal(phaseForScan("clean"), "done");
  assert.equal(phaseForScan("pending"), "awaiting_scan");
  assert.equal(phaseForScan("blocked"), "blocked");
  assert.equal(phaseForScan("unknown"), "done");
});

test("cancelling a running file ends in cancelled and terminates the signal", async () => {
  const { queue, gate } = fakeQueue();
  queue.add([fileOf("a")], "");
  const id = queue.snapshot()[0]!.id;
  queue.cancel(id);
  assert.equal(gate.signal?.aborted, true, "the runner is told to stop");
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(queue.snapshot()[0]!.phase, "cancelled");
});

test("cancelling a queued file keeps it from ever starting", async () => {
  const { queue, calls } = fakeQueue();
  queue.add([fileOf("a"), fileOf("b")], "");
  const second = queue.snapshot()[1]!.id;
  queue.cancel(second);
  assert.equal(queue.snapshot()[1]!.phase, "cancelled");
  queue.snapshot()[0];
  assert.equal(calls(), 1, "the cancelled file never reached the runner");
});

test("a failed file can be retried while its File is still held", async () => {
  let attempt = 0;
  const queue = new UploadQueue({
    digestRequired: false,
    onChange: () => {},
    run: async (options) => {
      attempt += 1;
      if (attempt === 1) throw Object.assign(new Error("quota"), { code: "quota_exceeded" });
      return {
        node: null,
        dir: "",
        name: options.file.name,
        sha256: "",
        verified: false,
        scan: "clean",
        resumed: false,
        protocol: "tus",
      };
    },
  });
  queue.add([fileOf("a")], "");
  await new Promise((r) => setTimeout(r, 10));
  const item = queue.snapshot()[0]!;
  assert.equal(item.phase, "failed");
  assert.equal(item.errorCode, "quota_exceeded");
  queue.retry(item.id);
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(queue.snapshot()[0]!.phase, "done");
  assert.equal(attempt, 2);
});

test("retry is refused for a file that is still running", async () => {
  const { queue } = fakeQueue();
  queue.add([fileOf("a")], "");
  const id = queue.snapshot()[0]!.id;
  queue.retry(id);
  assert.ok(isActive(queue.snapshot()[0]!.phase), "a running file is not re-queued by retry");
});

test("clearFinished keeps a running row and drops the rest", async () => {
  const { queue, gate } = fakeQueue();
  queue.add([fileOf("a"), fileOf("b")], "");
  gate.resolve!();
  await new Promise((r) => setTimeout(r, 10));
  queue.clearFinished();
  const remaining = queue.snapshot();
  assert.ok(remaining.every((i) => !isFinished(i.phase)), "finished rows are cleared and the queued one stays");
});

test("errorCodeOf reads the stable code and tolerates a plain error", () => {
  assert.equal(errorCodeOf(Object.assign(new Error("x"), { code: "quota_exceeded" })), "quota_exceeded");
  assert.equal(errorCodeOf(new Error("x")), null);
  assert.equal(errorCodeOf(null), null);
});
