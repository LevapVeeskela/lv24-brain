import { createContext, useContext, type PropsWithChildren } from "react";
import type { ApiClient } from "./client";

const ApiContext = createContext<ApiClient | null>(null);

/**
 * Provides the typed API client to pages (set up in app/). It holds only the
 * client; the session layer behind it attaches the token and renews it.
 */
export function ApiProvider({ client, children }: PropsWithChildren<{ client: ApiClient }>) {
  return <ApiContext.Provider value={client}>{children}</ApiContext.Provider>;
}

/** The API client of the app. Pages call it; they never build their own. */
export function useApi(): ApiClient {
  const client = useContext(ApiContext);
  if (!client) throw new Error("ApiProvider is required");
  return client;
}
