import { makeAutoObservable, runInAction } from "mobx";
import { ApiError, expectBody, type ApiClient, type components } from "@/shared/api";
import { InvalidAnswerError, ResourceStore, boolOf, fieldsOf, itemsOf, textOf, textsOf, timeOf, toLoadError, type Unchecked } from "@/shared/lib";
import { listUsers, userLabel, type User } from "@/entities/user";

type RawSetting = Unchecked<components["schemas"]["Setting"]>;

export type SettingValue = string | number | boolean;

/** One key of the server's closed settings table (S4 §7). */
export interface Setting {
  key: string;
  type: "enum" | "bool" | "int";
  value: SettingValue;
  default: SettingValue;
  /** Stored explicitly; otherwise the default applies. */
  set: boolean;
  allowed: readonly string[];
  min: number | null;
  max: number | null;
  /** What a caller needs to change it (settings.manage today). */
  capability: string;
  /** The user id of the last change. */
  updatedBy: string;
  updatedAt: string;
  /** The server's English description, shown for keys this console does not know. */
  description: string;
}

const scalar = (value: unknown): SettingValue | null =>
  typeof value === "string" || typeof value === "boolean" || (typeof value === "number" && Number.isFinite(value)) ? value : null;

export function toSetting(value: unknown): Setting {
  const raw: Partial<RawSetting> = fieldsOf(value, () => new InvalidAnswerError("setting"));
  const key = textOf(raw.key);
  const type = textOf(raw.type);
  const current = scalar(raw.value);
  if (!key || (type !== "enum" && type !== "bool" && type !== "int") || current === null) throw new InvalidAnswerError("setting");
  return {
    key, type, value: current, default: scalar(raw.default) ?? current, set: boolOf(raw.set), allowed: textsOf(raw.allowed),
    min: typeof raw.min === "number" ? raw.min : null, max: typeof raw.max === "number" ? raw.max : null,
    capability: textOf(raw.capability), updatedBy: textOf(raw.updatedBy), updatedAt: timeOf(raw.updatedAt), description: textOf(raw.description),
  };
}

/** The groups of S5 §5.3 in their order; a key belongs to the group named by its prefix. */
export const SETTING_GROUPS = ["visibility", "capture", "reflection", "retention", "datasets", "access"] as const;
export type SettingGroup = (typeof SETTING_GROUPS)[number] | "other";

export function groupOf(key: string): SettingGroup {
  const prefix = key.split(".")[0] ?? "";
  return (SETTING_GROUPS as readonly string[]).includes(prefix) ? prefix as SettingGroup : "other";
}

/** Parses what an editor holds into the value to send, or why it cannot be sent. */
export function parseDraft(setting: Setting, draft: string): { value: SettingValue } | { problem: "invalid" | "range" } {
  if (setting.type === "bool") return draft === "true" || draft === "false" ? { value: draft === "true" } : { problem: "invalid" };
  if (setting.type === "enum") return setting.allowed.includes(draft) ? { value: draft } : { problem: "invalid" };
  if (!/^-?\d{1,9}$/.test(draft.trim())) return { problem: "invalid" };
  const number = Number(draft.trim());
  if ((setting.min !== null && number < setting.min) || (setting.max !== null && number > setting.max)) return { problem: "range" };
  return { value: number };
}

export const draftOf = (value: SettingValue): string => String(value);

/**
 * Keys whose change weakens a protection: turning one of these booleans off,
 * or shortening how long the audit log is kept.
 */
export const PROTECTION_KEYS = ["access.audit_admin_reads", "access.require_reason", "capture.enforce", "datasets.require_user_consent", "retention.audit_days"] as const;
export type ProtectionKey = (typeof PROTECTION_KEYS)[number];

/** The protection a change weakens, or null. `to: null` is the default. */
export function weakenedProtection(setting: Setting, to: SettingValue | null): ProtectionKey | null {
  const key = PROTECTION_KEYS.find((item) => item === setting.key);
  if (!key) return null;
  const next = to ?? setting.default;
  if (setting.type === "bool") return setting.value === true && next === false ? key : null;
  if (setting.type === "int") return typeof next === "number" && typeof setting.value === "number" && next < setting.value ? key : null;
  return null;
}

/** A change waiting for the admin's confirmation: the old and the new value; `to: null` clears the key (the default applies). */
export interface PendingChange {
  key: string;
  from: SettingValue;
  to: SettingValue | null;
  /** The key changed on the server since the page read it: its current state, shown before a second confirmation. */
  changedMeanwhile: Setting | null;
}

