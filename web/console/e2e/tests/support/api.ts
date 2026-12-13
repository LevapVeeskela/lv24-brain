import { standUrl, type Login, passwordOf } from "./env";

/**
 * Node-side API calls for test set-up and for checks the interface must not be
 * able to bypass (a forced settings write). A separate bearer session, not the
 * browser's: the console keeps its access token in memory only.
 */
export class Api {
  private constructor(private readonly token: string, readonly userId: string) {}

  static async as(login: Login, password = passwordOf(login)): Promise<Api> {
    const response = await fetch(`${standUrl()}/v1/auth/login`, {
      method: "POST",
      headers: { "Content-Type": "application/json", Accept: "application/json" },
      body: JSON.stringify({ login, password }),
    });
    if (!response.ok) throw new Error(`sign-in of ${login} through the API failed: ${response.status}`);
    const session = (await response.json()) as { accessToken: string; user: { id: string } };
    return new Api(session.accessToken, session.user.id);
  }

  /** A token the test already holds, e.g. a machine token from an enrolment. */
  static bearer(token: string, userId: string): Api {
    return new Api(token, userId);
  }

  /** Any login, e.g. a user a test created; the caller supplies the password. */
  static async signIn(login: string, password: string): Promise<Api> {
    return Api.as(login as Login, password);
  }

  async call(method: string, path: string, body?: unknown, headers: Record<string, string> = {}): Promise<{ status: number; data: unknown }> {
    const response = await fetch(`${standUrl()}${path}`, {
      method,
      headers: { Accept: "application/json", Authorization: `Bearer ${this.token}`, ...(body === undefined ? {} : { "Content-Type": "application/json" }), ...headers },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const text = await response.text();
    let data: unknown;
    try {
      data = text ? JSON.parse(text) : undefined;
    } catch {
      data = undefined;
    }
    return { status: response.status, data };
  }

  async ok<T = unknown>(method: string, path: string, body?: unknown): Promise<T> {
    const { status, data } = await this.call(method, path, body);
    if (status < 200 || status > 299) throw new Error(`${method} ${path}: ${status} ${JSON.stringify(data)?.slice(0, 200)}`);
    return data as T;
  }

  /** A note in `project`; returns its id. */
  async createNote(project: string, title: string, visibility: "private" | "project" | "org"): Promise<string> {
    const data = await this.ok<{ id: string }>("POST", `/v1/projects/${project}/notes`, { title, body: `Body of ${title}.`, tags: ["e2e"], visibility });
    return data.id;
  }
}
