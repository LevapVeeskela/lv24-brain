// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { observer } from "mobx-react-lite";
import { I18nProvider } from "../i18n";
import { EmptyState, LoadMore, Loading } from "../ui";
import { NetworkError } from "../api";
import { OffsetListStore, type PageRequest } from "./OffsetListStore";
import { usePageStore } from "./usePageStore";

interface Row {
  id: string;
}

/** A list page built the way the README shows, against a controllable loader. */
function listPage(loader: (request: PageRequest) => Promise<{ items: Row[] }>) {
  const seen: string[] = [];
  const Page = observer(function Page() {
    const store = usePageStore(() => new OffsetListStore<Row>(loader, { pageSize: 2, keyOf: (row) => row.id }));
    seen.push(store.view);
    return (
      <div>
        {store.view === "loading" && <Loading label="Loading" data-testid="list-loading" />}
        {store.view === "empty" && <EmptyState title="Nothing" data-testid="list-empty" />}
        {store.view === "filled" && (
          <>
            <ul>{store.items.map((row) => <li key={row.id}>{row.id}</li>)}</ul>
            <LoadMore shown={store.items.length} hasMore={store.hasMore} loading={store.loadingMore}
              error={store.moreError} onLoadMore={store.loadMore} testId="list-more" />
          </>
        )}
      </div>
    );
  });
  return { seen, Page };
}

function inI18n(children: React.ReactNode) {
  return <I18nProvider locale="en" onLocaleChange={() => undefined}>{children}</I18nProvider>;
}

// No vitest globals here, so Testing Library does not unmount by itself: without this a
// render of one test stays in the document of the next (seen with --sequence.shuffle).
afterEach(cleanup);

describe("a list page on the shared helpers", () => {
  it("never shows the empty state before the first answer", async () => {
    let answer: (page: { items: Row[] }) => void = () => undefined;
    const { seen, Page } = listPage(() => new Promise((resolve) => {
      answer = resolve;
    }));
    render(inI18n(<Page />));
    expect(screen.getByTestId("list-loading")).toBeTruthy();
    expect(screen.queryByTestId("list-empty")).toBeNull();
    await act(async () => answer({ items: [] }));
    expect(screen.getByTestId("list-empty")).toBeTruthy();
    expect(seen.indexOf("empty")).toBeGreaterThan(seen.lastIndexOf("loading"));
    expect(seen.slice(0, seen.indexOf("empty"))).not.toContain("empty");
  });

  it("LoadMore shows a failed page with its message and a retry that loads it again", async () => {
    const loader = vi.fn()
      .mockResolvedValueOnce({ items: [{ id: "a" }, { id: "b" }] })
      .mockRejectedValueOnce(new NetworkError("offline"))
      .mockResolvedValueOnce({ items: [{ id: "c" }] });
    const { Page } = listPage(loader);
    render(inI18n(<Page />));
    const user = userEvent.setup();
    await user.click(await screen.findByTestId("list-more-btn"));
    const error = await screen.findByTestId("list-more-error");
    expect(error.textContent).toContain("The server cannot be reached");
    await user.click(screen.getByTestId("list-more-retry-btn"));
    expect(await screen.findByText("c")).toBeTruthy();
    expect(screen.queryByTestId("list-more-error")).toBeNull();
  });
});
