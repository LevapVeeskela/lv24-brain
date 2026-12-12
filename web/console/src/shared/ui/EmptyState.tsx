import type { HTMLAttributes, ReactNode } from "react";

export function EmptyState({
  title,
  hint,
  action,
  className = "",
  ...props
}: Omit<HTMLAttributes<HTMLDivElement>, "title"> & { title: string; hint?: string; action?: ReactNode }) {
  return (
    <div {...props} className={`empty-state ${className}`.trim()}>
      <strong>{title}</strong>
      {hint && <p>{hint}</p>}
      {action && <div>{action}</div>}
    </div>
  );
}
