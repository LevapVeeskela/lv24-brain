import type { ComponentPropsWithRef, ReactNode } from "react";

export type ButtonVariant = "primary" | "secondary" | "ghost" | "link" | "danger";

export function Button({
  variant = "secondary",
  className = "",
  type = "button",
  loading = false,
  disabled,
  icon,
  children,
  ...props
}: ComponentPropsWithRef<"button"> & {
  variant?: ButtonVariant;
  loading?: boolean;
  icon?: ReactNode;
}) {
  const classes = ["btn", `btn-${variant}`, className].filter(Boolean).join(" ");
  return (
    <button {...props} type={type} className={classes}
      disabled={disabled || loading} aria-busy={loading || props["aria-busy"] || undefined}>
      {loading ? <span className="button-progress" aria-hidden="true" /> : icon}
      {children}
    </button>
  );
}
