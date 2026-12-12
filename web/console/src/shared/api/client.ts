import createClient, { type Client } from "openapi-fetch";
import { authMiddleware, sendGuard, type AuthBridge } from "./authMiddleware";
import { NetworkError } from "./errors";
import type { paths } from "./generated/schema";

export type ApiClient = Client<paths>;
/** The fetch shape openapi-fetch calls. */
export type ClientFetch = (input: Request) => Promise<Response>;

export interface ApiClientOptions {
  /** Same origin by construction: the console and the API share one server. */
  baseUrl?: string;
  /** Injectable for tests; defaults to the global `fetch`. */
  fetch?: ClientFetch;
  /** The session layer: bearer token, console header, refresh and one retry on 401. */
  auth?: AuthBridge;
}

function isAbort(error: unknown): boolean {
  return error instanceof DOMException && error.name === "AbortError";
}

/**
 * Wraps fetch so that a request without an HTTP answer rejects with
 * NetworkError; an abort stays an AbortError (the caller cancelled it).
 */
export function networkAwareFetch(base: ClientFetch = (input) => globalThis.fetch(input)): ClientFetch {
  return async (input) => {
    try {
      return await base(input);
    } catch (error) {
      if (isAbort(error)) throw error;
      throw new NetworkError(error instanceof Error ? error.message : "network error", { cause: error });
    }
  };
}

/** The origin whose `/v1/` calls get the token: the base URL's, else the page's. */
function ownOrigin(baseUrl: string | undefined): string {
  if (baseUrl) return new URL(baseUrl).origin;
  return typeof location !== "undefined" && location.origin ? location.origin : "http://console.invalid";
}

/**
 * Typed client over the server's openapi.json. With `auth` it attaches the
 * in-memory access token (held by the session layer, never in web storage)
 * and renews it once on a 401. The default fetch mode and
 * `credentials: "same-origin"` send the browser's real Origin and carry the
 * refresh cookie; `mode: "same-origin"` would send `Origin: null` under
 * `Referrer-Policy: no-referrer` and the server would refuse it.
 */
export function createApiClient(options: ApiClientOptions = {}): ApiClient {
  const send = networkAwareFetch(options.fetch);
  const client = createClient<paths>({
    baseUrl: options.baseUrl ?? "",
    fetch: options.auth ? sendGuard(options.auth, send) : send,
    credentials: "same-origin",
  });
  if (options.auth) client.use(authMiddleware(options.auth, ownOrigin(options.baseUrl)));
  return client;
}
