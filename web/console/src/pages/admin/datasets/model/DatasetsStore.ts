import { makeAutoObservable, runInAction } from "mobx";
import { expectBody, expectNoContent, needsAccessReason, type ApiClient, type components } from "@/shared/api";
import {
  InvalidAnswerError, ResourceStore, boolOf, fieldsOf, itemsOf, numberOf, textOf, timeOf, toLoadError, type Unchecked,
} from "@/shared/lib";
import { accessReasonHeaders } from "@/entities/record";
import { listUsers, userLabel, type User } from "@/entities/user";

type RawJob = Unchecked<components["schemas"]["DatasetJob"]>;

export const DATASET_STATUSES = ["queued", "running", "succeeded", "failed", "cancelled"] as const;
export const DATASET_FORMATS = ["chat", "alpaca", "sharegpt", "dpo", "triplets"] as const;
export type DatasetFormat = (typeof DATASET_FORMATS)[number];
export const DATASET_CONSENTS = ["none", "own", "org"] as const;
export type DatasetConsent = (typeof DATASET_CONSENTS)[number];
/** One recipe of the server's registry (`GET /v1/datasets/recipes`). */
export interface DatasetRecipe {
  name: string;
  summary: string;
  formats: DatasetFormat[];
  defaultFormat: DatasetFormat | "";
}

export interface DatasetRecipes {
  items: DatasetRecipe[];
  /** Whether the caller may start a job of each scope. */
  allowed: { me: boolean; org: boolean };
}

export function toDatasetRecipes(value: unknown): DatasetRecipes {
  const invalid = () => new InvalidAnswerError("dataset recipes");
  const raw = fieldsOf(value, invalid);
  const items = itemsOf(value, invalid).map((item): DatasetRecipe => {
    const recipe = fieldsOf(item, invalid);
    const name = textOf(recipe.name);
    if (!validRecipe(name)) throw invalid();
    const formats = Array.isArray(recipe.formats) ? recipe.formats.filter(isDatasetFormat) : [];
    return { name, summary: textOf(recipe.summary), formats, defaultFormat: isDatasetFormat(recipe.defaultFormat) ? recipe.defaultFormat : "" };
  });
  const scopes = Array.isArray(raw.scopes) ? raw.scopes.map((scope) => fieldsOf(scope, invalid)) : [];
  const allowed = (name: string) => scopes.some((scope) => scope.scope === name && scope.allowed === true);
  return { items, allowed: { me: allowed("me"), org: allowed("org") } };
}

export const isDatasetFormat = (value: unknown): value is DatasetFormat => typeof value === "string" && (DATASET_FORMATS as readonly string[]).includes(value);
export const isDatasetConsent = (value: unknown): value is DatasetConsent => typeof value === "string" && (DATASET_CONSENTS as readonly string[]).includes(value);

export interface DatasetJob {
  id: string;
  userId: string;
  scope: string;
  recipe: string;
  format: string;
  dryRun: boolean;
  status: string;
  errorCode: string;
  errorMessage: string;
  examples: number;
  train: number;
  validation: number;
  rejected: number;
  bytes: number;
  createdAt: string;
  finishedAt: string;
  expiresAt: string;
}

export function toDatasetJob(value: unknown): DatasetJob {
  const raw: Partial<RawJob> = fieldsOf(value, () => new InvalidAnswerError("dataset job"));
  const id = textOf(raw.id);
  if (!id) throw new InvalidAnswerError("dataset job");
  const request = raw.request !== null && typeof raw.request === "object" ? fieldsOf(raw.request, () => new InvalidAnswerError("dataset job")) : {};
  const result = raw.result !== null && typeof raw.result === "object" ? fieldsOf(raw.result, () => new InvalidAnswerError("dataset job")) : {};
  return {
    id, userId: textOf(raw.userId), scope: textOf(raw.scope), recipe: textOf(request.recipe), format: textOf(request.format),
    dryRun: boolOf(request.dryRun), status: textOf(raw.status), errorCode: textOf(raw.errorCode), errorMessage: textOf(raw.errorMessage),
    examples: numberOf(result.examples), train: numberOf(result.train), validation: numberOf(result.validation), rejected: numberOf(result.rejected),
    bytes: numberOf(result.bytes), createdAt: timeOf(raw.createdAt), finishedAt: timeOf(raw.finishedAt), expiresAt: timeOf(raw.expiresAt),
  };
}

