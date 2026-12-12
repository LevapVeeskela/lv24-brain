import { useEffect, useId, useState } from "react";
import { useI18n } from "../i18n";
import { ConfirmDialog } from "./ConfirmDialog";
import { describedBy, Field } from "./Field";
import { TextArea } from "./Input";

export const DEFAULT_REASON_MIN_LENGTH = 10;

/** Trimmed reason when it is long enough, otherwise `null`. */
export function validReason(text: string, minLength: number): string | null {
  const reason = text.trim();
  return [...reason].length >= minLength ? reason : null;
}

export interface ReasonDialogProps {
  open: boolean;
  /** Overrides the default title ("Reason for access"). */
  title?: string;
  minLength?: number;
  busy?: boolean;
  onConfirm: (reason: string) => void;
  onCancel: () => void;
  testId?: string;
}

/** Asks for the access reason the server may require before an audited read. */
export function ReasonDialog({
  open,
  title,
  minLength = DEFAULT_REASON_MIN_LENGTH,
  busy = false,
  onConfirm,
  onCancel,
  testId = "reason-dialog",
}: ReasonDialogProps) {
  const { t } = useI18n();
  const id = useId();
  const [text, setText] = useState("");
  const [touched, setTouched] = useState(false);
  useEffect(() => {
    if (!open) {
      setText("");
      setTouched(false);
    }
  }, [open]);
  const reason = validReason(text, minLength);
  const showError = touched && reason === null;
  const inputId = `${id}-reason`;
  return (
    <ConfirmDialog
      open={open}
      title={title ?? t("reason.title")}
      confirmLabel={t("reason.confirm")}
      cancelLabel={t("common.cancel")}
      busy={busy}
      confirmDisabled={reason === null}
      onCancel={onCancel}
      onConfirm={() => {
        setTouched(true);
        if (reason !== null) onConfirm(reason);
      }}
      data-testid={testId}
      confirmTestId={`${testId}-confirm-btn`}
      cancelTestId={`${testId}-cancel-btn`}
    >
      <Field id={inputId} label={t("reason.label")} required hint={t("reason.hint", { min: minLength })}
        error={showError ? t("reason.tooShort", { min: minLength }) : undefined}>
        <TextArea id={inputId} value={text} rows={3} minLength={minLength} required
          aria-invalid={showError || undefined} aria-describedby={describedBy(inputId, true, showError)}
          data-testid={`${testId}-input`}
          onChange={(event) => setText(event.target.value)} onBlur={() => setTouched(true)} />
      </Field>
    </ConfirmDialog>
  );
}
