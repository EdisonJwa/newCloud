// The upload queue.
//
// The Files view used to hold a single "done of total" counter and call it per-file status. That was
// accurate for a batch of five small files and wrong for everything a resumable upload is for: there
// was no per-file state to show, nothing to cancel, and a failed file left no row to retry. This is
// the queue the upload manager needs, kept out of the component so its state machine can be tested
// with a fake runner rather than through a browser.
//
// The rules it encodes:
//
//   * Files upload ONE at a time. A parallel batch would multiply the number of sessions per account
//     (the server bounds them) and make "which one failed?" a per-row question the progress area
//     could not answer. The tus protocol's parallelism is within one file, joined at the end, and
//     that is where the throughput comes from.
//   * A cancel is immediate and final for that file. The runner is given an AbortSignal; the tus
//     engine terminates the session so its staged bytes are released, and the legacy engine stops
//     between chunks.
//   * A failure is retryable while the File object is still held. A page reload loses the objects,
//     which is why the resume panel exists separately.
//   * A published-but-unscanned file is NOT a failure. It is `awaiting_scan`: the bytes are stored,
//     the server's content gate is refusing to read them until the scanner returns a verdict, and the
//     file appears in the listing. Calling that "failed" would invite a re-upload of something that
//     is already there.

import type { ScanState } from "./upload-protocol";
import type { UploadResult } from "./upload";

/** The state of one file in the queue. */
export type QueuePhase =
  | "queued"
  /** Reading the file to compute its digest. No bytes sent yet. */
  | "hashing"
  | "uploading"
  /** The last chunk was accepted; the server is publishing and we are waiting for the answer. */
  | "finishing"
  | "done"
  /** Published, and the content gate says the scanner has not cleared it yet. */
  | "awaiting_scan"
  /** Published, and the scanner refused the content. */
  | "blocked"
  | "failed"
  | "cancelled";

export interface QueueItem {
  id: number;
  file: File;
  /** The destination the file was dropped on. A retry goes there even if the view has moved on. */
  dir: string;
  name: string;
  size: number;
  phase: QueuePhase;
  /** Bytes the server has accepted. */
  sent: number;
  /** Bytes read locally for the digest. Equal to `size` once hashing is done. */
  hashed: number;
  /** Whether the file has to be hashed before any bytes are sent (the tus path does; legacy does not). */
  digestRequired: boolean;
  verified: boolean;
  resumed: boolean;
  /** The stable failure code, when the phase is `failed`. */
  errorCode: string | null;
  errorMessage: string;
}

export interface QueueRunOptions {
  file: File;
  dir: string;
  signal: AbortSignal;
  onProgress: (sent: number, total: number) => void;
  onHashing: (hashed: number, total: number) => void;
}

export interface UploadQueueOptions {
  run: (options: QueueRunOptions) => Promise<UploadResult>;
  /** Whether `run` hashes the file first, which decides if a `hashing` phase is shown. */
  digestRequired: boolean;
  onChange: (items: readonly QueueItem[]) => void;
}

const PHASE_IS_ACTIVE = new Set<QueuePhase>(["hashing", "uploading", "finishing"]);
const PHASE_IS_FINISHED = new Set<QueuePhase>(["done", "awaiting_scan", "blocked", "failed", "cancelled"]);

/** phaseForScan maps the probe's answer to the phase the row shows. */
export function phaseForScan(scan: ScanState): QueuePhase {
  if (scan === "pending") return "awaiting_scan";
  if (scan === "blocked") return "blocked";
  return "done";
}

/** isActive reports whether a phase means bytes are moving. */
export function isActive(phase: QueuePhase): boolean {
  return PHASE_IS_ACTIVE.has(phase);
}

/** isFinished reports whether a phase is terminal. */
export function isFinished(phase: QueuePhase): boolean {
  return PHASE_IS_FINISHED.has(phase);
}

export class UploadQueue {
  private items: QueueItem[] = [];
  private nextId = 1;
  private running = false;
  private readonly controllers = new Map<number, AbortController>();
  private readonly options: UploadQueueOptions;

  constructor(options: UploadQueueOptions) {
    this.options = options;
  }

  /** snapshot returns a copy, so a React setState never aliases the live array. */
  snapshot(): QueueItem[] {
    return this.items.map((item) => ({ ...item }));
  }

  /** activeCount is the number of files with bytes still moving. */
  activeCount(): number {
    return this.items.filter((i) => isActive(i.phase)).length;
  }

  /** pendingCount is the number still queued or moving, for the "uploading x of y" line. */
  pendingCount(): number {
    return this.items.filter((i) => i.phase === "queued" || isActive(i.phase)).length;
  }

