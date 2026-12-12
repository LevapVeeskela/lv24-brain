/**
 * CSV (RFC 4180, CRLF) for spreadsheets. A cell that a spreadsheet would read
 * as a formula (`=`, `+`, `-`, `@` or their full-width forms, also after
 * leading spaces, no-break or zero-width spaces; a tab or carriage return at
 * the start) is prefixed with an apostrophe, so it stays text (CSV injection, OWASP).
 * Every cell is quoted, so separators, quotes and line breaks inside stay in
 * their cell.
 */

/** A tab or carriage return first, or a formula sign (ASCII or full-width) after any leading spaces. */
const CONTROL_START = /^[\t\r]/;
const LEADING_SPACE = /^[\s\u200B-\u200D\u2060]+/u;
const FORMULA_SIGN = /^[=+\-@\uFF1D\uFF0B\uFF0D\uFF20]/u;

export function needsFormulaGuard(value: string): boolean {
  return CONTROL_START.test(value) || FORMULA_SIGN.test(value.replace(LEADING_SPACE, ""));
}

export function csvCell(value: string): string {
  const text = needsFormulaGuard(value) ? `'${value}` : value;
  return `"${text.replace(/"/g, '""')}"`;
}

export function csvLine(cells: readonly string[]): string {
  return cells.map(csvCell).join(",");
}

/** A whole document with a byte-order mark, so spreadsheets read it as UTF-8. */
export function csvDocument(header: readonly string[], rows: readonly (readonly string[])[]): string {
  return `﻿${[header, ...rows].map(csvLine).join("\r\n")}\r\n`;
}
