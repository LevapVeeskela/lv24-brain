import { ApiError, toApiError } from "./errors";

/** The result shape of every openapi-fetch call. */
export interface ClientResult<Data> {
  data?: Data;
  error?: unknown;
  response: Response;
}

/**
 * The data of a successful call that answers with a body, or a thrown
 * ApiError carrying the server's envelope and `Retry-After`. An empty
 * success (204, or no body) is a contract mismatch here and throws too: use
 * `expectNoContent` for calls that answer 204.
 */
export async function expectData<Data>(call: Promise<ClientResult<Data>>): Promise<Data> {
  const { data, error, response } = await call;
  if (!response.ok) throw toApiError(response.status, error, response.headers.get("Retry-After"));
  if (data === undefined) throw new ApiError(response.status, "empty_response", "the server answered without a body");
  return data;
}

/** A call that answers 204 (or any success whose body is not used): resolves, or throws the ApiError. */
export async function expectNoContent(call: Promise<ClientResult<unknown>>): Promise<void> {
  const { error, response } = await call;
  if (!response.ok) throw toApiError(response.status, error, response.headers.get("Retry-After"));
}

/**
 * The parsed JSON of a successful call whose OpenAPI operation declares no
 * response schema (`content?: never`): openapi-fetch still parses the body,
 * but types it as nothing. Returned as `unknown`, so the caller validates it
 * at the boundary (a parse function per resource). Failures throw the ApiError.
 */
export async function expectBody(call: Promise<ClientResult<unknown>>): Promise<unknown> {
  const { data, error, response } = await call;
  if (!response.ok) throw toApiError(response.status, error, response.headers.get("Retry-After"));
  if (data === undefined) throw new ApiError(response.status, "empty_response", "the server answered without a body");
  return data;
}
