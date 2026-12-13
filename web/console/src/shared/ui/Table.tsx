import type { HTMLAttributes, ReactNode } from "react";
import { useI18n } from "../i18n";
import { useBreakpoint } from "../lib/useBreakpoint";
import type { Breakpoint } from "../config/breakpoints";

export interface TableColumn<Row> {
  id: string;
  header: string;
  cell: (row: Row) => ReactNode;
  /** Hidden from the card layout (e.g. a column already used as the card title). */
  hideInCard?: boolean;
}

export interface TableProps<Row> extends Omit<HTMLAttributes<HTMLDivElement>, "children"> {
  caption: string;
  columns: readonly TableColumn<Row>[];
  rows: readonly Row[];
  rowKey: (row: Row) => string;
  /** Per-row actions: the last table column, or the card footer. */
  actions?: (row: Row) => ReactNode;
  /** Column used as the card heading under the tablet breakpoint. */
  cardTitle?: (row: Row) => ReactNode;
  /** `data-testid` of every row (the `<tr>`, or the card's `<li>`). */
  rowTestId?: string;
  /** Forces a layout (tests, print); by default it follows the breakpoint. */
  layout?: "table" | "cards";
}

export function tableLayoutFor(breakpoint: Breakpoint): "table" | "cards" {
  return breakpoint === "phone" ? "cards" : "table";
}

/**
 * Data table that renders as "label: value" cards with actions under the
 * tablet breakpoint (spec §7). `data-testid` is forwarded to the root.
 */
export function Table<Row>({
  caption,
  columns,
  rows,
  rowKey,
  actions,
  cardTitle,
  layout,
  rowTestId,
  className = "",
  ...props
}: TableProps<Row>) {
  const { t } = useI18n();
  const breakpoint = useBreakpoint();
  const mode = layout ?? tableLayoutFor(breakpoint);
  if (mode === "cards") {
    return (
      <div {...props} className={`table-cards ${className}`.trim()} data-layout="cards">
        <ul className="table-card-list" aria-label={caption}>
          {rows.map((row) => (
            <li key={rowKey(row)} className="table-card" data-testid={rowTestId}>
              {cardTitle && <div className="table-card-title">{cardTitle(row)}</div>}
              <dl className="table-card-fields">
                {columns.filter((column) => !column.hideInCard).map((column) => (
                  <div key={column.id} className="table-card-field">
                    <dt>{column.header}</dt>
                    <dd>{column.cell(row)}</dd>
                  </div>
                ))}
              </dl>
              {actions && <div className="table-card-actions">{actions(row)}</div>}
            </li>
          ))}
        </ul>
      </div>
    );
  }
  return (
    <div {...props} className={`table-wrap ${className}`.trim()} data-layout="table">
      <table className="data-table">
        <caption className="sr-only">{caption}</caption>
        <thead>
          <tr>
            {columns.map((column) => <th key={column.id} scope="col">{column.header}</th>)}
            {actions && <th scope="col"><span className="sr-only">{t("common.actions")}</span></th>}
          </tr>
        </thead>
        <tbody>
          {rows.map((row) => (
            <tr key={rowKey(row)} data-testid={rowTestId}>
              {columns.map((column) => <td key={column.id}>{column.cell(row)}</td>)}
              {actions && <td className="row-actions">{actions(row)}</td>}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