  /** add enqueues files for one destination and starts the pump. */
  add(files: readonly File[], dir: string): void {
    if (files.length === 0) return;
    for (const file of files) {
      // A cancelled row for the same file in the same place is superseded rather than stacked.
      this.items = this.items.filter(
        (item) => !(item.name === file.name && item.dir === dir && item.phase === "cancelled"),
      );
      this.items.push({
        id: this.nextId++,
        file,
        dir,
        name: file.name,
        size: file.size,
        phase: "queued",
        sent: 0,
        hashed: 0,
        digestRequired: this.options.digestRequired,
        verified: false,
        resumed: false,
        errorCode: null,
        errorMessage: "",
      });
    }
    this.emit();
    void this.pump();
  }

  /** cancel aborts one file. A queued item is removed from the pump; a running one is aborted. */
  cancel(id: number): void {
    const item = this.items.find((i) => i.id === id);
    if (!item) return;
    if (item.phase === "queued") {
      item.phase = "cancelled";
      this.emit();
      return;
    }
    if (!isActive(item.phase)) return;
    this.controllers.get(id)?.abort();
    // The pump observes the abort and sets the final phase; setting it here would race the runner's
    // own cleanup (which terminates the session) and show a cancelled row before the bytes stopped.
  }

  /** cancelAll stops every queued and running file. */
  cancelAll(): void {
    for (const item of this.items) {
      if (item.phase === "queued") item.phase = "cancelled";
      else if (isActive(item.phase)) this.controllers.get(item.id)?.abort();
    }
    this.emit();
  }

  /** retry re-queues a failed or cancelled file, while its File object is still held. */
  retry(id: number): void {
    const item = this.items.find((i) => i.id === id);
    if (!item) return;
    if (item.phase !== "failed" && item.phase !== "cancelled" && item.phase !== "blocked") return;
    item.phase = "queued";
    item.sent = 0;
    item.hashed = 0;
    item.errorCode = null;
    item.errorMessage = "";
    item.verified = false;
    this.emit();
    void this.pump();
  }

  /** remove drops a finished row. A running row is refused: it must be cancelled first. */
  remove(id: number): void {
    const item = this.items.find((i) => i.id === id);
    if (!item || !isFinished(item.phase)) return;
    this.items = this.items.filter((i) => i.id !== id);
    this.emit();
  }

  /** clearFinished drops every terminal row. It is what happens after a successful batch reload. */
  clearFinished(): void {
    this.items = this.items.filter((i) => !isFinished(i.phase));
    this.emit();
  }

  private emit(): void {
    this.options.onChange(this.snapshot());
  }

  private update(id: number, patch: Partial<QueueItem>): void {
    const item = this.items.find((i) => i.id === id);
    if (!item) return;
    Object.assign(item, patch);
    this.emit();
  }

  /**
   * pump runs queued files one at a time.
   *
   * A single pump rather than one loop per file: the queue's whole purpose is a defined order, and
   * two pumps started by two `add` calls would upload two files at once after a fast first click.
   */
  private async pump(): Promise<void> {
    if (this.running) return;
    this.running = true;
    try {
      for (;;) {
        const next = this.items.find((i) => i.phase === "queued");
        if (!next) return;
        await this.runOne(next);
      }
    } finally {
      this.running = false;
    }
  }

  private async runOne(item: QueueItem): Promise<void> {
    const controller = new AbortController();
    this.controllers.set(item.id, controller);
    this.update(item.id, { phase: this.options.digestRequired ? "hashing" : "uploading" });

    try {
      const result = await this.options.run({
        file: item.file,
        dir: item.dir,
        signal: controller.signal,
        onProgress: (sent) => {
          // A file that has started sending has stopped hashing. Both are progress, but showing
          // "checking" while bytes are moving would be a lie about what the bar means.
          this.update(item.id, { phase: "uploading", sent });
        },
        onHashing: (hashed) => this.update(item.id, { hashed }),
      });

      // The last chunk is accepted; publishing is the server's step and it has already happened by
      // the time `run` resolves, so the finishing phase is only observable for a moment.
      this.update(item.id, {
        phase: phaseForScan(result.scan),
        sent: item.size,
        hashed: item.size,
        verified: result.verified,
        resumed: result.resumed,
        errorCode: null,
        errorMessage: "",
      });
    } catch (err) {
      const cancelled = controller.signal.aborted;
      const code = errorCodeOf(err);
      this.update(item.id, {
        phase: cancelled || code === "cancelled" ? "cancelled" : "failed",
        errorCode: code,
        errorMessage: errorMessageOf(err),
      });
    } finally {
      this.controllers.delete(item.id);
    }
  }
}

/** errorCodeOf reads the stable code from an upload failure, or a generic one. */
export function errorCodeOf(err: unknown): string | null {
  if (typeof err !== "object" || err === null) return null;
  const shape = err as { code?: unknown };
  return typeof shape.code === "string" ? shape.code : null;
}

function errorMessageOf(err: unknown): string {
  if (err instanceof Error) return err.message;
  return String(err);
}
