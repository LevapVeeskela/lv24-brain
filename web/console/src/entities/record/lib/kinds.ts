import type { BadgeTone } from "@/shared/ui";
import type { MessageKey } from "@/shared/i18n";
import { RECORD_KINDS, type RecordKind } from "../model/types";

export interface RecordKindMeta {
  /** Singular label ("Note"). */
  labelKey: MessageKey;
  /** Plural label for lists and filters ("Notes"). */
  pluralKey: MessageKey;
  /** Badge tone of the kind. */
  tone: BadgeTone;
  /**
   * The design token (CSS custom property of app/styles) that colours the
   * kind wherever it is drawn (badges, graph nodes, legends):
   * `var(${colorToken})`.
   */
  colorToken: `--${string}`;
}

/** Labels and colours of the record kinds; the graph and every list use these. */
export const RECORD_KIND_META: Readonly<Record<RecordKind, RecordKindMeta>> = {
  note: { labelKey: "record.kind.note", pluralKey: "record.kinds.note", tone: "info", colorToken: "--info" },
  decision: { labelKey: "record.kind.decision", pluralKey: "record.kinds.decision", tone: "success", colorToken: "--accent" },
  attempt: { labelKey: "record.kind.attempt", pluralKey: "record.kinds.attempt", tone: "warning", colorToken: "--warning" },
  handoff: { labelKey: "record.kind.handoff", pluralKey: "record.kinds.handoff", tone: "neutral", colorToken: "--text-muted" },
};

export { RECORD_KINDS };

/** The console path of a record's detail page. */
export function recordPath(kind: RecordKind, id: string): string {
  return `/knowledge/${encodeURIComponent(kind)}/${encodeURIComponent(id)}`;
}
