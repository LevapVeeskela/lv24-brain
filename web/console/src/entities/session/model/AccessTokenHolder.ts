/**
 * The access token, in memory only. ECMAScript private fields: not
 * enumerable, not reachable by reflection, not serialised by JSON or by
 * devtools' object views; never on `window`, never in a MobX observable,
 * never in web storage, never logged. A reload gets a new token through the
 * refresh cookie.
 */
export class AccessTokenHolder {
  #value: string | null = null;
  /** Local clock (ms) when the token expires. */
  #expiresAt = 0;

  read(): string | null {
    return this.#value;
  }

  expiresAt(): number | null {
    return this.#value === null ? null : this.#expiresAt;
  }

  set(value: string, expiresAt: number): void {
    this.#value = value;
    this.#expiresAt = expiresAt;
  }

  clear(): void {
    this.#value = null;
    this.#expiresAt = 0;
  }

  toJSON(): string {
    return "[AccessTokenHolder]";
  }
}
