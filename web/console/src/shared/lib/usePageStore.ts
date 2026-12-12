import { useEffect, useState, type DependencyList } from "react";

/** A store owned by one page instance. */
export interface PageStore {
  /** Starts loading; called when the store is mounted (again after a StrictMode remount). */
  load(): unknown;
  /** Cancels what is in flight; called when the store is unmounted or replaced. */
  dispose(): void;
}

function sameDeps(left: DependencyList, right: DependencyList): boolean {
  return left.length === right.length && left.every((value, index) => Object.is(value, right[index]));
}

/**
 * Creates the store once per page instance, loads on mount and cancels on
 * unmount. When `deps` change (a `:id` detail page showing another id) the
 * store is created anew and the old one disposed, so nothing of the old id
 * stays. A new page instance (another route, another signed-in user) gets a
 * new store too. `create` must not have side effects: React may call it
 * twice in StrictMode and keep one.
 */
export function usePageStore<Store extends PageStore>(create: () => Store, deps: DependencyList = []): Store {
  const [current, setCurrent] = useState(() => ({ store: create(), deps }));
  let store = current.store;
  if (!sameDeps(current.deps, deps)) {
    // Derived state: replace the store during render, before anything shows the old one.
    store = create();
    setCurrent({ store, deps });
  }
  useEffect(() => {
    void store.load();
    return () => store.dispose();
  }, [store]);
  return store;
}
