import { useEffect, useId, useRef, type DialogHTMLAttributes, type ReactNode } from "react";
import { useBreakpoint } from "../lib/useBreakpoint";
import { restoreFocusIfConnected } from "../lib/focus";

export interface ConfirmDialogProps
  extends Omit<DialogHTMLAttributes<HTMLDialogElement>, "title" | "children" | "open" | "onCancel"> {
  open: boolean;
  title: ReactNode;
  children: ReactNode;
  confirmLabel: string;
  cancelLabel: string;
  danger?: boolean;
  busy?: boolean;
  /** Disables confirm (e.g. invalid input) without blocking cancel. */
  confirmDisabled?: boolean;
  onConfirm: () => void;
  onCancel: () => void;
  confirmTestId?: string;
  cancelTestId?: string;
}

/** Native modal dialog; full-screen under the tablet breakpoint. */
export function ConfirmDialog({
  open,
  title,
  children,
  confirmLabel,
  cancelLabel,
  danger = false,
  busy = false,
  confirmDisabled = false,
  onConfirm,
  onCancel,
  confirmTestId,
  cancelTestId,
  className = "",
  ...props
}: ConfirmDialogProps) {
  const dialogRef = useRef<HTMLDialogElement>(null);
  const cancelRef = useRef<HTMLButtonElement>(null);
  const restoreFocusRef = useRef<HTMLElement | null>(null);
  const titleId = useId();
  const fullScreen = useBreakpoint() === "phone";

  useEffect(() => {
    const dialog = dialogRef.current;
    if (!dialog) return;
    if (open) {
      if (!dialog.open) {
        restoreFocusRef.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
        dialog.showModal();
      }
      cancelRef.current?.focus();
      return;
    }
    if (dialog.open) dialog.close();
    const target = restoreFocusRef.current;
    restoreFocusRef.current = null;
    restoreFocusIfConnected(target);
  }, [open]);

  // Unmounted while open: focus goes back to the trigger. The ref is kept, not cleared: under
  // StrictMode (development) React runs this cleanup and the effects once more on the same
  // instance, the dialog is still open then, so the trigger would not be captured again.
  useEffect(() => () => {
    restoreFocusIfConnected(restoreFocusRef.current);
  }, []);

  const classes = ["dialog", fullScreen ? "dialog-fullscreen" : "", className].filter(Boolean).join(" ");
  return (
    <dialog
      {...props}
      ref={dialogRef}
      className={classes}
      aria-labelledby={titleId}
      aria-modal="true"
      aria-busy={busy || undefined}
      onCancel={(event) => {
        event.preventDefault();
        if (!busy) onCancel();
      }}
    >
      <div className="dialog-body">
        <h2 id={titleId}>{title}</h2>
        <div className="dialog-content">{children}</div>
        <div className="dialog-actions">
          <button ref={cancelRef} type="button" className="btn btn-secondary" disabled={busy}
            data-testid={cancelTestId} onClick={onCancel}>
            {cancelLabel}
          </button>
          <button type="button" className={`btn ${danger ? "btn-danger" : "btn-primary"}`}
            disabled={busy || confirmDisabled} data-testid={confirmTestId} onClick={onConfirm}>
            {confirmLabel}
          </button>
        </div>
      </div>
    </dialog>
  );
}
