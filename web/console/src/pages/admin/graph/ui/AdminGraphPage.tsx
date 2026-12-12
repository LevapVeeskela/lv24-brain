import { useEffect, useId, useState } from "react";
import { observer } from "mobx-react-lite";
import { useSearchParams } from "react-router";
import { useApi } from "@/shared/api";
import { useSession } from "@/entities/session";
import { routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { usePageStore } from "@/shared/lib";
import { Button, ErrorState, Field, Input, Notice, PageHeader, ReasonDialog, Select } from "@/shared/ui";
import { GraphWidget, paramsFromQuery, queryFromParams, type GraphQuery } from "@/widgets/graph";
import { AdminGraphStore, type ScopeKind } from "../model/AdminGraphStore";
import "./admin-graph.css";

const ROOT = routeById("admin-graph").testId;
const SCOPE_KINDS: readonly ScopeKind[] = ["org", "project", "user"];

/**
 * The organisation graph (admin): the graph widget with a scope switch.
 * Every admin graph read writes rows into the access logs of the users whose
 * private items it returns; another user's graph also writes a graph row,
 * so it is opened only by the explicit "Show this user's graph" button.
 * The page says so before and after, and asks for a reason when the server
 * requires one.
 */
export const AdminGraphPage = observer(function AdminGraphPage() {
  const api = useApi();
  const session = useSession();
  const [params, setParams] = useSearchParams();
  const { t } = useI18n();
  const store = usePageStore(() => new AdminGraphStore(api, queryFromParams(params), () => session.principal?.id ?? ""));
  const search = params.toString();
  useEffect(() => store.syncFrom(queryFromParams(new URLSearchParams(search))), [store, search]);
  const [asking, setAsking] = useState(false);
  const [reasonError, setReasonError] = useState<unknown>(null);
  const write = (query: GraphQuery) => setParams(paramsFromQuery(query), { replace: true });
  const graph = store.graph;
  const scopedUser = store.scopedUser;
  const loadedUser = store.userGraphShown;
  const confirm = async (reason: string) => {
    setReasonError(null);
    await graph.readWithReason(reason);
    // A failure of the read itself (audit unavailable, reason refused) is shown in the dialog, which stays open.
    if (graph.graph.view === "error" && !graph.reasonRequired) setReasonError(graph.graph.error);
    else setAsking(false);
  };
  return (
    <div className="page" data-testid={ROOT}>
      <PageHeader title={t("graph.admin.title")} description={t("graph.admin.description")} />
      <ScopeSwitch store={store} onChange={() => write(graph.query)} />
      {store.ownGraph && <Notice variant="info" data-testid="graph-own-graph">{t("graph.admin.ownGraph")}</Notice>}
      {graph.held && scopedUser && (
        <Notice variant="info" data-testid="graph-audit-gate"
          action={<Button variant="primary" onClick={() => void graph.confirmScope()} data-testid="graph-audit-gate-btn">
            {t("graph.admin.showUserGraph")}</Button>}>
          {t("graph.admin.auditGate", { name: scopedUser.name })}
        </Notice>
      )}
      {store.userScope && !graph.held && !loadedUser && (
        <Notice variant="info" data-testid="graph-audit-notice">{t("graph.admin.auditBefore")}</Notice>
      )}
      {loadedUser && scopedUser && (
        <Notice variant="info" data-testid="graph-audit-recorded">{t("graph.admin.auditAfter", { name: scopedUser.name })}</Notice>
      )}
      {store.scopeKind !== "user" && (
        <Notice variant="info" data-testid="graph-audit-org">{t("graph.admin.auditOthers")}</Notice>
      )}
      {!graph.held && <GraphWidget store={graph} onQueryChange={write} onReasonRequired={() => setAsking(true)} />}
      <ReasonDialog open={asking} testId="graph-reason-dialog" busy={asking && graph.graph.view === "loading"}
        error={reasonError ? <ErrorState error={reasonError} data-testid="graph-reason-dialog-error" /> : undefined}
        onCancel={() => {
          setAsking(false);
          setReasonError(null);
        }}
        onConfirm={(reason) => void confirm(reason)} />
    </div>
  );
});

const ScopeSwitch = observer(function ScopeSwitch({ store, onChange }: { store: AdminGraphStore; onChange: () => void }) {
  const { t } = useI18n();
  const id = useId();
  const [typed, setTyped] = useState("");
  const users = store.users;
  const projects = store.projects.value ?? [];
  const apply = (change: () => void) => {
    change();
    onChange();
  };
  return (
    <form className="graph-scope" aria-label={t("graph.admin.scope")} data-testid="graph-scope"
      onSubmit={(event) => {
        event.preventDefault();
        if (typed.trim()) apply(() => store.setScopeId(typed));
      }}>
      <fieldset className="graph-scope-kinds" data-testid="graph-scope-kinds">
        <legend>{t("graph.admin.scope")}</legend>
        {SCOPE_KINDS.map((kind) => (
          <label key={kind} className="graph-check">
            <input type="radio" name={`${id}-scope`} value={kind} checked={store.scopeKind === kind}
              data-testid={`graph-scope-${kind}-radio`} onChange={() => apply(() => store.setScopeKind(kind))} />
            {t(`graph.admin.scope.${kind}`)}
          </label>
        ))}
      </fieldset>
      {store.scopeKind === "project" && (
        <Field id={`${id}-project`} label={t("graph.admin.project")}>
          <Select id={`${id}-project`} value={store.scopeId} data-testid="graph-scope-project-select"
            onChange={(event) => apply(() => store.setScopeId(event.target.value))}>
            <option value="">{t("graph.admin.choose")}</option>
            {projects.map((project) => <option key={project.id} value={project.id}>{project.name}</option>)}
          </Select>
        </Field>
      )}
      {store.scopeKind === "user" && users.view === "ready" && (
        <Field id={`${id}-user`} label={t("graph.admin.user")}>
          <Select id={`${id}-user`} value={store.scopeId} data-testid="graph-scope-user-select"
            onChange={(event) => apply(() => store.setScopeId(event.target.value))}>
            <option value="">{t("graph.admin.choose")}</option>
            {(users.value ?? []).map((user) => <option key={user.id} value={user.id}>{user.name} ({user.login})</option>)}
          </Select>
        </Field>
      )}
      {store.scopeKind === "user" && users.view === "error" && (
        <>
          {/* No user list for this role: the id is typed instead. */}
          <Field id={`${id}-user-id`} label={t("graph.admin.userId")} hint={t("graph.admin.userIdHint")}>
            <Input id={`${id}-user-id`} value={typed} autoComplete="off" data-testid="graph-scope-user-input"
              aria-describedby={`${id}-user-id-hint`} onChange={(event) => setTyped(event.target.value)} />
          </Field>
          <Button type="submit" data-testid="graph-scope-user-apply-btn">{t("graph.admin.show")}</Button>
        </>
      )}
    </form>
  );
});
