import { Select } from "@/shared/ui";
import { userLabel, type User } from "../api/userApi";

export interface UserSelectProps {
  id: string;
  users: readonly User[];
  value: string;
  onChange: (userId: string) => void;
  /** The empty choice ("every user", "choose a user"); without it a user must be chosen. */
  emptyLabel?: string;
  disabled?: boolean;
  /** Users not offered (e.g. a project's members). */
  exclude?: ReadonlySet<string>;
  /** Optional per-user note shown after the name (e.g. "already has access"), and whether the user may be chosen. */
  describe?: (user: User) => { note?: string; disabled?: boolean } | undefined;
  "data-testid"?: string;
}

/** A user picker over a list read by the page; a chosen id missing from the list stays selectable. */
export function UserSelect({ id, users, value, onChange, emptyLabel, disabled, exclude, describe, "data-testid": testId }: UserSelectProps) {
  const offered = users.filter((user) => !exclude?.has(user.id) || user.id === value);
  const missing = value !== "" && !offered.some((user) => user.id === value);
  return (
    <Select id={id} value={value} disabled={disabled} data-testid={testId} onChange={(event) => onChange(event.target.value)}>
      {emptyLabel !== undefined && <option value="">{emptyLabel}</option>}
      {missing && <option value={value}>{value}</option>}
      {offered.map((user) => {
        const name = user.login && user.displayName && user.login !== user.displayName ? `${userLabel(user)} (${user.login})` : userLabel(user);
        const extra = describe?.(user);
        return (
          <option key={user.id} value={user.id} disabled={extra?.disabled === true && user.id !== value}>
            {extra?.note ? `${name} — ${extra.note}` : name}
          </option>
        );
      })}
    </Select>
  );
}
