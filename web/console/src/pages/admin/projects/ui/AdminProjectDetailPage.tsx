import { useState } from "react";
import { observer } from "mobx-react-lite";
import { Link, useParams } from "react-router";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { formatDateTime, usePageStore } from "@/shared/lib";
import {
  Button, Card, ConfirmDialog, EmptyState, ErrorState, Field, Isolated, Loading, Notice, PageHeader, Select, Table, slot, type TableColumn,
} from "@/shared/ui";
import { isSafeSegment } from "@/entities/record";
import { PROJECT_ROLES, isProjectRole, useProjectRoleLabel, type ProjectMember, type ProjectRole, type ProjectSummary } from "@/entities/project";
import { UserDisabledBadge, UserSelect, isDisabled, knownRole, needsSuperadmin } from "@/entities/user";
import { AdminProjectDetailStore, type ProjectActionResult } from "../model/AdminProjectDetailStore";
import { INVALID_PROJECT_ADDRESS } from "../model/address";
import { ProjectAccessBadge } from "./ProjectAccessBadge";
import "./admin-projects.css";

const ROOT = routeById("admin-project-detail").testId;

/** Route `admin-project-detail`: restriction, members and project roles. */
export const AdminProjectDetailPage = observer(function AdminProjectDetailPage() {
  const { id = "" } = useParams();
  if (!isSafeSegment(id)) {
    return <div className="page admin-project-page" data-testid={ROOT}><ErrorState error={INVALID_PROJECT_ADDRESS} data-testid="admin-project-invalid-address" /></div>;
  }
  return <ProjectView key={id} id={id} />;
});

type Pending =
  | { kind: "access"; restricted: boolean }
  | { kind: "add"; userId: string; role: ProjectRole }
  | { kind: "role"; member: ProjectMember; role: ProjectRole }
  | { kind: "remove"; member: ProjectMember }
  | null;

const ProjectView = observer(function ProjectView({ id }: { id: string }) {
  const api = useApi();
  const { t } = useI18n();
  const store = usePageStore(() => new AdminProjectDetailStore(api, id), [id]);
  const [pending, setPending] = useState<Pending>(null);
  const open = (next: Pending) => {
    store.clearError();
    setPending(next);
  };
  const { project, access } = store;
  return (
    <div className="page admin-project-page" data-testid={ROOT}>
      <Link to={routeById("admin-projects").path} className="admin-project-back" data-testid="admin-project-back-link">{t("adminProjects.detail.back")}</Link>
      {project.view === "loading" && <Loading label={t("common.loading")} data-testid="admin-project-loading" />}
      {project.view === "error" && <ErrorState error={project.error} onRetry={store.load} data-testid="admin-project-error" />}
      {project.view === "ready" && project.value && (
        <>
          <PageHeader title={project.value.name} description={<code data-testid="admin-project-id">{project.value.id}</code>} />
          <AccessCard store={store} project={project.value} onToggle={(restricted) => open({ kind: "access", restricted })} />
          <section className="admin-project-section" aria-labelledby="admin-project-members-title" data-testid="admin-project-members">
            <h2 id="admin-project-members-title">{t("adminProjects.members.title")}</h2>
            <p className="muted">{t("adminProjects.members.rule")}</p>
            {access.view === "loading" && <Loading label={t("common.loading")} data-testid="admin-project-members-loading" />}
            {access.view === "error" && <ErrorState error={access.error} onRetry={access.load} data-testid="admin-project-members-error" />}
            {access.view === "ready" && (
              <>
                {store.applied !== null && store.applied !== "access" && <AppliedNotice store={store} />}
                <MembersTable store={store} dialogOpen={pending !== null} onRole={(member, role) => open({ kind: "role", member, role })} onRemove={(member) => open({ kind: "remove", member })} />
                <AddMember store={store} onAdd={async (userId, role) => {
                  // The first member is confirmed first: on an open project it restricts the project.
                  // The decision rests on a fresh read, not on what the page showed.
                  const fresh = await store.freshAccess("add");
                  if (fresh === null) return;
                  if (fresh.members.length === 0) open({ kind: "add", userId, role });
                  else void store.addMember(userId, role);
                }} />
              </>
            )}
          </section>
        </>
      )}
      {pending && project.value && <PendingDialog store={store} pending={pending} projectName={project.value.name} onClose={() => setPending(null)} />}
    </div>
  );
});

