// Output scrubbing: nothing the stand prints may carry a password, token,
// DSN or secret. Every line goes through a Scrubber before it reaches stdout
// or stderr, including errors and the tail of a child process's output.

const REDACTED = "[redacted]";

/** Patterns that look secret even when the value is not known to the scrubber. */
const SECRET_PATTERNS = [
  // A DSN or URL with credentials: keep the scheme and host, drop user info.
  [/\b([a-z][a-z0-9+.-]*:\/\/)[^\s/@:]+:[^\s/@]+@/gi, `$1${REDACTED}@`],
  // Bearer and token headers.
  [/\b(Bearer\s+)[A-Za-z0-9._~+/=-]+/g, `$1${REDACTED}`],
  // JWTs.
  [/\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}/g, REDACTED],
  // brain API, machine and refresh tokens (brain_..., brm_..., brr_...).
  [/\bbr[a-z]{0,3}_[A-Za-z0-9_-]{16,}/g, REDACTED],
  // key=value or "key": "value" pairs whose key names a secret.
  [
    /((?:password|passwd|secret|token|dsn|database_url|jwt|apikey|api_key|authorization|cookie)["']?\s*[:=]\s*["']?)[^\s"'&,;]+/gi,
    `$1${REDACTED}`,
  ],
  // Long opaque strings: hex or base64url of 32 characters or more.
  [/\b[A-Fa-f0-9]{32,}\b/g, REDACTED],
  [/\b[A-Za-z0-9_-]{40,}\b/g, REDACTED],
];

export class Scrubber {
  /** @param {Iterable<string>} [secrets] exact values that must never be printed */
  constructor(secrets = []) {
    /** @type {Set<string>} */
    this.secrets = new Set();
    for (const secret of secrets) this.add(secret);
  }

  /** @param {string | undefined | null} secret */
  add(secret) {
    if (typeof secret === "string" && secret.length >= 4) this.secrets.add(secret);
  }

  /**
   * @param {unknown} value
   * @returns {string}
   */
  scrub(value) {
    let text = typeof value === "string" ? value : value instanceof Error ? `${value.message}` : String(value);
    // Longest first, so a secret that contains another is removed whole.
    const known = [...this.secrets].sort((a, b) => b.length - a.length);
    for (const secret of known) {
      text = text.split(secret).join(REDACTED);
      const encoded = encodeURIComponent(secret);
      if (encoded !== secret) text = text.split(encoded).join(REDACTED);
    }
    for (const [pattern, replacement] of SECRET_PATTERNS) {
      text = text.replace(pattern, /** @type {string} */ (replacement));
    }
    return text;
  }
}

/**
 * An output sink that scrubs everything it writes.
 * @param {Scrubber} scrubber
 * @param {{out?: (text: string) => void, err?: (text: string) => void}} [sinks]
 */
export function createOutput(scrubber, sinks = {}) {
  const out = sinks.out ?? ((text) => process.stdout.write(text));
  const err = sinks.err ?? ((text) => process.stderr.write(text));
  return {
    /** @param {unknown[]} parts */
    info: (...parts) => out(`${scrubber.scrub(parts.map(String).join(" "))}\n`),
    /** @param {unknown[]} parts */
    error: (...parts) => err(`${scrubber.scrub(parts.map((part) => (part instanceof Error ? part.message : String(part))).join(" "))}\n`),
    scrubber,
  };
}

export { REDACTED };
