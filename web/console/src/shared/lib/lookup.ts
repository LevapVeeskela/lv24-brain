/**
 * The value stored under `key` in a lookup table, or undefined. Only own keys
 * count, so a server value such as `constructor` or `toString` is never read
 * from Object.prototype.
 */
export function ownValue<T>(table: Readonly<Record<string, T>>, key: string): T | undefined {
  return Object.hasOwn(table, key) ? table[key] : undefined;
}
