import { useEffect, useId, useLayoutEffect, useRef } from "react";
import { observer } from "mobx-react-lite";
import { useI18n } from "@/shared/i18n";
import { formatDateTime, restoreFocusIfConnected, useBreakpoint } from "@/shared/lib";
import { Button, ErrorState, Loading } from "@/shared/ui";
import type { Proposal } from "@/entities/proposal";
import type { InboxStore } from "../model/InboxStore";
import { ProposalKindBadge, ProposalSource, ProposalStatusBadge, ProposalWhy } from "./ProposalFacts";
import { UntrustedMarkdown } from "./UntrustedMarkdown";

/**
 * The full proposal (GET /v1/proposals/{id}) in a modal dialog, full-screen
 * on phones. The row is shown at once; the full read replaces it when it
 * arrives. Escape and Close return focus to the control that opened it.
 */
export const ProposalDetailDialog = observer(function ProposalDetailDialog({ store }: { store: InboxStore }) {
  const open = store.detailOf !== null;
  const returnTo = useRef<HTMLElement | null>(null);
  // A layout effect: it records the opener before the dialog moves focus into itself.
  useLayoutEffect(() => {
    if (!open) return undefined;
    const active = document.activeElement;
    returnTo.current = active instanceof HTMLElement && active !== document.body ? active : null;
    return () => {
      const target = returnTo.current;
      returnTo.current = null;
      restoreFocusIfConnected(target);
    };
  }, [open]);
  return open ? <DetailDialog store={store} /> : null;
});

const DetailDialog = observer(function DetailDialog({ store }: { store: InboxStore }) {
  const { t } = useI18n();
  const titleId = useId();
  const dialog = useRef<HTMLDialogElement>(null);
  const fullScreen = useBreakpoint() === "phone";
  useEffect(() => {
    const element = dialog.current;
    if (element && !element.open && typeof element.showModal === "function") element.showModal();
    element?.querySelector<HTMLElement>(`[id="${CSS.escape(titleId)}"]`)?.focus();
    return () => {
      if (element?.open) element.close();
    };
  }, [titleId]);
  const detail = store.detail;
  const shown = detail?.value ?? store.detailOf;
  if (!shown) return null;
  return (
    <dialog ref={dialog} className={`dialog inbox-detail-dialog${fullScreen ? " dialog-fullscreen" : ""}`} aria-labelledby={titleId}
      aria-modal="true" data-testid="inbox-detail-dialog"
      onCancel={(event) => {
        event.preventDefault();
        store.closeDetail();
      }}>
      <div className="dialog-body">
        <div className="inbox-card-badges">
          <ProposalKindBadge proposal={shown} />
          <ProposalStatusBadge status={shown.status} />
        </div>
        <h2 id={titleId} tabIndex={-1}>{shown.title || shown.id}</h2>
        {detail?.view === "loading" && <Loading label={t("common.loading")} data-testid="inbox-detail-loading" />}
        {detail?.view === "error" && <ErrorState error={detail.error} onRetry={detail.load} data-testid="inbox-detail-error" />}
        <DetailBody proposal={shown} />
        <div className="dialog-actions">
          <Button variant="secondary" onClick={store.closeDetail} data-testid="inbox-detail-close-btn">{t("common.close")}</Button>
        </div>
      </div>
    </dialog>
  );
});

function DetailBody({ proposal }: { proposal: Proposal }) {
  const { t, locale } = useI18n();
  return (
    <div className="inbox-detail" data-testid="inbox-detail-body">
      {proposal.body && <UntrustedMarkdown body={proposal.body} />}
      {proposal.sections.map((section, index) => (
        <section key={`${section.heading}-${index}`} className="inbox-detail-section">
          <h3>{section.heading}</h3>
          {section.body && <UntrustedMarkdown body={section.body} />}
        </section>
      ))}
      <ProposalWhy proposal={proposal} />
      <ProposalSource proposal={proposal} all />
      <dl className="inbox-detail-facts">
        <div><dt>{t("inbox.fact.created")}</dt><dd>{formatDateTime(proposal.createdAt, locale)}</dd></div>
        <div><dt>{t("inbox.fact.updated")}</dt><dd>{formatDateTime(proposal.updatedAt, locale)}</dd></div>
        {proposal.snoozedUntil && <div><dt>{t("inbox.fact.snoozed")}</dt><dd>{formatDateTime(proposal.snoozedUntil, locale)}</dd></div>}
        <div><dt>{t("inbox.fact.id")}</dt><dd><code>{proposal.id}</code></dd></div>
      </dl>
    </div>
  );
}
