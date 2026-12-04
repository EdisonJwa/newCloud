// The upload queue's rendering.
//
// One row per file, because a resumable upload is a thing with a name, a size and its own outcome —
// and the previous single "uploading 2 of 5" line could not say which of five files was the one that
// failed, nor offer to retry it.
//
// The statuses are the states the runner can actually reach, translated rather than invented:
//
//   checking        the digest is being read; no bytes have been sent, so this cannot fail the upload
//   uploading       bytes are moving; the bar is the server's acknowledged offset, not bytes sent
//   finishing       the last chunk was accepted and the server is publishing
//   done            published and readable
//   awaiting_scan   published, and the content gate is holding the bytes until a verdict arrives
//   blocked         published, and the scanner refused the content
//   failed          with a code, and retryable while the File object is held
//   cancelled       by the person, with the session terminated
//
// "Awaiting scan" is deliberately not a failure. The file is in the listing, the bytes are stored,
// and the only thing missing is a verdict; presenting that as an error would invite a re-upload of
// something that already succeeded.

import { Icon } from "../ui";
import { useI18n } from "../i18n";
import { isActive, isFinished, type QueueItem, type QueuePhase } from "../upload-queue";

/**
 * phaseTone maps a phase to the status-dot modifier.
 *
 * An empty string is the dot's own neutral colour: there is no `--muted` modifier, and asking for a
 * class that does not exist would render the default silently, which is how a "failed" row would end
 * up looking neutral.
 */
function phaseTone(phase: QueuePhase): "" | "accent" | "success" | "warning" | "danger" {
  if (phase === "done") return "success";
  if (phase === "awaiting_scan" || phase === "blocked") return "warning";
  if (phase === "failed") return "danger";
  if (phase === "cancelled") return "";
  return "accent";
}

/** errorKey names the translated explanation for a failure code. */
export function errorKey(code: string | null): string {
  switch (code) {
    case "file_too_large":
      return "upload.error.tooLarge";
    case "chunk_too_large":
      return "upload.error.chunkTooLarge";
    case "too_many_uploads":
      return "upload.error.tooMany";
    case "quota_exceeded":
      return "upload.error.quota";
    case "pending_uploads_full":
      return "upload.error.stagingFull";
    case "checksum_mismatch":
      return "upload.error.checksum";
    case "offset_mismatch":
      return "upload.error.offset";
    case "name_conflict":
      return "upload.error.nameConflict";
    case "locked":
      return "upload.error.locked";
    case "not_found":
    case "session_expired":
      return "upload.error.sessionExpired";
    case "protocol_version":
      return "upload.error.protocol";
    case "unauthenticated":
      return "upload.error.unauthenticated";
    case "network":
      return "upload.error.network";
    case "cancelled":
      return "upload.error.cancelled";
    case "file_changed":
      return "upload.error.fileChanged";
    default:
      return "upload.error.generic";
  }
}

function PhaseLabel({ item }: { item: QueueItem }) {
  const { t, fmt } = useI18n();
  switch (item.phase) {
    case "queued":
      return <>{t("upload.status.queued")}</>;
    case "hashing":
      return <>{t("upload.status.hashing", { done: fmt.size(item.hashed), total: fmt.size(item.size) })}</>;
    case "uploading":
      return <>{t("upload.status.uploading", { done: fmt.size(item.sent), total: fmt.size(item.size) })}</>;
    case "finishing":
      return <>{t("upload.status.finishing")}</>;
    case "done":
      return <>{t(item.verified ? "upload.status.doneVerified" : "upload.status.done")}</>;
    case "awaiting_scan":
      return <>{t("upload.status.awaitingScan")}</>;
    case "blocked":
      return <>{t("upload.status.blocked")}</>;
    case "cancelled":
      return <>{t("upload.status.cancelled")}</>;
    case "failed":
      return <>{t(errorKey(item.errorCode))}</>;
    default:
      return null;
  }
}

export interface UploadQueuePanelProps {
  items: readonly QueueItem[];
  onCancel: (id: number) => void;
  onRetry: (id: number) => void;
  onRemove: (id: number) => void;
  onClear: () => void;
}

export function UploadQueuePanel({ items, onCancel, onRetry, onRemove, onClear }: UploadQueuePanelProps) {
  const { t, fmt } = useI18n();
  if (items.length === 0) return null;

  const active = items.filter((item) => isActive(item.phase)).length;
  const finished = items.filter((item) => isFinished(item.phase)).length;

  return (
    <section className="wc-uploadqueue" aria-label={t("upload.queueLabel")}>
      <header className="wc-uploadqueue__head" role="status">
        <span className="serein-spinner" aria-hidden="true" data-idle={active === 0 ? "true" : undefined} />
        <span className="wc-uploadqueue__title">
          {active > 0
            ? t("upload.queueActive", { done: finished, total: items.length })
            : t("upload.queueDone", { n: items.length })}
        </span>
        {finished > 0 ? (
          <button
            type="button"
            className="serein-btn serein-btn--sm serein-btn--quiet"
            onClick={onClear}
          >
            {t("upload.clearFinished")}
          </button>
        ) : null}
      </header>
      <ul className="wc-uploadqueue__list">
        {items.map((item) => {
          const tone = phaseTone(item.phase);
          const showBar = item.phase === "hashing" || item.phase === "uploading" || item.phase === "finishing";
          const value = item.phase === "hashing" ? item.hashed : item.sent;
          return (
            <li key={item.id} className="wc-uploadqueue__row" data-phase={item.phase}>
              <span
                className={tone ? `serein-status-dot serein-status-dot--${tone}` : "serein-status-dot"}
                aria-hidden="true"
              />
              <span className="wc-uploadqueue__name" title={item.name}>
                {item.name}
              </span>
              {showBar ? (
                <progress
                  className="wc-meter wc-uploadqueue__meter"
                  max={Math.max(1, item.size)}
                  value={value}
                  aria-label={t("files.uploadProgress")}
                />
              ) : (
                <span className="wc-uploadqueue__size">{fmt.size(item.size)}</span>
              )}
              <span className="wc-uploadqueue__status">
                <PhaseLabel item={item} />
                {item.phase === "done" && item.resumed ? (
                  <span className="wc-uploadqueue__tag">{t("upload.resumedTag")}</span>
                ) : null}
              </span>
              <span className="wc-uploadqueue__actions">
                {isActive(item.phase) || item.phase === "queued" ? (
                  <button
                    type="button"
                    className="serein-btn serein-btn--sm serein-btn--quiet"
                    onClick={() => onCancel(item.id)}
                  >
                    {t("upload.cancel")}
                  </button>
                ) : null}
                {item.phase === "failed" || item.phase === "cancelled" || item.phase === "blocked" ? (
                  <button
                    type="button"
                    className="serein-btn serein-btn--sm serein-btn--outline"
                    onClick={() => onRetry(item.id)}
                  >
                    {t("upload.retry")}
                  </button>
                ) : null}
                {isFinished(item.phase) ? (
                  <button
                    type="button"
                    className="serein-btn serein-btn--sm serein-btn--quiet"
                    aria-label={t("upload.dismiss", { name: item.name })}
                    title={t("upload.dismiss", { name: item.name })}
                    onClick={() => onRemove(item.id)}
                  >
                    <Icon name="close" size={12} />
                  </button>
                ) : null}
              </span>
            </li>
          );
        })}
      </ul>
    </section>
  );
}
