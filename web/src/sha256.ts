// Streaming SHA-256.
//
// Two things in the upload path need this, and neither can be served by `crypto.subtle`:
//
//   * **The whole-file digest.** `crypto.subtle.digest` takes a single buffer, so using it on a
//     20 GiB file would mean reading 20 GiB into memory. The digest exists to prove that a resumed
//     upload is fed the same bytes it started with, so it has to be computed incrementally.
//   * **A chunk digest on every `PATCH`.** The tus checksum extension needs the digest of the exact
//     chunk body, and it is sent as `Upload-Checksum: sha256 <base64>`.
//
// `crypto.subtle` is also only present in a secure context. A deployment reached over plain HTTP on
// a LAN address has no `subtle` at all, and an upload path that silently stops sending checksums is
// worse than one that never claimed to: the server would accept unverified chunks while the UI says
// "verified". A small, dependency-free implementation has neither failure mode.
//
// It is a straightforward FIPS 180-4 implementation: 32-bit words, a 64-byte block buffer, and a
// length encoded as a 64-bit big-endian bit count. It is not constant-time and does not need to be —
// nothing secret is ever hashed here.

const K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]);

const INITIAL = new Uint32Array([
  0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
]);

/** Sha256 hashes a byte stream incrementally. Feed it with `update`, then call `digest` once. */
export class Sha256 {
  private readonly state = new Uint32Array(INITIAL);
  private readonly block = new Uint8Array(64);
  private readonly words = new Uint32Array(64);
  private blockLength = 0;
  private bytesHashed = 0;
  private finished = false;

  /** update consumes the next part of the stream. The array is read, not retained. */
  update(data: Uint8Array): this {
    if (this.finished) throw new Error("sha256: update after digest");
    this.bytesHashed += data.length;

    let pos = 0;
    if (this.blockLength > 0) {
      const take = Math.min(64 - this.blockLength, data.length);
      this.block.set(data.subarray(0, take), this.blockLength);
      this.blockLength += take;
      pos = take;
      if (this.blockLength === 64) {
        this.compress(this.block, 0);
        this.blockLength = 0;
      }
    }
    while (pos + 64 <= data.length) {
      this.compress(data, pos);
      pos += 64;
    }
    if (pos < data.length) {
      this.block.set(data.subarray(pos), 0);
      this.blockLength = data.length - pos;
    }
    return this;
  }

  /** digest finishes the hash and returns the 32-byte result. It may be called once. */
  digest(): Uint8Array {
    if (this.finished) throw new Error("sha256: digest called twice");
    this.finished = true;

    const bitLength = BigInt(this.bytesHashed) * 8n;
    const high = Number((bitLength >> 32n) & 0xffffffffn) >>> 0;
    const low = Number(bitLength & 0xffffffffn) >>> 0;

    // Padding: 0x80, zeros to 56 mod 64, then the 64-bit big-endian bit count.
    const pad = new Uint8Array(this.blockLength < 56 ? 64 : 128);
    pad.set(this.block.subarray(0, this.blockLength));
    pad[this.blockLength] = 0x80;
    const tail = pad.length - 8;
    pad[tail] = (high >>> 24) & 0xff;
    pad[tail + 1] = (high >>> 16) & 0xff;
    pad[tail + 2] = (high >>> 8) & 0xff;
    pad[tail + 3] = high & 0xff;
    pad[tail + 4] = (low >>> 24) & 0xff;
    pad[tail + 5] = (low >>> 16) & 0xff;
    pad[tail + 6] = (low >>> 8) & 0xff;
    pad[tail + 7] = low & 0xff;

    for (let pos = 0; pos < pad.length; pos += 64) this.compress(pad, pos);

    const out = new Uint8Array(32);
    for (let i = 0; i < 8; i++) {
      const word = this.state[i] ?? 0;
      out[i * 4] = (word >>> 24) & 0xff;
      out[i * 4 + 1] = (word >>> 16) & 0xff;
      out[i * 4 + 2] = (word >>> 8) & 0xff;
      out[i * 4 + 3] = word & 0xff;
    }
    return out;
  }

