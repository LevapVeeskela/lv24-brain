import { MAX_PROPOSAL_REASON_BYTES } from "../model/types";

/** C0 and C1 control characters (Go unicode.IsControl) and every kind of whitespace, line breaks included. */
const BREAKS = /[\s\u0000-\u001f\u007f-\u009f]+/gu;

/**
 * A dismissal reason as the server stores it: one line (the stored label
 * refuses control characters, so a line break or tab becomes one space),
 * runs of whitespace collapsed, trimmed.
 */
export function normalizeDismissReason(text: string): string {
  return text.replace(BREAKS, " ").trim();
}

/** Bytes of UTF-8 of the reason as it is sent: the unit the server counts. */
export const reasonBytes = (text: string): number => new TextEncoder().encode(normalizeDismissReason(text)).length;

export const reasonFits = (text: string): boolean => reasonBytes(text) <= MAX_PROPOSAL_REASON_BYTES;
