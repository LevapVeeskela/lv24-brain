import { createContext, useContext } from "react";
import { webglAvailable } from "./webgl";
import type { RendererFactory } from "../renderer/types";
import { WorkerLayoutClient, type LayoutClientFactory } from "../worker/layoutClient";

/** What the graph widget needs from the platform; tests replace all of it. */
export interface GraphServices {
  /** Loads the renderer lazily (sigma is fetched only when a graph is drawn). */
  loadRenderer: () => Promise<RendererFactory>;
  createLayout: LayoutClientFactory;
  /** Probed once, after the first render (never during it); cached for the page. */
  webgl: () => boolean;
  /** The user asked for reduced motion: camera moves jump. */
  reducedMotion: () => boolean;
}

export const defaultGraphServices: GraphServices = {
  loadRenderer: () => import("../renderer/sigmaRenderer").then((module) => module.createSigmaRenderer),
  createLayout: () => new WorkerLayoutClient(),
  webgl: () => webglAvailable(),
  reducedMotion: () => typeof window !== "undefined" && typeof window.matchMedia === "function"
    && window.matchMedia("(prefers-reduced-motion: reduce)").matches,
};

const GraphServicesContext = createContext<GraphServices>(defaultGraphServices);

export const GraphServicesProvider = GraphServicesContext.Provider;

export function useGraphServices(): GraphServices {
  return useContext(GraphServicesContext);
}
