import { createContext, useContext } from "react";
import type { Me } from "./types";
import type { Remote } from "./useApi";

// The signed-in user as GET /v1/me reports it.
export const MeContext = createContext<Remote<Me>>({ state: "loading" });

export function useMe(): Me | undefined {
  const me = useContext(MeContext);
  return me.state === "ok" ? me.data : undefined;
}