export const isOpenJob = (job: DatasetJob) => job.status === "queued" || job.status === "running";

export interface NewJob {
  scope: "me" | "org";
  recipe: string;
  /** "" leaves the recipe's own format. */
  format: DatasetFormat | "";
  validationPercent: number;
  dryRun: boolean;
}

export const EMPTY_NEW_JOB: NewJob = { scope: "me", recipe: "", format: "", validationPercent: 10, dryRun: true };
const RECIPE = /^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$/;
export const validRecipe = (recipe: string) => RECIPE.test(recipe) && recipe.length <= 64;
export const validPercent = (value: number) => Number.isInteger(value) && value >= 0 && value <= 100;

export interface ConsentState {
  consent: DatasetConsent;
  requireUserConsent: boolean;
}

/**
 * Dataset jobs of S6 §8 for a super-admin: own or every user's jobs, a new
 * job, cancel, delete, and a download through the server's single-use link.
 * Listing every user's jobs writes a dataset.list_all audit row, so it is
 * read only when the admin chooses "Every user's jobs".
 */
export class DatasetsStore {
  /** Every user's jobs (audited); false on every page load. */
  all = false;
  readonly jobs: ResourceStore<DatasetJob[]>;
  readonly consent: ResourceStore<ConsentState>;
  readonly users: ResourceStore<User[]>;
  /** The server's recipe registry: the only recipes a job can be started with. */
  readonly recipes: ResourceStore<DatasetRecipes>;
  draft: NewJob = { ...EMPTY_NEW_JOB };
  creating = false;
  createError: unknown = null;
  /** The server wants an access reason for an organisation job. */
  reasonRequired = false;
  /** A job id an action runs on (cancel, delete, download link). */
  busyJob = "";
  actionError: unknown = null;
  consentSaving = false;
  consentError: unknown = null;
  readonly #api: ApiClient;
  readonly #selfId: string;

  constructor(api: ApiClient, selfId: string) {
    this.#api = api;
    this.#selfId = selfId;
    this.jobs = new ResourceStore(async (signal) => {
      const body = await expectBody(api.GET("/v1/datasets", { params: { query: { all: this.all, limit: 200 } }, signal }));
      return itemsOf(body, () => new InvalidAnswerError("dataset jobs")).map(toDatasetJob);
    });
    this.consent = new ResourceStore(async (signal) => {
      const raw = fieldsOf(await expectBody(api.GET("/v1/datasets/consent", { signal })), () => new InvalidAnswerError("dataset consent"));
      return { consent: isDatasetConsent(raw.consent) ? raw.consent : "none", requireUserConsent: boolOf(raw.requireUserConsent) };
    });
    this.users = new ResourceStore((signal) => listUsers(api, signal));
    this.recipes = new ResourceStore(async (signal) => toDatasetRecipes(await expectBody(api.GET("/v1/datasets/recipes", { signal }))));
    makeAutoObservable(this, { jobs: false, consent: false, users: false, recipes: false }, { autoBind: true });
  }

  async load(): Promise<void> {
    await Promise.all([this.jobs.load(), this.consent.load(), this.users.load(), this.recipes.load()]);
    runInAction(() => this.editDraft({}));
  }

  /** Whether the server lets the caller start a job of `scope` (false until the registry answered). */
  scopeAllowed(scope: NewJob["scope"]): boolean {
    return this.recipes.value?.allowed[scope] === true;
  }

  /** The caller may start no job at all (neither scope is allowed). */
  get noScopeAllowed(): boolean {
    return this.recipes.value !== undefined && !this.scopeAllowed("me") && !this.scopeAllowed("org");
  }

  userName(id: string): string {
    const user = this.users.value?.find((item) => item.id === id);
    return user ? userLabel(user) : id;
  }

  ownJob(job: DatasetJob): boolean {
    return job.userId === this.#selfId;
  }

  setAll(all: boolean): Promise<void> {
    if (all === this.all) return Promise.resolve();
    this.all = all;
    return this.jobs.load();
  }

  editDraft(change: Partial<NewJob>) {
    const draft = { ...this.draft, ...change };
    // A format the chosen recipe cannot render falls back to the recipe's own.
    const recipe = this.recipe(draft.recipe);
    if (draft.format && recipe && !recipe.formats.includes(draft.format)) draft.format = "";
    // A scope the server does not allow falls back to the other one when that one is allowed.
    const other = draft.scope === "me" ? "org" : "me";
    if (this.recipes.value && !this.scopeAllowed(draft.scope) && this.scopeAllowed(other)) draft.scope = other;
    this.draft = draft;
    this.createError = null;
  }

