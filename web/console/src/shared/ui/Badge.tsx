import type { HTMLAttributes, PropsWithChildren } from "react";

export type BadgeTone = "neutral" | "success" | "warning" | "danger" | "info";

export function Badge({
  children,
  tone = "neutral",
  className = "",
  ...props
}: PropsWithChildren<HTMLAttributes<HTMLSpanElement> & { tone?: BadgeTone }>) {
  return <span {...props} className={`badge badge-${tone} ${className}`.trim()}>{children}</span>;
}
