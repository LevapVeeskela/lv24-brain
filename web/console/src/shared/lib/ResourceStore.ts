import { actionBound, computed, makeObservable, observable, observableRef, runInAction } from "mobx";
import { isAbort, isSessionChange, toLoadError } from "./loadError";

/** Loads one object; rejects with the error to show (404 and 403 included), ignores aborts. */
export type ResourceLoader<Value> = (signal: AbortSignal) => Promise<Value>;

/** What a detail page renders. */
export type ResourceView = "loading" | "error" | "ready";

/**
 * One object for one page instance (a detail page), the sibling of
 * OffsetListStore:
 *
 * - `load()`: first load or a new id's load: value cleared, the loading view;
 * - `reload()`: refresh in place: the value stays (`refreshing`); a failure
 *   keeps it and sets `refreshError`;
 * - `set(value)`: the server's answer to an action, without a reload.
 *
 * A server 404 or 403 is the `error` view (ErrorState explains it). Each load
 * cancels the one before it; `dispose()` cancels the one in flight. The value
 * is held by reference.
 */
export class ResourceStore<Value> {
  value: Value | null = null;
  /** `idle` until the first load starts; renders as loading. */
  status: "idle" | "loading" | "ready" | "error" = "idle";
  refreshing = false;
  error: unknown = null;
  refreshError: unknown = null;
  readonly #loader: ResourceLoader<Value>;
  #controller: AbortController | null = null;

  constructor(loader: ResourceLoader<Value>) {
    this.#loader = loader;
    makeObservable(this, {
      value: observableRef, status: observable, refreshing: observable, error: observableRef,
      refreshError: observableRef, view: computed,
      load: actionBound, reload: actionBound, set: actionBound, dispose: actionBound,
    });
  }

  get view(): ResourceView {
    if (this.status === "error") return "error";
    return this.status === "ready" ? "ready" : "loading";
  }

  load(): Promise<void> {
    this.value = null;
    this.status = "loading";
    this.error = null;
    this.refreshError = null;
    this.refreshing = false;
    return this.#request((value) => {
      this.value = value;
      this.status = "ready";
    }, (failure) => {
      this.error = failure;
      this.status = "error";
    });
  }

  reload(): Promise<void> {
    if (this.status !== "ready") return this.load();
    this.refreshing = true;
    this.refreshError = null;
    return this.#request((value) => {
      this.value = value;
      this.refreshing = false;
    }, (failure) => {
      this.refreshError = failure;
      this.refreshing = false;
    });
  }

  /** The object as an action returned it. */
  set(value: Value): void {
    this.#controller?.abort();
    this.#controller = null;
    this.value = value;
    this.status = "ready";
    this.error = null;
    this.refreshing = false;
  }

  dispose(): void {
    this.#controller?.abort();
    this.#controller = null;
    this.refreshing = false;
    if (this.status === "loading") this.status = "idle";
  }

  async #request(done: (value: Value) => void, failed: (error: unknown) => void): Promise<void> {
    this.#controller?.abort();
    const controller = new AbortController();
    this.#controller = controller;
    try {
      const value = await this.#loader(controller.signal);
      if (controller.signal.aborted) return;
      runInAction(() => done(value));
    } catch (failure) {
      if (controller.signal.aborted || isAbort(failure) || isSessionChange(failure)) return;
      runInAction(() => failed(toLoadError(failure)));
    } finally {
      if (this.#controller === controller) this.#controller = null;
    }
  }
}
