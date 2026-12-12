// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { apiError, fakeApi, type FakeHandler } from "@/entities/record/testing/fakeApi";
import { I18nProvider } from "@/shared/i18n";
import { setViewport, useDom } from "@/shared/lib/testing/dom";
import { GraphServicesProvider, type GraphServices } from "../lib/services";
import { GraphStore } from "../model/GraphStore";
import { EMPTY_QUERY } from "../model/query";
import { MINE_KINDS } from "../model/types";
import { fakeServices, SAMPLE } from "../testing/fakes";
import { GraphWidget } from "./GraphWidget";

useDom();

const ANSWER = {
  ...SAMPLE,
  nodes: [...SAMPLE.nodes, { id: "s1", kind: "session", label: "claude 2026-12-01", weight: 0 }],
  edges: [...SAMPLE.edges, { from: "s1", to: "d1", type: "written_in", status: "accepted" }],
};
const body = (value: unknown) => new Response(JSON.stringify(value), { status: 200, headers: { "Content-Type": "application/json" } });

function mount(handler: FakeHandler, services: GraphServices) {
  const { api, requests } = fakeApi(handler);
  const store = new GraphStore(api, EMPTY_QUERY, { defaultScope: "me", kinds: MINE_KINDS });
  const onQueryChange = vi.fn();
  const view = render(
    <I18nProvider locale="en" onLocaleChange={() => undefined}>
      <MemoryRouter>
        <GraphServicesProvider value={services}>
          <GraphWidget store={store} onQueryChange={onQueryChange} />
        </GraphServicesProvider>
      </MemoryRouter>
    </I18nProvider>,
  );
  void store.load();
  return { ...view, store, requests, onQueryChange };
}

/** Mounts the filled graph on a canvas and delivers the first layout. */
async function drawn(answer: unknown = ANSWER) {
  const fakes = fakeServices();
  const view = mount(() => body(answer), fakes.services);
  await screen.findByTestId("graph-canvas");
  await waitFor(() => expect(fakes.renderers).toHaveLength(1));
  act(() => fakes.layouts[0]?.emit());
  const renderer = fakes.renderers[0];
  if (!renderer) throw new Error("no renderer");
  return { ...view, ...fakes, renderer };
}

const indexOf = (store: GraphStore, id: string) => store.model?.byId.get(id)?.index ?? -1;

