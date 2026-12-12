import { makeAutoObservable, runInAction } from "mobx";
import { expectBody, isRefusal, needsAccessReason, type ApiClient } from "@/shared/api";
import { InvalidAnswerError, OffsetListStore, ResourceStore, fieldsOf, itemsOf, textOf, toLoadError } from "@/shared/lib";
import { accessReasonHeaders } from "@/entities/record";
import {
  getSession, isOwnSession, listSessionEvents, listSessionRecords, shareSession,
  type SessionEvent, type SessionRecordRef, type SessionViewer, type SessionVisibility, type WorkSession,
} from "@/entities/work-session";

/** Events per timeline page (the server caps a session at 2000 events). */
export const EVENTS_PAGE_SIZE = 200;
/** Takeaways of one session read at once (the server's maximum page). */
export const TAKEAWAY_LIMIT = 500;

/** A takeaway the session produced, as far as the detail page shows it. */
export interface SessionTakeaway {
  id: string;
  trigger: string;
  recommendation: string;
  status: string;
}

/**
 * `listed`: the takeaways first produced by this session (the server keeps
 * one producing session per takeaway; `capped` when TAKEAWAY_LIMIT came
 * back). `refused`: the server will not list them to this viewer (403/404),
 * shown quietly in the block, not as a failure.
 */
export type SessionTakeaways = { kind: "listed"; items: SessionTakeaway[]; capped: boolean } | { kind: "refused" };

function toTakeaway(value: unknown): SessionTakeaway {
  const raw = fieldsOf(value, () => new InvalidAnswerError("takeaway"));
  return { id: textOf(raw.id), trigger: textOf(raw.trigger), recommendation: textOf(raw.recommendation), status: textOf(raw.status) };
}

/**
 * One session's page: the session, its timeline (paged by seq), the records
 * it wrote, the takeaways it produced, and the share action. An access
 * reason given for an audited read lives in this page instance only.
 */
export class SessionDetailStore {
  readonly session: ResourceStore<WorkSession>;
  readonly events: OffsetListStore<SessionEvent>;
  readonly records: ResourceStore<SessionRecordRef[]>;
  readonly takeaways: ResourceStore<SessionTakeaways>;
  reason = "";
  askedForReason = false;
  sharing = false;
  shareError: unknown = null;
  /** "Check for new events" in flight, its failure, and how many events the last check added. */
  checking = false;
  checkError: unknown = null;
  lastCheckAdded: number | null = null;
  #api: ApiClient;
  #viewer: SessionViewer;

  constructor(api: ApiClient, readonly id: string, viewer: SessionViewer) {
    this.#api = api;
    this.#viewer = viewer;
    const options = (signal: AbortSignal) => ({ signal, headers: accessReasonHeaders(this.reason || undefined) });
    this.session = new ResourceStore((signal) => getSession(api, id, options(signal)));
    this.events = new OffsetListStore<SessionEvent>(
      ({ limit, offset, signal }) => {
        const after = offset === 0 ? 0 : (this.events.items.at(-1)?.seq ?? 0);
        return listSessionEvents(api, id, { after, limit }, options(signal)).then((items) => ({ items }));
      },
      { pageSize: EVENTS_PAGE_SIZE, keyOf: (event) => String(event.seq) },
    );
    this.records = new ResourceStore((signal) => listSessionRecords(api, id, options(signal)));
    this.takeaways = new ResourceStore((signal) => this.#takeaways(options(signal)));
    makeAutoObservable(this, { session: false, events: false, records: false, takeaways: false, id: false }, { autoBind: true });
  }

  /** The reason dialog shows: the server asked for a reason and has not since refused (403/404). */
  get reasonRequired(): boolean {
    if (this.session.view !== "error") return false;
    return needsAccessReason(this.session.error) || (this.askedForReason && !isRefusal(this.session.error));
  }

  /** Why the last read with a reason failed, shown inside the still-open dialog. */
  get reasonError(): unknown {
    return this.reasonRequired && this.reason && !needsAccessReason(this.session.error) ? this.session.error : null;
  }

  async load(): Promise<void> {
    this.shareError = null;
    await this.session.load();
    runInAction(() => {
      if (this.session.view === "error" && needsAccessReason(this.session.error)) this.askedForReason = true;
    });
    if (this.session.view === "ready") await Promise.all([this.events.load(), this.records.load(), this.takeaways.load()]);
  }

  /** Reads again with the reason the admin gave (sent percent-encoded). */
  readWithReason(reason: string): Promise<void> {
    this.reason = reason;
    return this.load();
  }

  /** The server decides; its stored session replaces the one on screen. A 403 or 409 stays as `shareError`. */
  async share(visibility: SessionVisibility): Promise<boolean> {
    const current = this.session.value;
    if (!current || this.sharing) return false;
    this.sharing = true;
    this.shareError = null;
    try {
      const updated = await shareSession(this.#api, current, visibility, { headers: accessReasonHeaders(this.reason || undefined) });
      runInAction(() => this.session.set(updated));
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

  /**
   * One read of the events after the last one shown (`after=<seq>`) and of the
   * session (its counters and state); no polling. Returns how many events came.
   */
  async checkForNew(): Promise<number> {
    if (this.checking || this.session.view !== "ready") return 0;
    this.checking = true;
    this.checkError = null;
    try {
      const after = this.events.items.at(-1)?.seq ?? 0;
      const headers = accessReasonHeaders(this.reason || undefined);
      const fresh = await listSessionEvents(this.#api, this.id, { after, limit: EVENTS_PAGE_SIZE }, { headers });
      const added = runInAction(() => this.events.append(fresh));
      await this.session.reload();
      runInAction(() => {
        this.lastCheckAdded = added;
        if (this.session.refreshError !== null) this.checkError = this.session.refreshError;
      });
      return added;
    } catch (failure) {
      runInAction(() => {
        this.checkError = toLoadError(failure);
      });
      return 0;
    } finally {
      runInAction(() => {
        this.checking = false;
      });
    }
  }

  clearShareError() {
    this.shareError = null;
  }

  dispose() {
    this.session.dispose();
    this.events.dispose();
    this.records.dispose();
    this.takeaways.dispose();
  }

  /**
   * GET /v1/takeaways?session=<ses- id>: the takeaways this session produced
   * first. The server matches both stored forms (the ses- id and the
   * session's native id with its harness) in one read. Own session:
   * `createdBy=me`. Another user's session: the same reason header as the
   * other reads, and the read is audited like them.
   */
  async #takeaways(options: { signal: AbortSignal; headers: Record<string, string> }): Promise<SessionTakeaways> {
    const session = this.session.value;
    if (!session) return { kind: "listed", items: [], capped: false };
    const own = isOwnSession(session, this.#viewer);
    try {
      const body = await expectBody(this.#api.GET("/v1/takeaways", {
        params: { query: { session: session.id, limit: TAKEAWAY_LIMIT, ...(own ? { createdBy: "me" as const } : {}) }, header: options.headers },
        signal: options.signal,
      }));
      const items = itemsOf(body, () => new InvalidAnswerError("takeaway list")).map(toTakeaway).filter((takeaway) => takeaway.id);
      return { kind: "listed", items, capped: items.length >= TAKEAWAY_LIMIT };
    } catch (failure) {
      if (isRefusal(failure)) return { kind: "refused" };
      throw failure;
    }
  }
}
