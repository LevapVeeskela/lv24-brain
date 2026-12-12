import { describe, expect, it } from "vitest";
import { VIEWPORTS, renderStatic, withViewport } from "../lib/testing";
import { ConfirmDialog } from "./ConfirmDialog";
import { ReasonDialog, validReason } from "./ReasonDialog";

const dialog = (
  <ConfirmDialog open={false} title="Revoke" confirmLabel="Revoke" cancelLabel="Cancel" danger
    onConfirm={() => undefined} onCancel={() => undefined}>Sure?</ConfirmDialog>
);

describe("ConfirmDialog", () => {
  it("goes full-screen on phones only", () => {
    expect(withViewport(VIEWPORTS.phone, () => renderStatic(dialog))).toContain("dialog-fullscreen");
    expect(withViewport(VIEWPORTS.tablet, () => renderStatic(dialog))).not.toContain("dialog-fullscreen");
    expect(withViewport(VIEWPORTS.desktop, () => renderStatic(dialog))).not.toContain("dialog-fullscreen");
  });

  it("is a labelled modal with a danger confirm", () => {
    const html = renderStatic(dialog);
    expect(html).toContain('aria-modal="true"');
    expect(html).toMatch(/aria-labelledby="([^"]+)"[\s\S]*<h2 id="\1">Revoke<\/h2>/);
    expect(html).toContain("btn btn-danger");
  });
});

describe("ReasonDialog", () => {
  it("accepts a trimmed reason of at least the minimum length", () => {
    expect(validReason("   short ", 10)).toBeNull();
    expect(validReason("  support ticket 42  ", 10)).toBe("support ticket 42");
    expect(validReason("事故调查需要查看记录", 10)).toBe("事故调查需要查看记录");
  });

  it("starts with confirm disabled and explains the minimum", () => {
    const html = renderStatic(<ReasonDialog open={false} minLength={12} onConfirm={() => undefined} onCancel={() => undefined} />);
    expect(html).toContain("Reason for access");
    expect(html).toContain("At least 12 characters.");
    expect(html).toMatch(/data-testid="reason-dialog-confirm-btn"/);
    expect(html).toMatch(/disabled=""[^>]*data-testid="reason-dialog-confirm-btn"/);
    expect(html).toContain('minLength="12"');
  });

  it("describes the textarea by the last failure when there is one", () => {
    const html = renderStatic(<ReasonDialog open={false} onConfirm={() => undefined} onCancel={() => undefined} error={<p>Network down</p>} />);
    const describedIds = /aria-describedby="([^"]+)"[^>]*data-testid="reason-dialog-input"/.exec(html)?.[1]?.split(" ") ?? [];
    const failureId = /<div id="([^"]+)" data-testid="reason-dialog-failure"><p>Network down<\/p><\/div>/.exec(html)?.[1];
    expect(failureId).toBeTruthy();
    expect(describedIds).toContain(failureId);
    const clean = renderStatic(<ReasonDialog open={false} onConfirm={() => undefined} onCancel={() => undefined} />);
    expect(clean).not.toContain("reason-dialog-failure");
    expect(clean).not.toMatch(/aria-describedby="[^"]*-failure/);
  });
});