describe("graph widget", () => {
  beforeEach(() => {
    URL.createObjectURL = vi.fn(() => "blob:console/test");
    URL.revokeObjectURL = vi.fn();
  });
  afterEach(() => vi.restoreAllMocks());

  it("shows loading, then the error with a retry", async () => {
    let fail = true;
    mount(() => (fail ? apiError(500, "internal") : body(ANSWER)), fakeServices().services);
    expect(screen.getByTestId("graph-loading")).toBeTruthy();
    expect(await screen.findByTestId("graph-error")).toBeTruthy();
    fail = false;
    await userEvent.click(within(screen.getByTestId("graph-error")).getByRole("button"));
    expect(await screen.findByTestId("graph-canvas")).toBeTruthy();
  });

  it("shows the empty state", async () => {
    mount(() => body({ nodes: [], edges: [], truncated: false, stats: {} }), fakeServices().services);
    expect(await screen.findByTestId("graph-empty")).toBeTruthy();
    expect(screen.queryByTestId("graph-canvas")).toBeNull();
  });

  it("draws the graph: shapes, faded superseded records and dashed pending relations", async () => {
    const { renderer, store } = await drawn();
    expect(renderer.calls[0]).toBe("load");
    expect(renderer.nodes.find((node) => node.id === "d0")?.faded).toBe(true);
    expect(renderer.nodes.find((node) => node.id === "project:apollo")?.shape).toBe("bar");
    expect(renderer.nodes.find((node) => node.id === "d1")?.shape).toBe("diamond");
    expect(renderer.nodes.find((node) => node.id === "n1")?.shape).toBe("circle");
    expect(renderer.edges.filter((edge) => edge.pending)).toHaveLength(1);
    expect(renderer.colors?.nodes).toHaveLength(store.model?.nodes.length ?? 0);
    expect(screen.getByTestId("graph-legend").textContent).toContain("Dashed, dim: pending relation");
    expect(screen.getByTestId("graph-legend-superseded")).toBeTruthy();
    expect(screen.getByTestId("graph-canvas").getAttribute("aria-label")).toContain("8 nodes");
  });

  it("banners a truncated graph and points at the filters", async () => {
    await drawn({ ...ANSWER, truncated: true, stats: { nodes: 8, edges: 6, total_nodes: 12000 } });
    const banner = screen.getByTestId("graph-truncated");
    expect(banner.textContent).toContain("8 of 12,000");
    await userEvent.click(screen.getByTestId("graph-truncated-filters-btn"));
    expect(document.activeElement).toBe(screen.getByTestId("graph-filters"));
  });

  it("drives the renderer from the controls", async () => {
    const { renderer, layouts, store, onQueryChange } = await drawn();
    const user = userEvent.setup();
    const visibleBefore = renderer.visibleCalls;
    await user.type(screen.getByTestId("graph-search-input"), "use");
    expect([...renderer.matches].sort()).toEqual([indexOf(store, "d1"), indexOf(store, "d0")].sort());
    expect(screen.getAllByTestId("graph-search-result-btn")).toHaveLength(2);
    // Typing changes the highlight only: visibility is not recomputed, the URL is written once typing pauses.
    expect(renderer.visibleCalls).toBe(visibleBefore);
    expect(onQueryChange).not.toHaveBeenCalledWith(expect.objectContaining({ q: "u" }));
    await waitFor(() => expect(onQueryChange).toHaveBeenLastCalledWith(expect.objectContaining({ q: "use" })));
    expect(onQueryChange.mock.calls.filter(([query]) => typeof query === "object" && query !== null && "q" in query && query.q !== "")).toHaveLength(1);
    await user.keyboard("{Enter}");
    expect(renderer.focused).toEqual([indexOf(store, "d1")]);

    await user.selectOptions(screen.getByTestId("graph-depth-select"), "1");
    expect([...(renderer.visible ?? [])].sort()).toEqual([indexOf(store, "d1"), indexOf(store, "d0"), indexOf(store, "n1"),
      indexOf(store, "project:apollo"), indexOf(store, "s1")].sort());

    const before = renderer.calls.filter((call) => call === "setColors").length;
    await user.click(screen.getByTestId("graph-community-checkbox"));
    act(() => layouts[0]?.listener?.communities(new Int32Array(8), 1));
    expect(renderer.calls.filter((call) => call === "setColors").length).toBeGreaterThan(before);

    await user.click(screen.getByTestId("graph-freeze-btn"));
    expect(layouts[0]?.calls).toContain("freeze");
    expect(screen.getByTestId("graph-freeze-btn").textContent).toBe("Resume layout");
    await user.click(screen.getByTestId("graph-freeze-btn"));
    expect(layouts[0]?.calls).toContain("resume");
    await user.click(screen.getByTestId("graph-fit-btn"));
    expect(renderer.calls).toContain("fit");
  });

  it("opens the side panel on a click with links by kind", async () => {
    const { renderer, store } = await drawn();
    act(() => renderer.events.nodeClick(indexOf(store, "d1")));
    const panel = screen.getByTestId("graph-side-panel");
    expect(within(panel).getByTestId("graph-node-title").textContent).toBe("Use sigma");
    expect(within(panel).getByTestId("graph-detail-link").getAttribute("href")).toBe("/knowledge/decision/d1");
    expect(within(panel).getByTestId("graph-relation-pending")).toBeTruthy();
    expect(panel.textContent).toContain("supersedes →");
    expect(document.activeElement).toBe(within(panel).getByTestId("graph-node-title"));

    await userEvent.click(within(panel).getAllByTestId("graph-relation-btn").find((button) => button.textContent === "Use cytoscape") ?? panel);
    expect(within(screen.getByTestId("graph-side-panel")).getByTestId("graph-node-superseded")).toBeTruthy();
    act(() => renderer.events.nodeClick(indexOf(store, "s1")));
    expect(screen.getByTestId("graph-detail-link").getAttribute("href")).toBe("/sessions/s1");
    act(() => renderer.events.nodeClick(indexOf(store, "tag:perf")));
    expect(screen.queryByTestId("graph-detail-link")).toBeNull();
    await userEvent.keyboard("{Escape}");
    expect(screen.queryByTestId("graph-side-panel")).toBeNull();
  });

  it("exports the view as PNG and the answer exactly as received", async () => {
    const clicks: string[] = [];
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function click(this: HTMLAnchorElement) {
      clicks.push(this.download);
    });
    const { renderer } = await drawn();
    await userEvent.click(screen.getByTestId("graph-export-png-btn"));
    await waitFor(() => expect(clicks).toHaveLength(1));
    expect(renderer.calls).toContain("toPng");
    expect(clicks[0]).toMatch(/^brain-graph-me-\d{8}-\d{4}\.png$/);
    await userEvent.click(screen.getByTestId("graph-export-json-btn"));
    const blob = vi.mocked(URL.createObjectURL).mock.calls[1]?.[0];
    expect(blob instanceof Blob ? await blob.text() : "").toBe(JSON.stringify(ANSWER));
    expect(clicks[1]).toMatch(/\.json$/);
  });

  it("shows the list on a phone and the graph anyway on request", async () => {
    setViewport(375);
    const fakes = fakeServices();
    mount(() => body(ANSWER), fakes.services);
    expect(await screen.findByTestId("graph-list")).toBeTruthy();
    expect(screen.queryByTestId("graph-canvas")).toBeNull();
    await userEvent.click(screen.getByTestId("graph-show-graph-checkbox"));
    expect(await screen.findByTestId("graph-canvas")).toBeTruthy();
  });

  it("works as a list by keyboard alone", async () => {
    const { store } = await drawn();
    const user = userEvent.setup();
    screen.getByTestId("graph-list-view-checkbox").focus();
    await user.keyboard(" ");
    expect(screen.queryByTestId("graph-canvas")).toBeNull();
    const list = screen.getByTestId("graph-list");
    const first = within(list).getAllByTestId("graph-list-node-btn")[0];
    expect(first?.textContent).toBe("Use sigma");
    first?.focus();
    await user.keyboard("{Enter}");
    expect(store.selectedNode?.id).toBe("d1");
    const relation = within(screen.getByTestId("graph-list")).getAllByTestId("graph-relation-btn").find((button) => button.textContent === "Use cytoscape");
    relation?.focus();
    await user.keyboard("{Enter}");
    expect(store.selectedNode?.id).toBe("d0");
    screen.getByTestId("graph-list-back-btn").focus();
    await user.keyboard("{Enter}");
    expect(store.selectedNode?.id).toBe("d1");
    screen.getByTestId("graph-list-back-btn").focus();
    await user.keyboard("{Enter}");
    expect(store.selectedNode).toBeNull();
  });

  it("explains a browser without WebGL and shows the list", async () => {
    const fakes = fakeServices({ webgl: false });
    mount(() => body(ANSWER), fakes.services);
    expect(await screen.findByTestId("graph-webgl-unavailable")).toBeTruthy();
    expect(screen.getByTestId("graph-list")).toBeTruthy();
    expect(fakes.layouts).toHaveLength(0);
    expect(screen.queryByTestId("graph-export-png-btn")).toBeNull();
  });

  it("falls back to the list when the renderer fails or the context is lost", async () => {
    const failing = fakeServices({ rendererFails: true });
    mount(() => body(ANSWER), failing.services);
    expect(await screen.findByTestId("graph-renderer-failed")).toBeTruthy();
    expect(screen.getByTestId("graph-list")).toBeTruthy();
    expect(failing.layouts[0]?.disposed).toBe(true);

    const again = await drawnAgain();
    const { renderer } = again;
    // A lost context keeps the canvas (sigma restores it when the browser allows) and explains the state.
    act(() => renderer.events.contextLost());
    expect(screen.getByTestId("graph-context-lost")).toBeTruthy();
    expect(screen.getByTestId("graph-canvas")).toBeTruthy();
    expect(renderer.disposed).toBe(false);
    act(() => renderer.events.contextRestored());
    expect(screen.queryByTestId("graph-context-lost")).toBeNull();
    // Not restored: "draw again" builds a new renderer on the same canvas; the layout keeps running.
    act(() => renderer.events.contextLost());
    await userEvent.click(screen.getByTestId("graph-redraw-btn"));
    await waitFor(() => expect(again.renderers).toHaveLength(2));
    expect(renderer.disposed).toBe(true);
    expect(again.layouts).toHaveLength(1);
    expect(again.layouts[0]?.disposed).toBe(false);
    expect(again.renderers[1]?.calls[0]).toBe("load");
    expect(screen.queryByTestId("graph-context-lost")).toBeNull();
  });

  it("tries the renderer again for a new answer", async () => {
    const failing = fakeServices({ rendererFails: true });
    const { store } = mount(() => body(ANSWER), failing.services);
    expect(await screen.findByTestId("graph-renderer-failed")).toBeTruthy();
    await act(() => store.load());
    // The new answer mounts the canvas again: a second layout and a second renderer attempt.
    await waitFor(() => expect(failing.layouts).toHaveLength(2));
    expect(await screen.findByTestId("graph-renderer-failed")).toBeTruthy();
  });

  it("disables freeze and words the notice by whether the layout had positions", async () => {
    const { layouts } = await drawn();
    act(() => layouts[0]?.listener?.failed("worker gone"));
    expect(screen.getByTestId("graph-layout-failed").textContent).toContain("positions computed so far");
    expect((screen.getByTestId("graph-freeze-btn") as HTMLButtonElement).disabled).toBe(true);
    cleanup();
    const fakes = fakeServices();
    mount(() => body(ANSWER), fakes.services);
    await waitFor(() => expect(fakes.layouts).toHaveLength(1));
    act(() => fakes.layouts[0]?.listener?.failed("worker gone"));
    expect((await screen.findByTestId("graph-layout-failed")).textContent).toContain("start positions");
  });

  it("jumps the camera instead of animating when reduced motion is asked for", async () => {
    const fakes = fakeServices({ reducedMotion: true });
    const { store } = mount(() => body(ANSWER), fakes.services);
    await waitFor(() => expect(fakes.renderers).toHaveLength(1));
    act(() => fakes.layouts[0]?.emit());
    act(() => store.focus(indexOf(store, "d1")));
    await userEvent.click(screen.getByTestId("graph-fit-btn"));
    expect(fakes.renderers[0]?.motions).toEqual([{ animate: false }, { animate: false }]);
  });

  it("explains only the marks the answer has", async () => {
    await drawn({ ...ANSWER, edges: ANSWER.edges.map((edge) => ({ ...edge, status: "accepted", type: edge.type === "supersedes" ? "links" : edge.type })) });
    expect(screen.queryByTestId("graph-legend-superseded")).toBeNull();
    expect(screen.queryByTestId("graph-legend-pending")).toBeNull();
    expect(screen.getByTestId("graph-legend-shapes")).toBeTruthy();
  });

  it("closes the desktop panel by Escape only when focus is inside it", async () => {
    const { renderer, store } = await drawn();
    act(() => renderer.events.nodeClick(indexOf(store, "d1")));
    const panel = screen.getByTestId("graph-side-panel");
    expect(panel.getAttribute("role")).toBe("region");
    expect(panel.getAttribute("aria-labelledby")).toBe(within(panel).getByTestId("graph-node-title").id);
    screen.getByTestId("graph-search-input").focus();
    await userEvent.keyboard("{Escape}");
    expect(screen.getByTestId("graph-side-panel")).toBeTruthy();
    within(panel).getByTestId("graph-side-panel-close-btn").focus();
    await userEvent.keyboard("{Escape}");
    expect(screen.queryByTestId("graph-side-panel")).toBeNull();
  });

  it("opens the phone panel as a modal dialog and returns focus on close", async () => {
    setViewport(375);
    const fakes = fakeServices();
    const { store } = mount(() => body(ANSWER), fakes.services);
    await userEvent.click(await screen.findByTestId("graph-show-graph-checkbox"));
    await waitFor(() => expect(fakes.renderers).toHaveLength(1));
    act(() => fakes.layouts[0]?.emit());
    const trigger = screen.getByTestId("graph-show-graph-checkbox");
    trigger.focus();
    act(() => fakes.renderers[0]?.events.nodeClick(indexOf(store, "d1")));
    const panel = screen.getByTestId("graph-side-panel");
    expect(panel.tagName).toBe("DIALOG");
    expect(panel.getAttribute("aria-modal")).toBe("true");
    expect(document.activeElement).toBe(within(panel).getByTestId("graph-node-title"));
    act(() => {
      panel.dispatchEvent(new Event("cancel", { cancelable: true }));
    });
    expect(screen.queryByTestId("graph-side-panel")).toBeNull();
    expect(document.activeElement).toBe(trigger);
  });

  it("probes WebGL again on \"Try again\"", async () => {
    let gpu = false;
    const fakes = fakeServices();
    const services = { ...fakes.services, webgl: () => gpu };
    mount(() => body(ANSWER), services);
    await userEvent.click(await screen.findByTestId("graph-webgl-retry-btn"));
    expect(screen.getByTestId("graph-webgl-unavailable")).toBeTruthy();
    gpu = true;
    await userEvent.click(screen.getByTestId("graph-webgl-retry-btn"));
    expect(await screen.findByTestId("graph-canvas")).toBeTruthy();
    expect(screen.queryByTestId("graph-webgl-unavailable")).toBeNull();
  });

  it("returns focus to the canvas when a panel opened by a canvas click closes", async () => {
    const { renderer, store } = await drawn();
    (document.activeElement as HTMLElement | null)?.blur();
    expect(document.activeElement).toBe(document.body);
    act(() => renderer.events.nodeClick(indexOf(store, "d1")));
    await userEvent.click(screen.getByTestId("graph-side-panel-close-btn"));
    expect(screen.queryByTestId("graph-side-panel")).toBeNull();
    expect(document.activeElement).toBe(screen.getByTestId("graph-canvas"));
  });

  it("never probes WebGL during render", async () => {
    const { renderToString } = await import("react-dom/server");
    const fakes = fakeServices();
    const probe = vi.spyOn(fakes.services, "webgl");
    const { api } = fakeApi(() => body(ANSWER));
    const store = new GraphStore(api, EMPTY_QUERY, { defaultScope: "me", kinds: MINE_KINDS });
    renderToString(
      <I18nProvider locale="en" onLocaleChange={() => undefined}>
        <MemoryRouter>
          <GraphServicesProvider value={fakes.services}><GraphWidget store={store} onQueryChange={() => undefined} /></GraphServicesProvider>
        </MemoryRouter>
      </I18nProvider>,
    );
    expect(probe).not.toHaveBeenCalled();
  });

  it("disposes the renderer and terminates the layout on every unmount", async () => {
    const fakes = fakeServices();
    for (let round = 0; round < 10; round += 1) {
      const view = mount(() => body(ANSWER), fakes.services);
      await waitFor(() => expect(fakes.renderers).toHaveLength(round + 1));
      view.unmount();
    }
    expect(fakes.renderers.every((renderer) => renderer.disposed)).toBe(true);
    expect(fakes.layouts).toHaveLength(10);
    expect(fakes.layouts.every((layout) => layout.disposed)).toBe(true);
  });
});

/** A second widget in the same test: the first one is unmounted first. */
async function drawnAgain() {
  cleanup();
  return drawn();
}
