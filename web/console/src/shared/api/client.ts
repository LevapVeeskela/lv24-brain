import createClient, { type Client } from "openapi-fetch";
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

/**
 * Typed client over the server's openapi.json. Placeholder for WP2: it sets
 * no Authorization header yet. The access token will live in memory inside
 * the session layer and be attached per request; never in web storage.
 */
export function createApiClient(options: ApiClientOptions = {}): ApiClient {
  return createClient<paths>({
    baseUrl: options.baseUrl ?? "",
    fetch: networkAwareFetch(options.fetch),
    credentials: "same-origin",
  });
}