const AccessCard = observer(function AccessCard({ store, project, onToggle }: {
  store: AdminProjectDetailStore; project: ProjectSummary; onToggle: (restricted: boolean) => void;
}) {
  const { t, locale } = useI18n();
  const restricted = store.restricted;
  const failure = store.errorOf("access");
  return (
    <Card className="admin-project-access" data-testid="admin-project-access">
      <h2>{t("adminProjects.access.title")}</h2>
      <p><ProjectAccessBadge restricted={restricted} data-testid="admin-project-access-state" /></p>
      <p data-testid="admin-project-access-meaning">{t(restricted ? "adminProjects.access.restrictedMeaning" : "adminProjects.access.openMeaning")}</p>
      {project.updatedAt && <p className="muted small">{t("adminProjects.detail.updated", { at: formatDateTime(project.updatedAt, locale) })}</p>}
      <div>
        <Button variant={restricted ? "secondary" : "danger"} disabled={store.busy !== null || store.access.view !== "ready"}
          onClick={() => onToggle(!restricted)} data-testid="admin-project-access-btn">
          {t(restricted ? "adminProjects.access.reopen" : "adminProjects.access.restrict")}
        </Button>
      </div>
      {store.applied === "access" && <AppliedNotice store={store} />}
      {failure !== null && (store.reopenRefused
        ? <Notice variant="error" data-testid="admin-project-access-error" data-refusal="members">{t("adminProjects.access.reopenRefused")}</Notice>
        : <ErrorState error={failure} data-testid="admin-project-access-error" />)}
    </Card>
  );
});

/** The change was applied, but the access record could not be read again. */
const AppliedNotice = observer(function AppliedNotice({ store }: { store: AdminProjectDetailStore }) {
  const { t } = useI18n();
  if (store.applied === null) return null;
  return (
    <Notice variant="warning" data-testid="admin-project-applied-notice"
      action={<Button variant="secondary" onClick={() => { store.clearError(); void store.access.reload(); }} data-testid="admin-project-reload-btn">{t("adminProjects.reload")}</Button>}>
      {t(store.applied === "access" ? "adminProjects.access.changedReread" : "adminProjects.members.roleChangedReread")}
    </Notice>
  );
});

const MembersTable = observer(function MembersTable({ store, dialogOpen, onRole, onRemove }: {
  store: AdminProjectDetailStore; dialogOpen: boolean; onRole: (member: ProjectMember, role: ProjectRole) => void; onRemove: (member: ProjectMember) => void;
}) {
  const { t, locale } = useI18n();
  const roleLabel = useProjectRoleLabel();
  const members = store.access.value?.members ?? [];
  if (members.length === 0) {
    return <EmptyState title={t("adminProjects.members.empty")} hint={t(store.restricted ? "adminProjects.members.emptyRestricted" : "adminProjects.members.emptyOpen")} data-testid="admin-project-members-empty" />;
  }
  const name = (row: ProjectMember) => (
    <span className="admin-project-member-name">
      <Link to={`/admin/users/${encodeURIComponent(row.userId)}`} data-testid="admin-project-member-link"><bdi>{store.userName(row.userId, row.login)}</bdi></Link>
      <UserDisabledBadge disabledAt={store.userOf(row.userId)?.disabledAt ?? ""} data-testid="admin-project-member-disabled" />
    </span>
  );
  const columns: TableColumn<ProjectMember>[] = [
    { id: "name", header: t("adminProjects.members.column.user"), cell: name, hideInCard: true },
    { id: "login", header: t("adminProjects.members.column.login"), cell: (row) => <bdi>{row.login || "—"}</bdi> },
    { id: "role", header: t("adminProjects.members.column.role"), cell: (row) => <span data-testid="admin-project-member-role" data-role={row.role}>{roleLabel(row.role)}</span> },
    { id: "since", header: t("adminProjects.members.column.since"), cell: (row) => row.createdAt ? formatDateTime(row.createdAt, locale) : "—" },
  ];
  const actions = (row: ProjectMember) => {
    const target = `member:${row.userId}` as const;
    const failure = store.errorOf(target);
    return (
      <span className="admin-project-member-actions">
        <label className="sr-only" htmlFor={`admin-project-member-role-${row.userId}`}>{t("adminProjects.members.changeRole")}</label>
        <Select id={`admin-project-member-role-${row.userId}`} value={row.role} disabled={store.busy !== null} data-testid="admin-project-member-role-select"
          onChange={(event) => { if (isProjectRole(event.target.value)) onRole(row, event.target.value); }}>
          {!isProjectRole(row.role) && <option value={row.role}>{roleLabel(row.role)}</option>}
          {PROJECT_ROLES.map((role) => <option key={role} value={role}>{roleLabel(role)}</option>)}
        </Select>
        <Button variant="danger" disabled={store.busy !== null} onClick={() => onRemove(row)} data-testid="admin-project-member-remove-btn">{t("adminProjects.members.remove")}</Button>
        {failure !== null && !dialogOpen && <ErrorState error={failure} data-testid="admin-project-member-error" />}
      </span>
    );
  };
  return <Table caption={t("adminProjects.members.title")} columns={columns} rows={members} rowKey={(row) => row.userId} cardTitle={name} actions={actions} data-testid="admin-project-members-table" />;
});

