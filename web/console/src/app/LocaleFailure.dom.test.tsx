// @vitest-environment jsdom
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { observable, runInAction } from "mobx";
import { describe, expect, it, vi } from "vitest";
import type { Locale } from "@/shared/i18n";
import { I18nProvider } from "@/shared/i18n";
import { useDom } from "@/shared/lib/testing/dom";
import { FeedbackProvider } from "@/shared/ui";
import { LocaleFailure } from "./App";

useDom(1280);

function setup() {
  const preferences = observable({ localeFailed: null as Locale | null });
  const reload = vi.fn();
  render(
    <I18nProvider locale="en" onLocaleChange={() => undefined}>
      <FeedbackProvider><LocaleFailure preferences={preferences} reload={reload} /></FeedbackProvider>
    </I18nProvider>,
  );
  const fail = (locale: Locale | null) => act(() => runInAction(() => { preferences.localeFailed = locale; }));
  return { reload, fail };
}

describe("language download failure message (behaviour)", () => {
  it("offers a reload, the only fix for a chunk a deploy removed", async () => {
    const { reload, fail } = setup();
    fail("ru");
    expect(screen.getByTestId("feedback-channel").textContent).toContain("Русский could not be loaded");
    await userEvent.click(screen.getByRole("button", { name: "Reload the page" }));
    expect(reload).toHaveBeenCalledOnce();
  });

  it("a second failure of the same language offers the reload again, in one message", () => {
    const { fail } = setup();
    fail("ru");
    fail(null);
    fail("ru");
    expect(screen.getAllByRole("button", { name: "Reload the page" })).toHaveLength(1);
    expect(screen.getByTestId("feedback-channel").querySelectorAll("[data-variant=error]")).toHaveLength(1);
  });
});
