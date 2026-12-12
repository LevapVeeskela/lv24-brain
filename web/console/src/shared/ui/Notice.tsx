import type { HTMLAttributes, PropsWithChildren, ReactNode } from "react";

export function Notice({
  variant,
  children,
  action,
  className = "",
  ...props
}: PropsWithChildren<HTMLAttributes<HTMLDivElement> & {
  variant: "info" | "warning" | "error";
  action?: ReactNode;
}>) {
  return (
    <div {...props} className={`notice ${variant} ${className}`.trim()} role={variant === "error" ? "alert" : "status"}>
      {children}
      {action}
    </div>
  );
}
