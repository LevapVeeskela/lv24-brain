/**
 * Small readers for JSON answers parsed at the boundary (entities' parse.ts).
 * They never throw on a missing or mistyped field: the parser decides which
 * fields are required and throws its own error for those.
 */
export type Fields = Record<string, unknown>;

/** An answer that is not the object the console expects. */
export class InvalidAnswerError extends Error {
  constructor(what: string) {
    super(`the server sent an invalid ${what}`);
    this.name = "InvalidAnswerError";
  }
}

/** The value as a plain object, or the error `invalid()` makes. */
export function fieldsOf(value: unknown, invalid: () => Error): Fields {
  if (value === null || typeof value !== "object" || Array.isArray(value)) throw invalid();
  return value as Fields;
}

export const textOf = (value: unknown): string => (typeof value === "string" ? value : "");
export const numberOf = (value: unknown): number => (typeof value === "number" && Number.isFinite(value) ? value : 0);
export const boolOf = (value: unknown): boolean => value === true;
export const textsOf = (value: unknown): string[] =>
  Array.isArray(value) ? value.filter((item): item is string => typeof item === "string") : [];
/** An RFC 3339 time; Go zero times (`0001-01-01…`) mean "unset" and read as "". */
export const timeOf = (value: unknown): string => {
  const raw = textOf(value);
  return raw.startsWith("0001-") ? "" : raw;
};

/** `{items: [...]}` of a list answer; a missing or null `items` is an empty list. */
export function itemsOf(value: unknown, invalid: () => Error): unknown[] {
  const raw = fieldsOf(value, invalid);
  if (raw.items === undefined || raw.items === null) return [];
  if (!Array.isArray(raw.items)) throw invalid();
  return raw.items;
}

/**
 * The fields of a generated schema object, each still unchecked: read them
 * with the readers above. A field renamed or removed in openapi.json then
 * fails typecheck where it is read.
 */
export type Unchecked<T> = { readonly [K in keyof T]-?: unknown };

/** `total` of a paged list answer: a non-negative integer, else the error `invalid()` makes. */
export function totalOf(value: unknown, invalid: () => Error): number {
  const total = fieldsOf(value, invalid).total;
  if (typeof total !== "number" || !Number.isInteger(total) || total < 0) throw invalid();
  return total;
}
