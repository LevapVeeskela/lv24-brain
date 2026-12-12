import type { HTMLAttributes, PropsWithChildren, ReactNode } from "react";
import { InlineError } from "./InlineError";

/** Pass `${id}-hint` / `${id}-error` to the control's aria-describedby. */
export function Field({
  id,
  label,
  hint,
  error,
  required,
  children,
  className = "",
  ...props
}: PropsWithChildren<HTMLAttributes<HTMLDivElement> & {
  id: string; label: string; hint?: ReactNode; error?: string; required?: boolean;
}>) {
  return (
    <div {...props} className={`field ${className}`.trim()}>
      <label htmlFor={id}>{label}{required && <span className="required" aria-hidden="true">*</span>}</label>
      {children}
      {hint && <small id={`${id}-hint`}>{hint}</small>}
      {error && <InlineError id={`${id}-error`}>{error}</InlineError>}
    </div>
  );
}

export function FormRow({ children }: PropsWithChildren) {
  return <div className="form-grid">{children}</div>;
}

/** The ids a control inside `Field` lists in aria-describedby. */
export function describedBy(id: string, hint: boolean, error: boolean): string | undefined {
  const ids = [hint ? `${id}-hint` : "", error ? `${id}-error` : ""].filter(Boolean);
  return ids.length > 0 ? ids.join(" ") : undefined;
}