/** The server settings page: read for settings.read, changed only with settings.manage. */
export class SettingsStore {
  readonly list: ResourceStore<Setting[]>;
  readonly users: ResourceStore<User[]>;
  readonly canWrite: boolean;
  drafts: Record<string, string> = {};
  pending: PendingChange | null = null;
  saving = false;
  /** The server refused the last change (400 with its message, 403, 409). */
  saveError: unknown = null;
  /** The key that was just changed: the page announces it. */
  savedKey = "";
  readonly #api: ApiClient;

  constructor(api: ApiClient, canWrite: boolean) {
    this.#api = api;
    this.canWrite = canWrite;
    this.list = new ResourceStore(async (signal) => {
      const body = await expectBody(api.GET("/v1/settings", { signal }));
      return itemsOf(body, () => new InvalidAnswerError("settings")).map(toSetting);
    });
    // Only to show who changed a key; a superadmin holds users.manage. An admin reading without it sees the id.
    this.users = new ResourceStore((signal) => listUsers(api, signal));
    makeAutoObservable(this, { list: false, users: false, canWrite: false }, { autoBind: true });
  }

  async load(): Promise<void> {
    await Promise.all([this.list.load(), this.users.load()]);
  }

  userName(id: string): string {
    const user = this.users.value?.find((item) => item.id === id);
    return user ? userLabel(user) : id;
  }

  setting(key: string): Setting | undefined {
    return this.list.value?.find((item) => item.key === key);
  }

  draft(setting: Setting): string {
    return this.drafts[setting.key] ?? draftOf(setting.value);
  }

  edit(key: string, draft: string) {
    this.drafts = { ...this.drafts, [key]: draft };
    this.saveError = null;
  }

  /** The draft differs from the stored value and can be sent. */
  changed(setting: Setting): boolean {
    const parsed = parseDraft(setting, this.draft(setting));
    return "value" in parsed && parsed.value !== setting.value;
  }

  propose(key: string) {
    const setting = this.setting(key);
    if (!setting || !this.canWrite) return;
    const parsed = parseDraft(setting, this.draft(setting));
    if (!("value" in parsed)) return;
    this.pending = { key, from: setting.value, to: parsed.value, changedMeanwhile: null };
    this.saveError = null;
  }

  proposeReset(key: string) {
    const setting = this.setting(key);
    if (!setting || !this.canWrite || !setting.set) return;
    this.pending = { key, from: setting.value, to: null, changedMeanwhile: null };
    this.saveError = null;
  }

  cancel() {
    this.pending = null;
    this.saveError = null;
  }

  /**
   * Sends the pending change. The server has no version check on settings,
   * so the key is read once more first: if it changed since the page read
   * it, the change is held and the current value shown (confirming again
   * sends it). The server audits every change with both values.
   */
  async confirm(): Promise<void> {
    const pending = this.pending;
    if (!pending || this.saving) return;
    this.saving = true;
    this.saveError = null;
    try {
      if (!pending.changedMeanwhile) {
        const fresh = toSetting(await expectBody(this.#api.GET("/v1/settings/{key}", { params: { path: { key: pending.key } } })));
        const known = this.setting(pending.key);
        if (known && (fresh.value !== known.value || fresh.updatedAt !== known.updatedAt)) {
          runInAction(() => {
            this.#replace(fresh);
            this.pending = { ...pending, from: fresh.value, changedMeanwhile: fresh };
            this.saving = false;
          });
          return;
        }
      }
      const body = await expectBody(this.#api.PUT("/v1/settings/{key}", { params: { path: { key: pending.key } }, body: { value: pending.to } }));
      const saved = toSetting(body);
      runInAction(() => {
        this.#replace(saved);
        this.drafts = Object.fromEntries(Object.entries(this.drafts).filter(([key]) => key !== pending.key));
        this.pending = null;
        this.saving = false;
        this.savedKey = pending.key;
      });
    } catch (error) {
      runInAction(() => {
        this.saveError = toLoadError(error);
        this.saving = false;
        if (error instanceof ApiError && error.status === 409) void this.list.reload();
      });
    }
  }

  dispose() {
    this.list.dispose();
    this.users.dispose();
  }

  #replace(setting: Setting) {
    const items = this.list.value;
    if (items) this.list.set(items.map((item) => (item.key === setting.key ? setting : item)));
  }
}
