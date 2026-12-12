// @vitest-environment jsdom
import { act, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { useDom } from "@/shared/lib/testing/dom";
import { renderApp } from "../testing/renderApp";

vi.mock("./pageLoaders", async (importOriginal) => {
  const original = await importOriginal<typeof import("./pageLoaders")>();
  function Broken(): never {
    throw new TypeError("Cannot read properties of undefined (reading 'items')");
  }
  return {
    PAGE_LOADERS: {
      ...original.PAGE_LOADERS,
      sessions: () => Promise.reject(new TypeError("Failed to fetch dynamically imported module: /assets/sessions-x.js")),
      knowledge: async () => Broken,
    },
  };
});

useDom(1280);

describe("page route errors (behaviour)", () => {
  it("a page chunk that fails to load says so inside the shell, with a reload", async () => {
    renderApp({ role: "member", path: "/sessions" });
    const error = await screen.findByTestId("app-route-error");
    expect(error.getAttribute("data-error-kind")).toBe("chunk");
    expect(error.textContent).toContain("Could not load the page");
    expect(within(error).getByTestId("app-route-error-reload-btn").textContent).toBe("Reload");
    expect(screen.getByTestId("app-nav")).toBeTruthy();
  });

  it("a rendering bug is 'something went wrong on this page', not a network error", async () => {
    vi.spyOn(console, "error").mockImplementation(() => undefined);
    renderApp({ role: "member", path: "/knowledge" });
    const error = await screen.findByTestId("app-route-error");
    expect(error.getAttribute("data-error-kind")).toBe("page");
    expect(error.textContent).toContain("Something went wrong on this page");
    expect(error.textContent).not.toContain("cannot be reached");
    expect(screen.getByTestId("app-shell")).toBeTruthy();
  });

  it("the navigation keeps working after a failed page", async () => {
    const { router } = renderApp({ role: "member", path: "/sessions" });
    await screen.findByTestId("app-route-error");
    await act(() => router.navigate("/"));
    expect(await screen.findByTestId("home-dashboard-page-root")).toBeTruthy();
  });
});
