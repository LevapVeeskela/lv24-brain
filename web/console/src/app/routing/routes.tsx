import type { RouteObject } from "react-router";
import { ROUTES, type RouteDef } from "@/shared/config";
import { AppLayout, type RouteHandle } from "../layout/AppLayout";
import { PublicLayout } from "../layout/PublicLayout";
import { PAGE_LOADERS } from "./pageLoaders";
import { RouteError, RouteLoading } from "./RouteError";

/**
 * A page route. The router resolves `lazy` before it renders the route (no
 * Suspense needed). A chunk that fails to load is turned into a loader that
 * throws the failure: react-router does not render the errorElement of a route
 * whose `lazy` rejected (it renders nothing below the layout), but it does for
 * a loader error. So a failed chunk or a page error lands in this route's own
 * errorElement and the shell and navigation stay. Reload retries the chunk.
 */
function pageRoute(def: RouteDef): RouteObject {
  const handle: RouteHandle = { routeId: def.id };
  const loader = PAGE_LOADERS[def.id];
  return {
    path: def.path,
    handle,
    errorElement: <RouteError />,
    lazy: async () => {
      try {
        return { Component: await loader() };
      } catch (failure) {
        return {
          loader: () => {
            throw failure;
          },
        };
      }
    },
  };
}

/** The whole route tree, built from shared/config/routes.ts. */
export function buildRoutes(): RouteObject[] {
  return [
    {
      Component: PublicLayout,
      errorElement: <RouteError />,
      HydrateFallback: RouteLoading,
      children: ROUTES.filter((def) => def.section === "public").map(pageRoute),
    },
    {
      Component: AppLayout,
      errorElement: <RouteError />,
      HydrateFallback: RouteLoading,
      children: ROUTES.filter((def) => def.section !== "public").map(pageRoute),
    },
  ];
}
