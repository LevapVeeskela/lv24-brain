import type { Middleware } from "openapi-fetch";
import type { ClientFetch } from "./client";
import { SessionChangingError, SessionRetryError } from "./errors";

/** The header the server requires on cookie requests (S5 §4.1). */
export const CONSOLE_HEADER = "X-Brain-Console";
/** Largest request body kept for one replay after a 401, whatever its type. */
export const MAX_REPLAY_BYTES = 1024 * 1024;

/** The three calls that carry the console header: they use or set the refresh cookie. */
const CONSOLE_PATHS: ReadonlySet<string> = new Set(["/v1/auth/login", "/v1/auth/refresh", "/v1/auth/logout"]);
/**
 * The session layer's own calls: never refreshed for, never held back while
 * the session changes (they are how it changes). A 401 there is an answer.
 */
const SESSION_PATHS: ReadonlySet<string> = new Set([...CONSOLE_PATHS, "/v1/auth/methods"]);

/**
 * What the refresh achieved: a new token for the same session (`renewed`),
 * no session any more (`ended`), or a result the waiting call must not use
 * (`abandoned`: the user signed out meanwhile, or the cookie now belongs to
 * another user).
 */
export type RefreshOutcome = "renewed" | "ended" | "abandoned";

/**
 * What the middleware needs from the session layer, which owns the access
 * token. The token is read per request and never stored here.
 */
export interface AuthBridge {
  /** The access token held in memory, or `null`. */
  accessToken(): string | null;
  /**
   * The session generation: changes when the session is replaced or ended
   * (sign-out, another user, refused refresh), not on an ordinary renewal.
   * A request is sent and retried only within the generation it was made in.
   */
  generation(): number;
  /** Another user's session is being taken over: no API request may go out. */
  switching(): boolean;
  /**
   * A session that had a user was ended (sign-out in this tab or another, a
   * refused refresh) and no new session has started since: the pages still
   * mounted for it may not send anything more. False before the first
   * sign-in, so nothing changes for a tab that was never signed in.
   */
  ended(): boolean;
  /** One refresh, shared and serialised by the session layer; rejects when the server could not answer. */
  refresh(): Promise<RefreshOutcome>;
  /** The session cannot be renewed: become anonymous (the app shows the sign-in page). */
  sessionLost(): void;
}

interface Pending {
  token: string | null;
  generation: number;
  replay: Request | null;
}

/** The generation each guarded request was made in; read by the send guard. */
const madeIn = new WeakMap<Request, number>();

/** Reads at most `limit` bytes of a body; `null` when it is longer. */
async function boundedBytes(body: ReadableStream<Uint8Array>, limit: number): Promise<Uint8Array<ArrayBuffer> | null> {
  const reader = body.getReader();
  const chunks: Uint8Array[] = [];
  let size = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.byteLength;
    if (size > limit) {
      // Not awaited: a cancelled clone settles only once the original body is read too.
      reader.cancel().catch(() => undefined);
      return null;
    }
    chunks.push(value);
  }
  const bytes = new Uint8Array(new ArrayBuffer(size));
  let offset = 0;
  for (const chunk of chunks) {
    bytes.set(chunk, offset);
    offset += chunk.byteLength;
  }
  return bytes;
}

/**
 * A copy of `request` that can be sent once more, or `null`. One rule for
 * every body type: no body, or a body of at most `limit` bytes (JSON, text,
 * form data, Blob alike). A larger, consumed or locked body is not copied.
 *
 * Two clones: one is read to measure the body (bounded), the other stays
 * unread and is the replay. `clone()` is the one way the Fetch standard
 * defines to duplicate a request: it keeps every property (method, headers,
 * signal, credentials, mode, cache, redirect, referrer, integrity, keepalive)
 * and never disturbs the original. The original must never be passed to the
 * `Request` constructor: Chromium then marks it used even when `init.body`
 * replaces the body, and the client's `fetch(request)` fails before the
 * request leaves ("Cannot construct a Request with a Request object that has
 * already been used").
 */
export async function replayableCopy(request: Request, limit = MAX_REPLAY_BYTES): Promise<Request | null> {
  if (request.bodyUsed) return null;
  let probe: Request;
  let replay: Request;
  try {
    probe = request.clone();
    replay = request.clone();
  } catch {
    return null;
  }
  if (probe.body === null) return replay;
  if (await boundedBytes(probe.body, limit)) return replay;
  // Too large: release the unread copy's buffered data (not awaited, like the probe's cancel).
  replay.body?.cancel().catch(() => undefined);
  return null;
}