const AddMember = observer(function AddMember({ store, onAdd }: { store: AdminProjectDetailStore; onAdd: (userId: string, role: ProjectRole) => Promise<void> }) {
  const { t } = useI18n();
  const roleLabel = useProjectRoleLabel();
  const [picked, setUserId] = useState("");
  const [role, setRole] = useState<ProjectRole>("member");
  // Once added, the user is a member and leaves the picker.
  const userId = store.memberIds.has(picked) ? "" : picked;
  const failure = store.errorOf("add");
  const pickedUser = userId ? store.userOf(userId) : undefined;
  return (
    <form className="admin-project-add" aria-label={t("adminProjects.add.title")} data-testid="admin-project-add-form"
      onSubmit={(event) => {
        event.preventDefault();
        if (userId) void onAdd(userId, role);
      }}>
      <Field id="admin-project-add-user" label={t("adminProjects.add.user")} hint={t("adminProjects.add.viewerHint")}
        error={store.users.view === "error" ? t("adminProjects.add.usersUnavailable") : undefined}>
        <UserSelect id="admin-project-add-user" users={store.users.value ?? []} value={userId} onChange={setUserId}
          emptyLabel={t("adminProjects.add.chooseUser")} exclude={store.memberIds} data-testid="admin-project-add-user-select"
          describe={(user) => needsSuperadmin(user.role) && knownRole(user.role) !== null
            // Administrators always have full access: a membership would add nothing.
            ? { note: t("adminProjects.add.adminNote"), disabled: true }
            : user.role === "viewer" ? { note: t("adminProjects.add.viewerNote") } : undefined} />
      </Field>
      {pickedUser && isDisabled(pickedUser) && <Notice variant="info" data-testid="admin-project-add-disabled-hint">{t("adminProjects.add.disabledHint")}</Notice>}
      <Field id="admin-project-add-role" label={t("adminProjects.add.role")}>
        <Select id="admin-project-add-role" value={role} data-testid="admin-project-add-role-select"
          onChange={(event) => { if (isProjectRole(event.target.value)) setRole(event.target.value); }}>
          {PROJECT_ROLES.map((item) => <option key={item} value={item}>{roleLabel(item)}</option>)}
        </Select>
      </Field>
      <Button type="submit" variant="primary" disabled={!userId || store.busy !== null} data-testid="admin-project-add-btn">{t("adminProjects.add.submit")}</Button>
      {failure !== null && <ErrorState error={failure} data-testid="admin-project-add-error" />}
    </form>
  );
});

