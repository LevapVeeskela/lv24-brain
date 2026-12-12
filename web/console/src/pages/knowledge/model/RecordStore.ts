import { makeAutoObservable, runInAction } from "mobx";
import { ApiError, type ApiClient } from "@/shared/api";
import { ResourceStore, toLoadError } from "@/shared/lib";
import {
  getRecord, listRecordRelations, shareRecord, type KnowledgeRecord, type RecordKind, type RecordRelation, type Visibility,
} from "@/entities/record";

/** The server refuses an admin's detail read of private data without a reason (access.require_reason). */
export const ACCESS_REASON_REQUIRED = "access_reason_required";

export function needsReason(error: unknown): boolean {
  return error instanceof ApiError && error.status === 400 && error.code === ACCESS_REASON_REQUIRED;
}

/** 403 or 404: the server will not show this to the caller (not a failure to retry). */
export function isRefusal(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 403 || error.status === 404);
}

interface Relations {
  outgoing: RecordRelation[];
  incoming: RecordRelation[];
}

/**
 * One record's detail page: the record, its relations, and the share action.
 * A reason given for an audited read is kept for this page instance only
 * (it is sent with the record and relation reads), never stored.
 */
export class RecordStore {
  readonly record: ResourceStore<KnowledgeRecord>;
  readonly relations: ResourceStore<Relations>;
  /** The access reason the admin gave on this page; empty until asked for. */
  reason = "";
  /** The server asked for a reason on this page: the reason flow stays until a read succeeds. */
  askedForReason = false;
  sharing = false;
  shareError: unknown = null;
  #api: ApiClient;

  constructor(api: ApiClient, readonly kind: RecordKind, readonly id: string) {
    this.#api = api;
    this.record = new ResourceStore((signal) => getRecord(api, kind, id, { signal, reason: this.reason || undefined }));
    this.relations = new ResourceStore((signal) => {
      const record = this.record.value;
      return record ? listRecordRelations(api, record, { signal, reason: this.reason || undefined }) : Promise.resolve({ outgoing: [], incoming: [] });
    });
    makeAutoObservable(this, { record: false, relations: false, kind: false, id: false }, { autoBind: true });
  }

  /**
   * The reason dialog is shown: the server asked for a reason and the record
   * is not readable yet, unless the server has since refused it (403/404).
   */
  get reasonRequired(): boolean {
    if (this.record.view !== "error") return false;
    return needsReason(this.record.error) || (this.askedForReason && !isRefusal(this.record.error));
  }

  /** Why the last read with a reason failed, shown inside the still-open dialog. */
  get reasonError(): unknown {
    return this.reasonRequired && this.reason && !needsReason(this.record.error) ? this.record.error : null;
  }

  /** The relations call was refused (403/404): "not available here", not an error. */
  get relationsUnavailable(): boolean {
    return this.relations.view === "error" && isRefusal(this.relations.error);
  }

  async load(): Promise<void> {
    this.shareError = null;
    await this.record.load();
    runInAction(() => {
      if (this.record.view === "error" && needsReason(this.record.error)) this.askedForReason = true;
    });
    if (this.record.view === "ready") await this.relations.load();
  }

  /** Reads again with the reason the admin gave (sent percent-encoded in X-Access-Reason-Encoded). */
  readWithReason(reason: string): Promise<void> {
    this.reason = reason;
    return this.load();
  }

  /**
   * Changes the visibility. The server decides: the stored record replaces
   * the one on screen; a 403 or 409 stays on the page as `shareError`.
   */
  async share(visibility: Visibility): Promise<boolean> {
    const current = this.record.value;
    if (!current || this.sharing) return false;
    this.sharing = true;
    this.shareError = null;
    try {
      const updated = await shareRecord(this.#api, current, visibility);
      runInAction(() => this.record.set(updated));
      return true;
    } catch (failure) {
      runInAction(() => {
        this.shareError = toLoadError(failure);
      });
      return false;
    } finally {
      runInAction(() => {
        this.sharing = false;
      });
    }
  }

  clearShareError() {
    this.shareError = null;
  }

  dispose() {
    this.record.dispose();
    this.relations.dispose();
  }
}
