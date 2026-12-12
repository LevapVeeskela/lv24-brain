import { createElement } from "react";
import { describe, expect, it } from "vitest";
import type { RouteObject } from "react-router";
import { InMemorySessionGateway, SessionProvider, SessionStore } from "@/entities/session";
import { ROUTES } from "@/shared/config";
import { renderStatic } from "@/shared/lib/testing";
import { PAGE_LOADERS } from "./pageLoaders";
import { buildRoutes } from "./routes";

function flatten(routes: RouteObject[]): RouteObject[] {
  return routes.flatMap((route) => [route, ...flatten(route.children ?? [])]);
}

describe("router", () => {
  it("registers every route of the table, lazily, with its handle", () => {
    const routes = flatten(buildRoutes()).filter((route) => route.path !== undefined);
    expect(routes.map((route) => route.path).sort()).toEqual(ROUTES.map((def) => def.path).sort());
    for (const route of routes) {
      expect(typeof route.lazy, route.path).toBe("function");
      expect(route.Component, route.path).toBeUndefined();
      expect(route.handle).toMatchObject({ routeId: expect.any(String) });
    }
  });

  it("keeps sign-in outside the signed-in layout", () => {
    const [publicLayout, layout] = buildRoutes();
    expect(publicLayout?.children?.map((child) => child.path)).toEqual(["/login"]);
    expect(layout?.children?.some((child) => child.path === "/login")).toBe(false);
  });

  it.each(ROUTES.map((def) => [def.id, def.testId] as const))("%s loads a page that renders %s", async (id, testId) => {
    const Component = await PAGE_LOADERS[id]();
    const session = new SessionStore(new InMemorySessionGateway(null));
    session.setPrincipal(null);
    expect(renderStatic(createElement(SessionProvider, { session }, createElement(Component)))).toContain(`data-testid="${testId}"`);
  });
});
