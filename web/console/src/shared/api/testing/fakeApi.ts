import { createApiClient, type ApiClient } from "../client";

/**
 * Test-only fake of the server for every layer (entities and widgets cannot use
 * entities/record/testing, which is another slice).
 */

/** Test-only: a request the fake server saw. */
export interface SeenRequest {
  method: string;
  path: string;
  query: URLSearchParams;
  headers: Headers;
  body: unknown;
  signal: AbortSignal;
}

/** A JSON body parsed; any other body (a zip upload) kept as its text. */
function parseBody(text: string): unknown {
  try {
    return JSON.parse(text) as unknown;
  } catch {
    return text;
  }
}

export type FakeHandler = (request: SeenRequest) => Response | Promise<Response> | undefined;

export function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

export function apiError(status: number, code: string, message = code): Response {
  return json(status, { error: { code, message } });
}

/**
 * Test-only: an ApiClient whose fetch answers from `handler` (by method and
 * path); an unhandled request fails the call with a 599 so a test sees it.
 * `requests` keeps every request in order.
 */
export function fakeApi(handler: FakeHandler): { api: ApiClient; requests: SeenRequest[] } {
  const requests: SeenRequest[] = [];
  const fetch = async (input: Request): Promise<Response> => {
    const url = new URL(input.url);
    const text = input.method === "GET" ? "" : await input.text();
    const seen: SeenRequest = {
      method: input.method, path: url.pathname, query: url.searchParams, headers: input.headers,
      body: text ? parseBody(text) : undefined, signal: input.signal,
    };
    requests.push(seen);
    if (input.signal.aborted) throw new DOMException("aborted", "AbortError");
    // Like fetch: an answer still pending when the signal aborts rejects with AbortError.
    const answer = await new Promise<Response | undefined>((resolve, reject) => {
      const abort = () => reject(new DOMException("aborted", "AbortError"));
      input.signal.addEventListener("abort", abort, { once: true });
      Promise.resolve(handler(seen)).then(resolve, reject).finally(() => input.signal.removeEventListener("abort", abort));
    });
    return answer ?? apiError(599, "unhandled", `${seen.method} ${seen.path}`);
  };
  return { api: createApiClient({ baseUrl: "http://console.example.test", fetch }), requests };
}
