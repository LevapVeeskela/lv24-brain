import type { MessageKey } from "@/shared/i18n";
import { ownValue } from "@/shared/lib";

/**
 * Labels of the audit actions the server writes (the action constants and
 * entity-change actions in internal/**). Filtering still uses the raw id;
 * an action not listed here (a newer server, `<kind>.review`,
 * `<kind>.visibility`) shows its raw id.
 */
const ACTION_LABEL: Record<string, MessageKey> = {
  "auth.login.succeeded": "adminAudit.actionName.auth.login.succeeded",
  "auth.login.failed": "adminAudit.actionName.auth.login.failed",
  "auth.login.rate_limited": "adminAudit.actionName.auth.login.rate_limited",
  "auth.logout": "adminAudit.actionName.auth.logout",
  "auth.refresh.reused": "adminAudit.actionName.auth.refresh.reused",
  "auth.oidc.login": "adminAudit.actionName.auth.oidc.login",
  "auth.oidc.linked": "adminAudit.actionName.auth.oidc.linked",
  "auth.oidc.signup": "adminAudit.actionName.auth.oidc.signup",
  "auth.oidc.refused": "adminAudit.actionName.auth.oidc.refused",
  "auth.token.created": "adminAudit.actionName.auth.token.created",
  "auth.token.revoked": "adminAudit.actionName.auth.token.revoked",
  "auth.password.changed": "adminAudit.actionName.auth.password.changed",
  "auth.password.failed": "adminAudit.actionName.auth.password.failed",
  "auth.sessions.revoked": "adminAudit.actionName.auth.sessions.revoked",
  "auth.device.approved": "adminAudit.actionName.auth.device.approved",
  "auth.device.denied": "adminAudit.actionName.auth.device.denied",
  "auth.device.lookup": "adminAudit.actionName.auth.device.lookup",
  "auth.device.redeem_refused": "adminAudit.actionName.auth.device.redeem_refused",
  "auth.device.unknown_code": "adminAudit.actionName.auth.device.unknown_code",
  "user.create": "adminAudit.actionName.user.create",
  "user.update": "adminAudit.actionName.user.update",
  "user.password": "adminAudit.actionName.user.password",
  "user.oidc": "adminAudit.actionName.user.oidc",
  "user.delete": "adminAudit.actionName.user.delete",
  "user.disable": "adminAudit.actionName.user.disable",
  "user.enable": "adminAudit.actionName.user.enable",
  "user.superadmin_promoted": "adminAudit.actionName.user.superadmin_promoted",
  "machine.enrolled": "adminAudit.actionName.machine.enrolled",
  "machine.renamed": "adminAudit.actionName.machine.renamed",
  "machine.revoked": "adminAudit.actionName.machine.revoked",
  "machine.owned_refused": "adminAudit.actionName.machine.owned_refused",
  "machine.revoked_refused": "adminAudit.actionName.machine.revoked_refused",
  "project.create": "adminAudit.actionName.project.create",
  "project.update": "adminAudit.actionName.project.update",
  "project.put": "adminAudit.actionName.project.put",
  "project.delete": "adminAudit.actionName.project.delete",
  "project.access.opened": "adminAudit.actionName.project.access.opened",
  "project.access.restricted": "adminAudit.actionName.project.access.restricted",
  "project.member.added": "adminAudit.actionName.project.member.added",
  "project.member.removed": "adminAudit.actionName.project.member.removed",
  "project.member.updated": "adminAudit.actionName.project.member.updated",
  "note.create": "adminAudit.actionName.note.create",
  "note.update": "adminAudit.actionName.note.update",
  "note.delete": "adminAudit.actionName.note.delete",
  "decision.create": "adminAudit.actionName.decision.create",
  "decision.update": "adminAudit.actionName.decision.update",
  "decision.delete": "adminAudit.actionName.decision.delete",
  "attempt.create": "adminAudit.actionName.attempt.create",
  "attempt.update": "adminAudit.actionName.attempt.update",
  "attempt.delete": "adminAudit.actionName.attempt.delete",
  "handoff.create": "adminAudit.actionName.handoff.create",
  "handoff.delete": "adminAudit.actionName.handoff.delete",
  "state.put": "adminAudit.actionName.state.put",
  "proposal.promote": "adminAudit.actionName.proposal.promote",
  "record.visibility.changed": "adminAudit.actionName.record.visibility.changed",
  "knowledge.redacted": "adminAudit.actionName.knowledge.redacted",
  "connector_run.start": "adminAudit.actionName.connector_run.start",
  "connector_run.finish": "adminAudit.actionName.connector_run.finish",
  "connector_run.delete": "adminAudit.actionName.connector_run.delete",
  "connector.local_only.denied": "adminAudit.actionName.connector.local_only.denied",
  "search.raw.denied": "adminAudit.actionName.search.raw.denied",
  "settings.changed": "adminAudit.actionName.settings.changed",
  "exchange.export": "adminAudit.actionName.exchange.export",
  "exchange.import": "adminAudit.actionName.exchange.import",
  "audit.csv_exported": "adminAudit.actionName.audit.csv_exported",
  "dataset.create": "adminAudit.actionName.dataset.create",
  "dataset.cancel": "adminAudit.actionName.dataset.cancel",
  "dataset.delete": "adminAudit.actionName.dataset.delete",
  "dataset.download": "adminAudit.actionName.dataset.download",
  "dataset.list_all": "adminAudit.actionName.dataset.list_all",
  "dataset.consent": "adminAudit.actionName.dataset.consent",
};

/** The labelled actions; read by the tests that keep this list and the server's constants in step. */
export const AUDIT_ACTIONS: readonly string[] = Object.keys(ACTION_LABEL);

export function auditActionLabel(action: string): MessageKey | undefined {
  return ownValue(ACTION_LABEL, action);
}