  private compress(data: Uint8Array, offset: number): void {
    const w = this.words;
    for (let i = 0; i < 16; i++) {
      const p = offset + i * 4;
      w[i] = ((data[p] ?? 0) << 24) | ((data[p + 1] ?? 0) << 16) | ((data[p + 2] ?? 0) << 8) | (data[p + 3] ?? 0);
    }
    for (let i = 16; i < 64; i++) {
      const x = w[i - 15] ?? 0;
      const y = w[i - 2] ?? 0;
      const s0 = ((x >>> 7) | (x << 25)) ^ ((x >>> 18) | (x << 14)) ^ (x >>> 3);
      const s1 = ((y >>> 17) | (y << 15)) ^ ((y >>> 19) | (y << 13)) ^ (y >>> 10);
      w[i] = ((w[i - 16] ?? 0) + s0 + (w[i - 7] ?? 0) + s1) >>> 0;
    }

    let a = this.state[0] ?? 0;
    let b = this.state[1] ?? 0;
    let c = this.state[2] ?? 0;
    let d = this.state[3] ?? 0;
    let e = this.state[4] ?? 0;
    let f = this.state[5] ?? 0;
    let g = this.state[6] ?? 0;
    let h = this.state[7] ?? 0;

    for (let i = 0; i < 64; i++) {
      const S1 = ((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7));
      const ch = (e & f) ^ (~e & g);
      const temp1 = (h + S1 + ch + (K[i] ?? 0) + (w[i] ?? 0)) >>> 0;
      const S0 = ((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10));
      const maj = (a & b) ^ (a & c) ^ (b & c);
      const temp2 = (S0 + maj) >>> 0;

      h = g;
      g = f;
      f = e;
      e = (d + temp1) >>> 0;
      d = c;
      c = b;
      b = a;
      a = (temp1 + temp2) >>> 0;
    }

    this.state[0] = ((this.state[0] ?? 0) + a) >>> 0;
    this.state[1] = ((this.state[1] ?? 0) + b) >>> 0;
    this.state[2] = ((this.state[2] ?? 0) + c) >>> 0;
    this.state[3] = ((this.state[3] ?? 0) + d) >>> 0;
    this.state[4] = ((this.state[4] ?? 0) + e) >>> 0;
    this.state[5] = ((this.state[5] ?? 0) + f) >>> 0;
    this.state[6] = ((this.state[6] ?? 0) + g) >>> 0;
    this.state[7] = ((this.state[7] ?? 0) + h) >>> 0;
  }
}

/** sha256Bytes returns the digest of one buffer. The convenience form for chunk bodies. */
export function sha256Bytes(data: Uint8Array): Uint8Array {
  return new Sha256().update(data).digest();
}

/** hexEncode renders bytes as lowercase hex, the form `FileNode.sha256` and `OC-Checksum` use. */
export function hexEncode(bytes: Uint8Array): string {
  let out = "";
  for (const byte of bytes) out += byte.toString(16).padStart(2, "0");
  return out;
}

const BASE64_ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";

/**
 * base64Encode renders bytes as standard base64 with padding.
 *
 * Written out rather than assembled from `btoa(String.fromCharCode(...bytes))`: the spread form
 * overflows the argument limit on a large chunk, and this is the exact encoding the server decodes
 * for `Upload-Checksum`.
 */
export function base64Encode(bytes: Uint8Array): string {
  let out = "";
  for (let i = 0; i < bytes.length; i += 3) {
    const b0 = bytes[i] ?? 0;
    const b1 = bytes[i + 1];
    const b2 = bytes[i + 2];
    out += BASE64_ALPHABET[b0 >> 2];
    out += BASE64_ALPHABET[((b0 & 0x03) << 4) | ((b1 ?? 0) >> 4)];
    out += b1 === undefined ? "=" : BASE64_ALPHABET[((b1 & 0x0f) << 2) | ((b2 ?? 0) >> 6)];
    out += b2 === undefined ? "=" : BASE64_ALPHABET[b2 & 0x3f];
  }
  return out;
}

/** utf8 encodes a string, so metadata values are base64 of UTF-8 bytes rather than of UTF-16 units. */
export function utf8(text: string): Uint8Array {
  return new TextEncoder().encode(text);
}

/**
 * hashFile streams a File/Blob through SHA-256 without holding it in memory.
 *
 * `onProgress` receives the number of bytes hashed so far. It is called once before the first slice
 * so a caller can render "0 of N" without special-casing the start.
 */
export async function hashFile(
  file: Blob,
  onProgress?: (hashed: number, total: number) => void,
  sliceSize = 8 * 1024 * 1024,
): Promise<string> {
  const hasher = new Sha256();
  const total = file.size;
  const width = Math.max(1, sliceSize);
  onProgress?.(0, total);
  for (let offset = 0; offset < total; offset += width) {
    const end = Math.min(offset + width, total);
    const bytes = new Uint8Array(await file.slice(offset, end).arrayBuffer());
    hasher.update(bytes);
    onProgress?.(end, total);
  }
  return hexEncode(hasher.digest());
}
