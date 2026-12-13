// @vitest-environment jsdom
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { StrictMode, useState, type ReactNode } from "react";
import { describe, expect, it, vi } from "vitest";
import { I18nProvider } from "../i18n";
import { pressEscapeIn, useDom } from "../lib/testing/dom";
import { ConfirmDialog } from "./ConfirmDialog";
import { CopyButton } from "./CopyButton";
import { FeedbackProvider, useFeedback } from "./Feedback";
import { ReasonDialog } from "./ReasonDialog";
import { Tabs } from "./Tabs";

useDom(1280);

const wrap = (node: ReactNode) => render(<I18nProvider locale="en" onLocaleChange={() => undefined}>{node}</I18nProvider>);

function DialogHarness({ onConfirm }: { onConfirm: () => void }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" data-testid="opener" onClick={() => setOpen(true)}>Open</button>
      <ConfirmDialog open={open} title="Delete record" confirmLabel="Delete" cancelLabel="Cancel" data-testid="dialog"
        confirmTestId="dialog-confirm" cancelTestId="dialog-cancel"
        onConfirm={() => { onConfirm(); setOpen(false); }} onCancel={() => setOpen(false)}>
        <p>Sure?</p>
      </ConfirmDialog>
    </>
  );
}

describe("ConfirmDialog (behaviour)", () => {
  it("opens modal with focus on cancel; confirm runs and closes; focus returns to the opener", async () => {
    const onConfirm = vi.fn();
    wrap(<DialogHarness onConfirm={onConfirm} />);
    await userEvent.click(screen.getByTestId("opener"));
    const dialog = screen.getByTestId("dialog") as HTMLDialogElement;
    expect(dialog.open).toBe(true);
    expect(document.activeElement).toBe(screen.getByTestId("dialog-cancel"));
    await userEvent.click(screen.getByTestId("dialog-confirm"));
    expect(onConfirm).toHaveBeenCalledOnce();
    expect(dialog.open).toBe(false);
    expect(document.activeElement).toBe(screen.getByTestId("opener"));
  });

  it("returns focus to the opener when it is mounted only while open, under StrictMode too", async () => {
    function Mounted() {
      const [open, setOpen] = useState(false);
      return (
        <>
          <button type="button" data-testid="opener" onClick={() => setOpen(true)}>Open</button>
          {open && (
            <ConfirmDialog open title="Disable bob" confirmLabel="Disable" cancelLabel="Cancel" data-testid="dialog"
              confirmTestId="dialog-confirm" cancelTestId="dialog-cancel" onConfirm={() => setOpen(false)} onCancel={() => setOpen(false)}>
              <p>Sure?</p>
            </ConfirmDialog>
          )}
        </>
      );
    }
    wrap(<StrictMode><Mounted /></StrictMode>);
    await userEvent.click(screen.getByTestId("opener"));
    expect(document.activeElement).toBe(screen.getByTestId("dialog-cancel"));
    act(() => pressEscapeIn(screen.getByTestId("dialog")));
    expect(screen.queryByTestId("dialog")).toBeNull();
    expect(document.activeElement).toBe(screen.getByTestId("opener"));
  });

  it("cancel and Escape close without confirming", async () => {
    const onConfirm = vi.fn();
    wrap(<DialogHarness onConfirm={onConfirm} />);
    await userEvent.click(screen.getByTestId("opener"));
    await userEvent.click(screen.getByTestId("dialog-cancel"));
    expect((screen.getByTestId("dialog") as HTMLDialogElement).open).toBe(false);
    await userEvent.click(screen.getByTestId("opener"));
    act(() => pressEscapeIn(screen.getByTestId("dialog")));
    expect((screen.getByTestId("dialog") as HTMLDialogElement).open).toBe(false);
    expect(onConfirm).not.toHaveBeenCalled();
  });
});

