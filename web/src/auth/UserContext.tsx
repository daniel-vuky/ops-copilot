import { createContext, useContext, type ReactNode } from "react";
import type { Me } from "../api/types";

/** SignedIn is what the gate gives the shell: the person and how to sign out. */
export type SignedIn = {
  user: Me;
  /** signOut ends the session; it rejects when the server could not do it. */
  signOut: () => Promise<void>;
};

const UserContext = createContext<SignedIn | null>(null);

/** UserProviderProps holds the signed-in value and the tree that reads it. */
export type UserProviderProps = { value: SignedIn; children: ReactNode };

/** UserProvider gives the shell the signed-in person (the gate renders it). */
export function UserProvider({ value, children }: UserProviderProps) {
  return <UserContext.Provider value={value}>{children}</UserContext.Provider>;
}

/** useUser returns the signed-in person; only the gate's children may call it. */
export function useUser(): SignedIn {
  const value = useContext(UserContext);
  if (value === null) {
    throw new Error("useUser needs a UserProvider");
  }
  return value;
}
