import { observer } from "mobx-react-lite";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { usePageStore } from "@/shared/lib";
import { Field, PageHeader } from "@/shared/ui";
import { UserSelect } from "@/entities/user";
import { SessionsBrowser, type UserFilterSlot } from "@/widgets/sessions-list";
import { AdminSessionsStore } from "../model/AdminSessionsStore";

const ROOT = routeById("admin-sessions").testId;

/**
 * Route `admin-sessions`: every user's sessions with a user filter. Listing
 * other users' sessions is an audited read, so the list waits until the
 * admin chooses to show it.
 */
export const AdminSessionsPage = observer(function AdminSessionsPage() {
  const api = useApi();
  const { t } = useI18n();
  const store = usePageStore(() => new AdminSessionsStore(api), []);
  const slot: UserFilterSlot = {
    render: (value, onChange) => (
      <Field id="admin-sessions-user" label={t("adminSessions.filter.user")}
        error={store.users.view === "error" ? t("adminSessions.filter.usersUnavailable") : undefined}>
        <UserSelect id="admin-sessions-user" users={store.users.value ?? []} value={value} onChange={onChange}
          emptyLabel={t("adminSessions.filter.anyUser")} data-testid="admin-sessions-user-select" />
      </Field>
    ),
    userName: store.userName,
  };
  return (
    <div className="page admin-sessions-page" data-testid={ROOT}>
      <PageHeader title={t("adminSessions.title")} description={t("adminSessions.description")} />
      <SessionsBrowser userFilter={slot} auditGate />
    </div>
  );
});
