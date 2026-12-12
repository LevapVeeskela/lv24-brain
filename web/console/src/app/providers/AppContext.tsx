import { createContext, useContext, type PropsWithChildren } from "react";
import type { SessionStore } from "@/entities/session";
import type { PreferencesStore } from "../model/PreferencesStore";

export interface AppServices {
  session: SessionStore;
  preferences: PreferencesStore;
  /** The development stub principal is active (vite dev only): the shell marks it. */
  devStub: boolean;
}

const AppContext = createContext<AppServices | null>(null);

export function AppProvider({ services, children }: PropsWithChildren<{ services: AppServices }>) {
  return <AppContext.Provider value={services}>{children}</AppContext.Provider>;
}

export function useApp(): AppServices {
  const value = useContext(AppContext);
  if (!value) throw new Error("AppProvider is required");
  return value;
}
