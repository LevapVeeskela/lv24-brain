import { createContext, useContext, type PropsWithChildren } from "react";
import { SessionProvider, type SessionStore } from "@/entities/session";
import { ApiProvider, type ApiClient } from "@/shared/api";
import type { PreferencesStore } from "../model/PreferencesStore";

export interface AppServices {
  session: SessionStore;
  preferences: PreferencesStore;
  /** The typed API client; it carries the in-memory access token. Pages reach it with `useApi()`. */
  api: ApiClient;
  /** The development stub principal is active (vite dev with `?as=` only): the shell marks it. */
  devStub: boolean;
}

const AppContext = createContext<AppServices | null>(null);

export function AppProvider({ services, children }: PropsWithChildren<{ services: AppServices }>) {
  return (
    <AppContext.Provider value={services}>
      <ApiProvider client={services.api}>
        <SessionProvider session={services.session}>{children}</SessionProvider>
      </ApiProvider>
    </AppContext.Provider>
  );
}

export function useApp(): AppServices {
  const value = useContext(AppContext);
  if (!value) throw new Error("AppProvider is required");
  return value;
}
