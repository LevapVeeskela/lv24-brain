/**
 * URL guards for anything that came from data (record bodies, `return_to`).
 * One place for both checks so the markdown renderer and the sign-in redirect
 * agree on what is in-app and what is external.
 */

const CONTROL = /[\u0000-\u001f\u007f]/;
/** Longest accepted URL, in UTF-8 bytes (the server's maxReturnToLength). */
const MAX_URL_BYTES = 2048;
const EXTERNAL_SCHEMES = new Set(["http:", "https:", "mailto:"]);
const ENCODED_SEPARATORS = ["%2e", "%2f", "%5c"];
/** Origin used when there is no window (tests, SSR); never matches a real origin. */
const NO_WINDOW_ORIGIN = "http://console.invalid";
const encoder = new TextEncoder();

function currentOrigin(): string {
  return typeof window !== "undefined" && window.location?.origin ? window.location.origin : NO_WINDOW_ORIGIN;
}

function plausible(raw: string): boolean {
  return raw.length > 0 && encoder.encode(raw).length <= MAX_URL_BYTES && !raw.includes("\\") && !CONTROL.test(raw);
}

/** Whether a decoded path is already in its cleaned form (no empty, `.` or `..` segment, no trailing slash). */
function cleanPath(path: string): boolean {
  if (path === "/") return true;
  if (!path.startsWith("/") || path.endsWith("/")) return false;
  return path.slice(1).split("/").every((segment) => segment !== "" && segment !== "." && segment !== "..");
}

/** A validated in-app path: the input as given, and its decoded path part. */
interface InAppPath { value: string; decodedPath: string }

/**
 * One rule for every in-app path, the same as the server's return_to check
 * (auth_cookie.go validReturnTo): starts with exactly one `/`; no backslash or
 * control character (raw or decoded); the raw path part (before `?`/`#`)
 * hides no dot, slash or backslash behind percent-encoding and decodes
 * cleanly; the decoded path is already clean.
 */
function parseInAppPath(raw: string, origin: string): InAppPath | null {
  if (!plausible(raw) || !raw.startsWith("/") || raw.startsWith("//")) return null;
  const rawPath = raw.split(/[?#]/, 1)[0] ?? "";
  const lower = rawPath.toLowerCase();
  if (ENCODED_SEPARATORS.some((encoded) => lower.includes(encoded))) return null;
  let decodedPath: string;
  try {
    decodedPath = decodeURIComponent(rawPath);
  } catch {
    return null;
  }
  if (decodedPath.includes("\\") || CONTROL.test(decodedPath) || !cleanPath(decodedPath)) return null;
  // Defence in depth: what is returned must stay a same-origin path.
  if (!raw.startsWith("/") || /^[\\/]{2}/.test(raw)) return null;
  try {
    const base = new URL(origin);
    if (new URL(raw, base).origin !== base.origin) return null;
  } catch {
    return null;
  }
  return { value: raw, decodedPath };
}

/**
 * An in-app path (`/sessions?x#y`), or `null` (see `parseInAppPath` for the
 * rule). Returns the validated input itself, never a re-serialized form.
 */
export function safeInternalPath(raw: string, origin: string = currentOrigin()): string | null {
  return parseInAppPath(raw, origin)?.value ?? null;
}

/**
 * An absolute external link, or `null`: http(s) spelled with `//` and without
 * userinfo, or `mailto:` reduced to the address (no cc, bcc, subject or body
 * prefill). Schemes are compared case-insensitively.
 */
export function safeExternalHref(raw: string): string | null {
  const value = raw.trim();
  if (!plausible(value)) return null;
  if (/^https?:/i.test(value) && !/^https?:\/\/[^/]/i.test(value)) return null;
  let url: URL;
  try {
    url = new URL(value);
  } catch {
    return null;
  }
  if (!EXTERNAL_SCHEMES.has(url.protocol)) return null;
  if (url.protocol === "mailto:") return mailtoAddress(url.pathname);
  if (url.username !== "" || url.password !== "") return null;
  return url.href;
}

function mailtoAddress(encoded: string): string | null {
  if (/%0[ad]/i.test(encoded)) return null;
  let address: string;
  try {
    address = decodeURIComponent(encoded);
  } catch {
    return null;
  }
  if (!/^[^\s@,;<>()]+@[^\s@,;<>()]+$/.test(address)) return null;
  return `mailto:${encoded}`;
}

/** Query parameter of the sign-in page that names where to go after sign-in. */
export const RETURN_TO_PARAM = "return_to";

/**
 * Paths the console never serves, mirrored from the server
 * (internal/adapters/webconsole/reserved.go): exact names (ignoring case and
 * one trailing slash) and prefixes. Plus the console's own sign-in page.
 */
const RESERVED_EXACT = [
  "/v1", "/api", "/.well-known", "/health", "/ready", "/version",
  "/healthz", "/readyz", "/livez", "/metrics", "/status", "/ping", "/assets", "/login",
];
const RESERVED_PREFIXES = ["/v1/", "/api/", "/.well-known/", "/health/", "/ready/", "/version/", "/openapi", "/assets/", "/login/"];
function reservedPath(path: string): boolean {
  const lower = path.toLowerCase();
  const trimmed = lower.length > 1 && lower.endsWith("/") ? lower.slice(0, -1) : lower;
  return RESERVED_EXACT.includes(trimmed) || RESERVED_PREFIXES.some((prefix) => lower.startsWith(prefix));
}

/**
 * A validated in-app destination for `return_to`, or `null`: the in-app path
 * rule (`parseInAppPath`, the server's validReturnTo) and a DECODED path that
 * is not reserved (API, probes, build assets) or the sign-in page
 * (`/%761/x` is `/v1/x`). The home page is `null` too: it is the default.
 */
export function safeReturnTo(raw: string | null | undefined, origin: string = currentOrigin()): string | null {
  if (!raw) return null;
  const parsed = parseInAppPath(raw, origin);
  if (!parsed || parsed.decodedPath === "/" || reservedPath(parsed.decodedPath)) return null;
  return parsed.value;
}

/** The sign-in URL that comes back to `path` (path + search + hash) afterwards. */
export function loginPathFor(loginPath: string, path: string, origin?: string): string {
  const target = safeReturnTo(path, origin);
  return target ? `${loginPath}?${new URLSearchParams({ [RETURN_TO_PARAM]: target }).toString()}` : loginPath;
}
