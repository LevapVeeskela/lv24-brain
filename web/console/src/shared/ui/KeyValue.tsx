import type { HTMLAttributes, ReactNode } from "react";

export interface KeyValueItem {
  label: string;
  value: ReactNode;
  testId?: string;
}

export function KeyValue({ items, className = "", ...props }: HTMLAttributes<HTMLDListElement> & { items: readonly KeyValueItem[] }) {
  return (
    <dl {...props} className={`key-value ${className}`.trim()}>
      {items.map((item) => (
        <div key={item.label} className="key-value-row" data-testid={item.testId}>
          <dt>{item.label}</dt>
          <dd>{item.value}</dd>
        </div>
      ))}
    </dl>
  );
}