  /** A recipe of the server's registry by name. */
  recipe(name: string): DatasetRecipe | undefined {
    return this.recipes.value?.items.find((item) => item.name === name);
  }

  get draftValid(): boolean {
    return this.recipe(this.draft.recipe) !== undefined && this.scopeAllowed(this.draft.scope) && validPercent(this.draft.validationPercent);
  }

  async create(reason?: string): Promise<boolean> {
    if (!this.draftValid || this.creating) return false;
    const { scope, recipe, format, validationPercent, dryRun } = this.draft;
    this.creating = true;
    this.createError = null;
    try {
      const body = await expectBody(this.#api.POST("/v1/datasets", {
        body: { scope, recipe, ...(format ? { format } : {}), validationPercent, strict: true, dryRun },
        headers: accessReasonHeaders(reason),
      }));
      const job = toDatasetJob(body);
      runInAction(() => {
        this.creating = false;
        this.reasonRequired = false;
        this.draft = { ...EMPTY_NEW_JOB };
        this.jobs.set([job, ...(this.jobs.value ?? []).filter((item) => item.id !== job.id)]);
      });
      return true;
    } catch (error) {
      runInAction(() => {
        this.creating = false;
        if (needsAccessReason(error)) this.reasonRequired = true;
        else this.createError = toLoadError(error);
      });
      return false;
    }
  }

  dismissReason() {
    this.reasonRequired = false;
  }

  cancel(job: DatasetJob): Promise<void> {
    return this.#act(job, async () => {
      const updated = toDatasetJob(await expectBody(this.#api.POST("/v1/datasets/{id}/cancel", { params: { path: { id: job.id } } })));
      runInAction(() => this.#replace(updated));
    });
  }

  remove(job: DatasetJob): Promise<void> {
    return this.#act(job, async () => {
      await expectNoContent(this.#api.DELETE("/v1/datasets/{id}", { params: { path: { id: job.id } } }));
      runInAction(() => this.jobs.set((this.jobs.value ?? []).filter((item) => item.id !== job.id)));
    });
  }

  /**
   * Mints the single-use download link and hands its path to `download`
   * (a plain browser download). The link is a bearer secret: it is not
   * stored in the store, logged or shown.
   */
  download(job: DatasetJob, download: (path: string, name: string) => void): Promise<void> {
    return this.#act(job, async () => {
      const raw = fieldsOf(await expectBody(this.#api.POST("/v1/datasets/{id}/download-link", { params: { path: { id: job.id } } })),
        () => new InvalidAnswerError("download link"));
      const link = textOf(raw.link);
      if (!link) throw new InvalidAnswerError("download link");
      download(`/v1/datasets/${encodeURIComponent(job.id)}/download?link=${encodeURIComponent(link)}`, `brain-dataset-${job.recipe || "job"}-${job.id}.zip`);
    });
  }

  async setConsent(consent: DatasetConsent): Promise<void> {
    this.consentSaving = true;
    this.consentError = null;
    try {
      const raw = fieldsOf(await expectBody(this.#api.PUT("/v1/datasets/consent", { body: { consent } })), () => new InvalidAnswerError("dataset consent"));
      runInAction(() => {
        this.consent.set({ consent: isDatasetConsent(raw.consent) ? raw.consent : consent, requireUserConsent: boolOf(raw.requireUserConsent) });
        this.consentSaving = false;
      });
    } catch (error) {
      runInAction(() => {
        this.consentSaving = false;
        this.consentError = toLoadError(error);
      });
    }
  }

  dispose() {
    this.jobs.dispose();
    this.consent.dispose();
    this.users.dispose();
  }

  async #act(job: DatasetJob, run: () => Promise<void>): Promise<void> {
    if (this.busyJob) return;
    this.busyJob = job.id;
    this.actionError = null;
    try {
      await run();
    } catch (error) {
      runInAction(() => { this.actionError = toLoadError(error); });
    } finally {
      runInAction(() => { this.busyJob = ""; });
    }
  }

  #replace(job: DatasetJob) {
    this.jobs.set((this.jobs.value ?? []).map((item) => (item.id === job.id ? job : item)));
  }
}
