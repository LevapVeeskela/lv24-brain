// A small client of the brain-server HTTP API: bearer tokens only (token
// mode, never the console cookie). Errors carry the status and the API's
// error code, never a request header.

export class ApiError extends Error {
  /**
   * @param {string} method
   * @param {string} path
   * @param {number} status
   * @param {string} code
   * @param {string} message
   */
  constructor(method, path, status, code, message) {
    super(`${method} ${path.split("?")[0]} -> ${status} ${code}: ${message}`);
    this.status = status;
    this.code = code;
  }
}

/**
 * @typedef {object} RequestOptions
 * @property {string} [token]
 * @property {unknown} [body] JSON body
 * @property {Record<string, string>} [headers]
 * @property {boolean} [raw] return the bytes instead of JSON
 * @property {number[]} [accept] statuses that are not errors (default 2xx)
 */

/**
 * @param {string} baseUrl
 * @param {typeof fetch} fetchImpl
 */
export function createApi(baseUrl, fetchImpl) {
  /**
   * @param {string} method
   * @param {string} path
   * @param {RequestOptions} [options]
   * @returns {Promise<{status: number, data: any, headers: Headers, bytes?: Uint8Array}>}
   */
  async function request(method, path, options = {}) {
    /** @type {Record<string, string>} */
    const headers = { Accept: "application/json", ...options.headers };
    if (options.token) headers.Authorization = `Bearer ${options.token}`;
    let body;
    if (options.body !== undefined) {
      headers["Content-Type"] = "application/json";
      body = JSON.stringify(options.body);
    }
    const response = await fetchImpl(`${baseUrl}${path}`, { method, headers, body });
    if (options.raw && response.ok) {
      return { status: response.status, data: undefined, headers: response.headers, bytes: new Uint8Array(await response.arrayBuffer()) };
    }
    const text = await response.text();
    let data;
    try {
      data = text ? JSON.parse(text) : undefined;
    } catch {
      data = undefined;
    }
    const accepted = options.accept ?? [];
    if (!response.ok && !accepted.includes(response.status)) {
      const code = data?.error?.code ?? "error";
      const message = data?.error?.message ?? text.slice(0, 200);
      throw new ApiError(method, path, response.status, code, message);
    }
    return { status: response.status, data, headers: response.headers };
  }

  /**
   * Every item of a paged list (offset paging, limit 200).
   * @param {string} path
   * @param {string} token
   * @param {number} [max]
   * @returns {Promise<any[]>}
   */
  async function list(path, token, max = 20000) {
    const separator = path.includes("?") ? "&" : "?";
    /** @type {any[]} */
    const all = [];
    let previousFirst;
    for (let offset = 0; offset < max; ) {
      const { data } = await request("GET", `${path}${separator}limit=200&offset=${offset}`, { token });
      const items = itemsOf(data);
      // A list that ignores offset would repeat its first page forever.
      const first = JSON.stringify(items[0] ?? null);
      if (offset > 0 && first === previousFirst) break;
      previousFirst = first;
      all.push(...items);
      if (items.length < 200 || data?.hasMore === false) break;
      offset += items.length;
    }
    return all;
  }

  return { request, list, baseUrl };
}

/**
 * The items of a list answer, whatever its envelope.
 * @param {any} data
 * @returns {any[]}
 */
export function itemsOf(data) {
  if (Array.isArray(data)) return data;
  if (data && typeof data === "object") {
    for (const key of ["items", "records", "results", "data", "users", "machines", "tokens", "projects"]) {
      if (Array.isArray(data[key])) return data[key];
    }
  }
  return [];
}

/**
 * Signs in with a password; waits out a 429 (the stand's --login-rate-limit)
 * by the server's Retry-After, up to two minutes in all.
 * @param {ReturnType<typeof createApi>} api
 * @param {string} login
 * @param {string} password
 * @param {(ms: number) => Promise<void>} sleep
 * @returns {Promise<{accessToken: string, user: {id: string}}>}
 */
export async function signIn(api, login, password, sleep) {
  const deadline = Date.now() + 120_000;
  for (;;) {
    const response = await api.request("POST", "/v1/auth/login", { body: { login, password }, accept: [429] });
    if (response.status !== 429) return response.data;
    const wait = Math.min(60, Math.max(1, Number(response.headers.get("Retry-After")) || 5)) * 1000;
    if (Date.now() + wait > deadline) throw new ApiError("POST", "/v1/auth/login", 429, "rate_limited", "sign-in rate limit; try again later");
    await sleep(wait);
  }
}
