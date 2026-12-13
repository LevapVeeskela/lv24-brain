// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render } from "@testing-library/react";
import { StrictMode } from "react";
import { usePageStore, type PageStore } from "./usePageStore";

interface Probe extends PageStore {
  id: string;
  load: ReturnType<typeof vi.fn<() => void>>;
  dispose: ReturnType<typeof vi.fn<() => void>>;
}

function probe() {
  const created: Probe[] = [];
  function Page({ id = "a" }: { id?: string }) {
    const store = usePageStore(() => {
      const made: Probe = { id, load: vi.fn(), dispose: vi.fn() };
      created.push(made);
      return made;
    }, [id]);
    return <span data-testid="store-id">{store.id}</span>;
  }
  return { created, Page };
}

const loaded = (created: Probe[]) => created.filter((store) => store.load.mock.calls.length > 0);

// No vitest globals here, so Testing Library does not unmount by itself: without this a
// render of one test stays in the document of the next (seen with --sequence.shuffle).
afterEach(cleanup);

describe("usePageStore", () => {
  it("creates one store per page instance, loads on mount and disposes on unmount", () => {
    const { created, Page } = probe();
    const view = render(<Page />);
    expect(created).toHaveLength(1);
    expect(created[0]?.load).toHaveBeenCalledTimes(1);
    view.rerender(<Page />);
    expect(created).toHaveLength(1);
    view.unmount();
    expect(created[0]?.dispose).toHaveBeenCalledTimes(1);
  });

  it("a deps change (another :id) replaces the store: the old one is disposed, the new one loads", () => {
    const { created, Page } = probe();
    const view = render(<Page id="a" />);
    view.rerender(<Page id="b" />);
    expect(view.getByTestId("store-id").textContent).toBe("b");
    expect(created.map((store) => store.id)).toEqual(["a", "b"]);
    expect(created[0]?.dispose).toHaveBeenCalledTimes(1);
    expect(created[1]?.load).toHaveBeenCalledTimes(1);
    view.rerender(<Page id="b" />);
    expect(created).toHaveLength(2);
  });

  it("a new instance (another key, e.g. another user) gets a new store", () => {
    const { created, Page } = probe();
    const view = render(<Page key="alice" />);
    view.rerender(<Page key="bob" />);
    expect(created).toHaveLength(2);
    expect(created[0]?.dispose).toHaveBeenCalledTimes(1);
  });

  it("survives the StrictMode double mount: one store in use, loaded again after the remount", () => {
    const { created, Page } = probe();
    render(<StrictMode><Page /></StrictMode>);
    const used = loaded(created);
    expect(used).toHaveLength(1);
    expect(used[0]?.load).toHaveBeenCalledTimes(2);
    expect(used[0]?.dispose).toHaveBeenCalledTimes(1);
  });

  it("a deps change under StrictMode still ends with exactly one live store for the new id", () => {
    const { created, Page } = probe();
    const view = render(<StrictMode><Page id="a" /></StrictMode>);
    view.rerender(<StrictMode><Page id="b" /></StrictMode>);
    const live = created.filter((store) => store.load.mock.calls.length > store.dispose.mock.calls.length);
    expect(live.map((store) => store.id)).toEqual(["b"]);
  });
});
