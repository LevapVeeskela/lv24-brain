import { createContext, useContext, type PropsWithChildren } from "react";
import type { SessionStore } from "../model/SessionStore";

const SessionContext = createContext<SessionStore | null>(null);

/** Makes the one session store available to pages (provided in app/). */
export function SessionProvider({ session, children }: PropsWithChildren<{ session: SessionStore }>) {
  return <SessionContext.Provider value={session}>{children}</SessionContext.Provider>;
}

export function useSession(): SessionStore {
  const session = useContext(SessionContext);
  if (!session) throw new Error("SessionProvider is required");
  return session;
}
