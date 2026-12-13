import { render } from "@testing-library/react";
import { beforeAll } from "vitest";
import { createMemoryRouter } from "react-router";
import { InMemorySessionGateway, SessionStore, type Principal, type SessionGateway } from "@/entities/session";
import { createApiClient, type ApiClient } from "@/shared/api";
import type { Capability, Role } from "@/shared/config";
import type { PreferenceStorage } from "@/shared/storage";
import { AppRoot } from "../App";
import { PreferencesStore } from "../model/PreferencesStore";
import { PAGE_LOADERS } from "../routing/pageLoaders";
import { buildRoutes } from "../routing/routes";

/**
 * Generous on purpose: this hook only pays the first `import()` of every page
 * module, which vitest transforms on demand: 0.5-0.6 s idle, 1.2-1.3 s with
 * every core busy (measured), more on a slower machine.
 */
const PRELOAD_TIMEOUT_MS = 60_000;

/**
 * The app loads its pages lazily (routing/pageLoaders.ts). The first import of
 * a page in a test worker is a module transform, not rendering: under CPU load
 * it outlasted the 1 s of findBy/waitFor, so the first render's findBy failed
 * at random. Every file that renders the app loads all pages once before its
 * first test, so the timed assertions measure rendering only.
 */
beforeAll(async () => {
  // allSettled: a test may replace a loader with a failing one on purpose (routes.dom.test.tsx).
  await Promise.allSettled(Object.values(PAGE_LOADERS).map((load) => load()));
}, PRELOAD_TIMEOUT_MS);

/** Test-only: the whole app on a memory router, with a given principal or gateway. */

const MEMBER: Capability[] = ["records.read_shared", "records.read_own_private", "records.write", "records.share_own",
  "machines.read_own", "machines.manage_own", "exchange.export_own", "datasets.own"];
const ADMIN: Capability[] = [...MEMBER, "records.read_others_private", "users.manage", "projects.manage",
  "connectors.run", "audit.read", "settings.read"];
const SUPERADMIN: Capability[] = [...ADMIN, "admins.manage", "settings.manage", "datasets.run", "userdata.delete",
  "exchange.export", "exchange.import"];
const BY_ROLE: Record<Role, Capability[]> = {
  viewer: ["records.read_shared", "machines.read_own", "machines.manage_own"],
  member: MEMBER,
  admin: ADMIN,
  superadmin: SUPERADMIN,
};

export function principalFor(role: Role): Principal {
  const name = role === "member" ? "alice" : "bob";
  return { id: `u-${role}`, login: name, displayName: name, role, capabilities: BY_ROLE[role] };
}

export function memoryStorage(): PreferenceStorage & { map: Map<string, string> } {
  const map = new Map<string, string>();
  return { map, getItem: (key) => map.get(key) ?? null, setItem: (key, value) => void map.set(key, value) };
}

/** Pages under test get their data from doubles; a real request is a test bug. */
const noNetwork = (request: Request): Promise<Response> => Promise.reject(new Error(`unexpected request ${request.url}`));

export interface RenderAppOptions {
  path?: string;
  role?: Role | null;
  gateway?: SessionGateway;
  /** The client pages get (default: one that refuses every request). */
  api?: ApiClient;
  /** Language and theme (default: en, memory storage, the real dictionaries). */
  preferences?: PreferencesStore;
}

export function renderApp({ path = "/", role = "member", gateway, api, preferences: given }: RenderAppOptions = {}) {
  const session = new SessionStore(gateway ?? new InMemorySessionGateway(role ? principalFor(role) : null));
  void session.bootstrap();
  const preferences = given ?? new PreferencesStore(memoryStorage(), document.documentElement, "en");
  const router = createMemoryRouter(buildRoutes(), { initialEntries: [path] });
  const view = render(<AppRoot services={{ session, preferences, api: api ?? createApiClient({ baseUrl: "http://console.example.test", fetch: noNetwork }), devStub: false }} router={router} />);
  return { ...view, router, session, preferences };
}
