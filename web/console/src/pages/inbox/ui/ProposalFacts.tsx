import { useI18n, type MessageKey } from "@/shared/i18n";
import { safeExternalHref } from "@/shared/lib";
import { Badge } from "@/shared/ui";
import { KindBadge, RecordLink, isRecordKind } from "@/entities/record";
import { MEMORY_RULE, recordKindOfId, type Proposal, type ProposalCitation, type ProposalStatus } from "@/entities/proposal";

const STATUS_KEY: Readonly<Record<ProposalStatus, MessageKey>> = {
  pending: "inbox.status.pending", stale: "inbox.status.stale", promoted: "inbox.status.promoted", dismissed: "inbox.status.dismissed",
};
const STATUS_TONE = { pending: "info", stale: "warning", promoted: "success", dismissed: "neutral" } as const;

export function ProposalKindBadge({ proposal }: { proposal: Proposal }) {
  const { t } = useI18n();
  return isRecordKind(proposal.kind) ? <KindBadge kind={proposal.kind} /> : <Badge tone="neutral">{t("inbox.kind.idea")}</Badge>;
}

export function ProposalStatusBadge({ status }: { status: ProposalStatus }) {
  const { t } = useI18n();
  return <Badge tone={STATUS_TONE[status]} data-status={status}>{t(STATUS_KEY[status])}</Badge>;
}

/** Why it was proposed: the rule, its confidence, and a near-duplicate the digest found. */
export function ProposalWhy({ proposal }: { proposal: Proposal }) {
  const { t, locale } = useI18n();
  const duplicateKind = recordKindOfId(proposal.nearDuplicateOf);
  const rule = proposal.rule === MEMORY_RULE ? t("inbox.rule.memory") : proposal.rule;
  return (
    <div className="inbox-why" data-testid="inbox-why">
      <p>
        <span className="muted">{t("inbox.why")}</span>{" "}
        {rule ? t("inbox.whyRule", { rule }) : t("inbox.whyNoRule")}
        {" · "}
        {t("inbox.confidence", { value: new Intl.NumberFormat(locale, { style: "percent", maximumFractionDigits: 0 }).format(proposal.confidence) })}
      </p>
      {proposal.nearDuplicateOf && (
        <p data-testid="inbox-near-duplicate">
          {t("inbox.nearDuplicate")}{" "}
          {duplicateKind
            ? <RecordLink kind={duplicateKind} id={proposal.nearDuplicateOf} title={proposal.nearDuplicateOf} />
            : <code>{proposal.nearDuplicateOf}</code>}
        </p>
      )}
    </div>
  );
}

/** A citation link, only for a URL `safeExternalHref` accepts; otherwise its text. */
function CitationLink({ citation }: { citation: ProposalCitation }) {
  const href = safeExternalHref(citation.url);
  const label = citation.title || citation.externalId || citation.itemKey || citation.url;
  return href
    ? <a href={href} target="_blank" rel="noopener noreferrer" data-testid="inbox-citation-link">{label}</a>
    : <span>{label}</span>;
}

/** Where it came from: the connection and item, and the cited source items. */
export function ProposalSource({ proposal, all = false }: { proposal: Proposal; all?: boolean }) {
  const { t } = useI18n();
  const citations = all ? proposal.citations : proposal.citations.slice(0, 1);
  return (
    <div className="inbox-source" data-testid="inbox-source">
      <p>
        <span className="muted">{t("inbox.source")}</span>{" "}
        {proposal.connectionId ? t("inbox.sourceItem", { connection: proposal.connectionId, item: proposal.externalId || "—" }) : "—"}
      </p>
      {citations.length > 0 && (
        <ul className="inbox-citations">
          {citations.map((citation, index) => <li key={`${citation.url}-${citation.externalId}-${index}`}><CitationLink citation={citation} /></li>)}
        </ul>
      )}
      {!all && proposal.citations.length > 1 && (
        <p className="muted">{t("inbox.moreCitations", { count: proposal.citations.length - 1 })}</p>
      )}
    </div>
  );
}
