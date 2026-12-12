import type { HTMLAttributes } from "react";

export function Loading({ label, className = "", ...props }: HTMLAttributes<HTMLDivElement> & { label: string }) {
  return (
    <div {...props} className={`loading-state ${className}`.trim()} role="status" aria-busy="true">
      <span>{label}</span>
      <div className="skeleton" aria-hidden="true" />
      <div className="skeleton skeleton-short" aria-hidden="true" />
    </div>
  );
}