function withToken(request: Request, token: string): Request {
  request.headers.set("Authorization", `Bearer ${token}`);
  return request;
}

/** Only our own API: same origin and under `/v1/`. Anything else goes out bare. */
function isOwnApi(request: Request, origin: string): boolean {
  const url = new URL(request.url);
  return url.origin === origin && url.pathname.startsWith("/v1/");
}

/**
 * The last check before a request leaves: one made for an older session, or
 * any while the session changes hands, is refused here and never sent. Wraps
 * the client's fetch, so it covers retries too.
 */
export function sendGuard(bridge: AuthBridge, next: ClientFetch): ClientFetch {
  return (request) => {
    const generation = madeIn.get(request);
    if (generation !== undefined && (bridge.switching() || generation !== bridge.generation())) {
      return Promise.reject(new SessionChangingError());
    }
    return next(request);
  };
}

/**
 * openapi-fetch middleware for the console's own API (`origin` + `/v1/`): the
 * bearer token on every call, the console header on the three cookie calls,
 * and on a 401 one refresh followed by one retry of the original request, in
 * the same session generation only. A retry goes straight to fetch, past
 * this middleware, so it can never loop.
 *
 * A request is tied to the generation it was made in: while the session
 * changes hands, or once it has, it is refused before it is sent
 * (SessionChangingError). So is a page call made after a signed-in session
 * ended and before the next one starts (`ended()`): a page still mounted
 * during sign-out sends nothing without a token. The session layer's own
 * calls are never refused this way. A 401 that cannot be renewed for this request
 * (its body cannot be sent twice, or the session changed meanwhile) rejects
 * with SessionRetryError: the page shows "try again", never a sign-in error.
 */
export function authMiddleware(bridge: AuthBridge, origin: string): Middleware {
  const pending = new Map<string, Pending>();
  return {
    async onRequest({ request, schemaPath, id }) {
      if (!isOwnApi(request, origin)) return undefined;
      if (CONSOLE_PATHS.has(schemaPath)) request.headers.set(CONSOLE_HEADER, "1");
      const readPrincipal = schemaPath === "/v1/auth/me";
      // The session gateway supplies the provisional bearer when taking over
      // a new session. The account page uses the usual guarded bearer.
      if (SESSION_PATHS.has(schemaPath) || (readPrincipal && request.headers.has("Authorization"))) {
        const token = bridge.accessToken();
        if (token && !request.headers.has("Authorization")) withToken(request, token);
        return request;
      }
      if (bridge.switching() || bridge.ended()) throw new SessionChangingError();
      const generation = bridge.generation();
      const token = bridge.accessToken();
      if (token) withToken(request, token);
      madeIn.set(request, generation);
      // A /me 401 is still an answer for both callers; do not renew for it.
      if (readPrincipal) return request;
      pending.set(id, { token, generation, replay: await replayableCopy(request) });
      return request;
    },
    async onResponse({ response, id, options }) {
      const sent = pending.get(id);
      pending.delete(id);
      if (!sent || response.status !== 401) return undefined;
      const outcome = await renewAfter(bridge, sent);
      // The session ended: the app leaves the page; the 401 goes back as it came.
      if (outcome === "ended") return undefined;
      const token = bridge.accessToken();
      if (outcome !== "renewed" || !sent.replay || !token || bridge.generation() !== sent.generation) {
        throw new SessionRetryError();
      }
      if (sent.replay.signal.aborted) throw sent.replay.signal.reason;
      madeIn.set(sent.replay, sent.generation);
      const retried = await options.fetch(withToken(sent.replay, token));
      if (retried.status === 401) bridge.sessionLost();
      return retried;
    },
    onError({ id }) {
      pending.delete(id);
      return undefined;
    },
  };
}

/**
 * After a 401: a call from an older generation is not renewed for; when
 * another call already renewed the token, use it; otherwise refresh once.
 */
async function renewAfter(bridge: AuthBridge, sent: Pending): Promise<RefreshOutcome> {
  if (bridge.generation() !== sent.generation) return "abandoned";
  const now = bridge.accessToken();
  if (now && now !== sent.token) return "renewed";
  const outcome = await bridge.refresh();
  if (outcome === "ended") bridge.sessionLost();
  return outcome;
}
