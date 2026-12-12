import type { HTMLAttributes } from "react";
import { Link } from "react-router";
import { useI18n } from "@/shared/i18n";
import { Badge } from "@/shared/ui";
import { RECORD_KIND_META, recordPath } from "../lib/kinds";
import { VISIBILITY_META } from "../lib/visibility";
import type { RecordKind, Visibility } from "../model/types";

/** The kind of a record as a coloured badge. */
export function KindBadge({ kind, ...props }: HTMLAttributes<HTMLSpanElement> & { kind: RecordKind }) {
  const { t } = useI18n();
  const meta = RECORD_KIND_META[kind];
  return <Badge {...props} tone={meta.tone} data-kind={kind}>{t(meta.labelKey)}</Badge>;
}

/** Who may read a record, as a badge with the meaning as its accessible description. */
export function VisibilityBadge({ visibility, ...props }: HTMLAttributes<HTMLSpanElement> & { visibility: Visibility }) {
  const { t } = useI18n();
  const meta = VISIBILITY_META[visibility];
  return (
    <Badge {...props} tone={meta.tone} data-visibility={visibility} title={t(meta.meaningKey)}>
      {t(meta.labelKey)}
    </Badge>
  );
}

/** A link to a record's detail page; the text is the title, or the id when the title is empty. */
export function RecordLink({ kind, id, title, ...props }: Omit<HTMLAttributes<HTMLAnchorElement>, "title"> & { kind: RecordKind; id: string; title: string }) {
  return <Link {...props} to={recordPath(kind, id)}>{title || id}</Link>;
}