const PendingDialog = observer(function PendingDialog({ store, pending, projectName, onClose }: {
  store: AdminProjectDetailStore; pending: NonNullable<Pending>; projectName: string; onClose: () => void;
}) {
  const { t } = useI18n();
  const roleLabel = useProjectRoleLabel();
  // A real failure keeps the dialog open with its error; an applied change closes it (the page says if the re-read failed).
  const run = (call: () => Promise<ProjectActionResult>) => void call().then((result) => { if (result !== "failed") onClose(); });
  const common = { open: true, cancelLabel: t("common.cancel"), busy: store.busy !== null, onCancel: onClose, cancelTestId: "admin-project-dialog-cancel-btn" };
  switch (pending.kind) {
    case "access":
      return (
        <ConfirmDialog {...common} danger={pending.restricted} data-testid="admin-project-access-dialog" confirmTestId="admin-project-access-confirm-btn"
          title={<Isolated text={t(pending.restricted ? "adminProjects.access.restrictTitle" : "adminProjects.access.reopenTitle", { name: slot(0) })} values={[projectName]} />}
          confirmLabel={t(pending.restricted ? "adminProjects.access.restrict" : "adminProjects.access.reopen")}
          onConfirm={() => run(() => store.setRestricted(pending.restricted))}>
          <p data-testid="admin-project-access-consequence">{t(pending.restricted ? "adminProjects.access.restrictConsequence" : "adminProjects.access.reopenConsequence")}</p>
          <p>{t("adminProjects.access.undo")}</p>
          {store.errorOf("access") !== null && (store.reopenRefused
            ? <Notice variant="error" data-testid="admin-project-access-dialog-error">{t("adminProjects.access.reopenRefused")}</Notice>
            : <ErrorState error={store.errorOf("access")} data-testid="admin-project-access-dialog-error" />)}
        </ConfirmDialog>
      );
    case "add":
      return (
        <ConfirmDialog {...common} danger={!store.restricted} data-testid="admin-project-add-dialog" confirmTestId="admin-project-add-confirm-btn"
          title={<Isolated text={t(store.restricted ? "adminProjects.add.firstTitle" : "adminProjects.add.restrictTitle", { name: slot(0) })} values={[store.userName(pending.userId)]} />}
          confirmLabel={t("adminProjects.add.submit")}
          onConfirm={() => run(() => store.addMember(pending.userId, pending.role))}>
          <p data-testid="admin-project-add-consequence">{t(store.restricted ? "adminProjects.add.firstConsequence" : "adminProjects.add.restrictConsequence")}</p>
          <p>{t("adminProjects.add.asRole", { role: roleLabel(pending.role) })}</p>
          {store.errorOf("add") !== null && <ErrorState error={store.errorOf("add")} data-testid="admin-project-add-dialog-error" />}
        </ConfirmDialog>
      );
    case "role":
      return (
        <ConfirmDialog {...common} data-testid="admin-project-role-dialog" confirmTestId="admin-project-role-confirm-btn"
          title={<Isolated text={t("adminProjects.members.roleTitle", { name: slot(0) })} values={[store.userName(pending.member.userId, pending.member.login)]} />}
          confirmLabel={t("adminProjects.members.roleConfirm")}
          onConfirm={() => run(() => store.changeMemberRole(pending.member.userId, pending.role))}>
          <p data-testid="admin-project-role-consequence">{t("adminProjects.members.roleConsequence", { from: roleLabel(pending.member.role), to: roleLabel(pending.role) })}</p>
          <p className="muted">{t("adminProjects.members.rule")}</p>
          {store.errorOf(`member:${pending.member.userId}`) !== null && <ErrorState error={store.errorOf(`member:${pending.member.userId}`)} data-testid="admin-project-role-dialog-error" />}
        </ConfirmDialog>
      );
    case "remove":
      return (
        <ConfirmDialog {...common} danger data-testid="admin-project-remove-dialog" confirmTestId="admin-project-remove-confirm-btn"
          title={<Isolated text={t("adminProjects.members.removeTitle", { name: slot(0) })} values={[store.userName(pending.member.userId, pending.member.login)]} />}
          confirmLabel={t("adminProjects.members.remove")}
          onConfirm={() => run(() => store.removeMember(pending.member.userId))}>
          <p data-testid="admin-project-remove-consequence">{t("adminProjects.members.removeConsequence")}</p>
          {store.errorOf(`member:${pending.member.userId}`) !== null && <ErrorState error={store.errorOf(`member:${pending.member.userId}`)} data-testid="admin-project-remove-dialog-error" />}
        </ConfirmDialog>
      );
  }
});
