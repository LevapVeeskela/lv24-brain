import { isRecordKind } from "../api/parse";
import { normalizeReason } from "@/shared/ui";
import type { RecordKind } from "../model/types";

/** The header that carries an access reason: UTF-8 percent-encoded, because header values must be Latin-1. */
export const ACCESS_REASON_HEADER = "X-Access-Reason-Encoded";

/**
 * Headers for a read that carries an access reason (an admin reading another
 * user's private data with access.require_reason on). The reason is
 * normalised as the server accepts it (`normalizeReason`: one line, no
 * control or format characters but ZWNJ/ZWJ, at most 200 code points) and
 * sent as `encodeURIComponent` in X-Access-Reason-Encoded only, so a
 * Cyrillic, Chinese or emoji reason does not throw in fetch. Empty: no header.
 */
export function accessReasonHeaders(reason: string | undefined): Record<string, string> {
  const normalized = normalizeReason(reason ?? "");
  return normalized ? { [ACCESS_REASON_HEADER]: encodeURIComponent(normalized) } : {};
}

/** The longest id or project id taken from a URL. */
export const MAX_SEGMENT_LENGTH = 256;

/**
 * A path segment or query value usable as a record id or project id: not
 * empty, at most MAX_SEGMENT_LENGTH characters, not `.`/`..` (also when
 * percent-encoded), no slash, backslash or control character.
 * Checked before any request is made from a URL value.
 */
export function isSafeSegment(value: string | null | undefined): value is string {
  if (!value || value.length > MAX_SEGMENT_LENGTH) return false;
  let decoded = value;
  for (let round = 0; round < 3 && /%[0-9a-f]{2}/i.test(decoded); round += 1) {
    try {
      decoded = decodeURIComponent(decoded);
    } catch {
      return false;
    }
  }
  const trimmed = decoded.trim();
  return trimmed !== "" && trimmed !== "." && trimmed !== ".." && !/[/\\]/.test(decoded) && !/[\u0000-\u001f]/.test(decoded);
}

/** A record address from route params, or null when the kind is unknown or the id unsafe (the not-found state). */
export function toRecordRef(kind: string | undefined, id: string | undefined): { kind: RecordKind; id: string } | null {
  return isRecordKind(kind) && isSafeSegment(id) ? { kind, id } : null;
}