describe("ReasonDialog (behaviour)", () => {
  it("enables confirm only at the minimum length and passes the trimmed reason", async () => {
    const onConfirm = vi.fn();
    wrap(<ReasonDialog open minLength={10} onConfirm={onConfirm} onCancel={() => undefined} />);
    const confirm = screen.getByTestId("reason-dialog-confirm-btn") as HTMLButtonElement;
    expect(confirm.disabled).toBe(true);
    await userEvent.type(screen.getByTestId("reason-dialog-input"), "too short");
    expect(confirm.disabled).toBe(true);
    await userEvent.tab();
    expect(screen.getByTestId("reason-dialog-input").getAttribute("aria-invalid")).toBe("true");
    await userEvent.type(screen.getByTestId("reason-dialog-input"), " - support ticket");
    expect(confirm.disabled).toBe(false);
    await userEvent.click(confirm);
    expect(onConfirm).toHaveBeenCalledWith("too short - support ticket");
  });
});

describe("Tabs (behaviour)", () => {
  it("moves selection and focus with arrow keys, Home and End", async () => {
    const items = ["one", "two", "three"].map((id) => ({ id, label: id, content: <p>{`panel ${id}`}</p>, testId: `tab-${id}` }));
    wrap(<Tabs label="Sections" items={items} />);
    const tab = (id: string) => screen.getByTestId(`tab-${id}`);
    await userEvent.click(tab("one"));
    await userEvent.keyboard("{ArrowRight}");
    expect([document.activeElement, tab("two").getAttribute("aria-selected")]).toEqual([tab("two"), "true"]);
    await userEvent.keyboard("{ArrowLeft}{ArrowLeft}");
    expect(document.activeElement).toBe(tab("three"));
    await userEvent.keyboard("{Home}");
    expect(document.activeElement).toBe(tab("one"));
    await userEvent.keyboard("{End}");
    expect(tab("three").getAttribute("aria-selected")).toBe("true");
    expect(screen.getByText("panel three")).toBeTruthy();
  });
});

describe("CopyButton (behaviour)", () => {
  it("confirms a copy, reports a refusal, and returns to its label", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const writeText = vi.fn().mockResolvedValueOnce(undefined).mockRejectedValueOnce(new Error("denied"));
      wrap(<CopyButton value="token-id-1" clipboard={{ writeText }} data-testid="copy" />);
      const button = screen.getByTestId("copy");
      await userEvent.click(button);
      expect(writeText).toHaveBeenCalledWith("token-id-1");
      expect(button.textContent).toBe("Copied");
      await userEvent.click(button);
      expect(button.textContent).not.toBe("Copied");
      act(() => vi.advanceTimersByTime(2100));
      expect(button.textContent).toBe("Copy");
    } finally {
      vi.useRealTimers();
    }
  });
});

function Notifier() {
  const feedback = useFeedback();
  return (
    <>
      <button type="button" onClick={() => feedback.notify("Saved")}>ok</button>
      <button type="button" onClick={() => feedback.notify("Failed to save", "error", { label: "Retry", run: () => undefined })}>fail</button>
    </>
  );
}

describe("Feedback (behaviour)", () => {
  it("announces through persistent live regions and gives each message its own test ids", async () => {
    wrap(<FeedbackProvider><Notifier /></FeedbackProvider>);
    const polite = screen.getByTestId("feedback-live-polite");
    const assertive = screen.getByTestId("feedback-live-assertive");
    expect([polite.textContent, assertive.textContent]).toEqual(["", ""]);
    await userEvent.click(screen.getByText("ok"));
    expect(polite.textContent).toBe("Saved");
    await userEvent.click(screen.getByText("fail"));
    expect(assertive.textContent).toBe("Failed to save");
    expect(screen.getByTestId("feedback-live-polite")).toBe(polite);
    expect(screen.getByTestId("feedback-2-action").textContent).toBe("Retry");
    await userEvent.click(screen.getByTestId("feedback-1-dismiss"));
    expect(screen.queryByTestId("feedback-1")).toBeNull();
    expect(screen.getByTestId("feedback-2")).toBeTruthy();
  });
});
