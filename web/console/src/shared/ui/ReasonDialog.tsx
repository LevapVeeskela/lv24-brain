import { useEffect, useId, useState, type ReactNode } from "react";
import { useI18n } from "../i18n";
import { ConfirmDialog } from "./ConfirmDialog";
import { describedBy, Field } from "./Field";
import { TextArea } from "./Input";

export const DEFAULT_REASON_MIN_LENGTH = 10;
/** The server's limit for an access reason, in code points. */
export const MAX_REASON_LENGTH = 200;

const LONE_SURROGATE = /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/g;
const WHITESPACE = /\s+/gu;
/** Control and format characters, except ZWNJ and ZWJ (needed for Persian and emoji sequences). */
const INVISIBLE = /(?![\u200C\u200D])[\p{Cc}\p{Cf}]/gu;

/**
 * An access reason as the server accepts it in a header: lone surrogates
 * become U+FFFD, every run of whitespace (newlines, tabs, U+2028, U+2029
 * included) one space, other control and format characters are dropped
 * (U+200C and U+200D kept), trimmed and cut to `MAX_REASON_LENGTH` code points.
 */
export function normalizeReason(text: string): string {
  return [...clean(text)].slice(0, MAX_REASON_LENGTH).join("").trimEnd();
}

function clean(text: string): string {
  return text.replace(LONE_SURROGATE, "\uFFFD").replace(WHITESPACE, " ").replace(INVISIBLE, "").replace(WHITESPACE, " ").trim();
}

/** Length in code points of the reason as it will be sent, before the cut. */
const sentLength = (text: string): number => [...clean(text)].length;

/** The normalised reason when its length is within the limits, otherwise `null`. */
export function validReason(text: string, minLength: number, maxLength = MAX_REASON_LENGTH): string | null {
  const length = sentLength(text);
  return length >= minLength && length <= maxLength ? normalizeReason(text) : null;
}

export interface ReasonDialogProps {
  open: boolean;
  /** Overrides the default title ("Reason for access"). */
  title?: string;
  minLength?: number;
  /** At most this many characters (code points); the server's limit by default. */
  maxLength?: number;
  busy?: boolean;
  onConfirm: (reason: string) => void;
  onCancel: () => void;
  testId?: string;
  /** Why the last attempt with a reason failed (shown inside the dialog, which stays open). */
  error?: ReactNode;
}

/** Asks for the access reason the server may require before an audited read. */
export function ReasonDialog({
  open,
  title,
  minLength = DEFAULT_REASON_MIN_LENGTH,
  maxLength = MAX_REASON_LENGTH,
  busy = false,
  onConfirm,
  onCancel,
  testId = "reason-dialog",
  error,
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
  const reason = validReason(text, minLength, maxLength);
  const remaining = maxLength - sentLength(text);
  const tooLong = remaining < 0;
  const showError = tooLong || (touched && reason === null);
  const inputId = `${id}-reason`;
  const failureId = `${id}-failure`;
  const hasFailure = error !== undefined && error !== null && error !== false;
  const describedIds = [describedBy(inputId, true, showError), `${inputId}-count`, hasFailure ? failureId : undefined].filter(Boolean).join(" ");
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
        error={tooLong ? t("reason.tooLong", { max: maxLength }) : showError ? t("reason.tooShort", { min: minLength }) : undefined}>
        <TextArea id={inputId} value={text} rows={3} minLength={minLength} required
          aria-invalid={showError || undefined} aria-describedby={describedIds}
          data-testid={`${testId}-input`}
          onChange={(event) => setText(event.target.value)} onBlur={() => setTouched(true)} />
        <small id={`${inputId}-count`} className="muted" aria-live="polite" data-testid={`${testId}-remaining`}>
          {t("reason.remaining", { count: Math.max(0, remaining) })}
        </small>
      </Field>
      {hasFailure && <div id={failureId} data-testid={`${testId}-failure`}>{error}</div>}
    </ConfirmDialog>
  );
}
