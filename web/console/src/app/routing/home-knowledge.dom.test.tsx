// @vitest-environment jsdom
import { act, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it } from "vitest";
import { fakeApi, json } from "@/shared/api/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import { renderApp } from "../testing/renderApp";

useDom(360);

it("opens a project beyond the overview in Knowledge and goes back without auditing other authors", async () => {
  const featured = Array.from({ length: 12 }, (_, i) => ({ id: `p${i}`, name: `Project ${i}` }));
  const extra = { id: "team+a&b", name: "Long".repeat(90) };
  const { api, requests } = fakeApi((request) => request.path === "/v1/projects"
    ? json(200, { items: [...featured, extra], total: 13 })
    : json(200, { items: [] }));
  const { router } = renderApp({ role: "admin", api });
  const user = userEvent.setup();
  const summary = await screen.findByTestId("home-handoffs-more");
  expect(screen.getByTestId("home-handoffs-count").textContent).toBe("Projects shown · 12 of 13");
  expect(screen.getAllByTestId("home-handoff-item")).toHaveLength(12);
  await user.click(summary);
  const link = screen.getByTestId("home-project-handoffs-link");
  expect(link.textContent).toBe(extra.name);
  expect(link.getAttribute("href")).toBe("/knowledge?project=team%2Ba%26b&kind=handoff");
  const reads = () => requests.filter((request) => request.path.endsWith("/handoffs"));
  expect(reads()).toHaveLength(12);
  expect(requests.filter((request) => request.path === "/v1/projects")).toHaveLength(1);
  link.focus();
  await user.keyboard("{Enter}");
  await screen.findByTestId("knowledge-empty");
  expect((screen.getByTestId("knowledge-project-select") as HTMLSelectElement).value).toBe(extra.id);
  expect((screen.getByTestId("knowledge-kind-select") as HTMLSelectElement).value).toBe("handoff");
  expect(reads()).toHaveLength(13);
  expect(reads().every((request) => request.query.get("createdBy") === "me")).toBe(true);
  await act(() => router.navigate(-1));
  expect(await screen.findByTestId("home-handoffs-more")).toBeTruthy();
});
