import type { HTMLAttributes, ReactNode } from "react";

export function PageHeader({
  title,
  description,
  actions,
  className = "",
  ...props
}: Omit<HTMLAttributes<HTMLElement>, "title"> & { title: string; description?: ReactNode; actions?: ReactNode }) {
  return (
    <header {...props} className={`page-header ${className}`.trim()}>
      <div>
        <h1>{title}</h1>
        {description && <p className="muted">{description}</p>}
      </div>
      {actions && <div className="page-actions">{actions}</div>}
    </header>
  );
}
