import { useEffect, useState, useSyncExternalStore } from "react";
import { Approvals } from "./Approvals";
import { CaseDetail } from "./CaseDetail";
import { Queue } from "./Queue";
import { Shell } from "./Shell";
import { SignIn } from "./SignIn";
import { getToken, subscribe } from "./auth";
import { MeContext } from "./me";
import { can } from "./permissions";
import type { Me } from "./types";
import { useApi } from "./useApi";

// Three views, so a hash is all the routing needed: "#/", "#/cases/<id>" or
// "#/approvals".
function useHash(): [string, (h: string) => void] {
  const [hash, setHash] = useState(window.location.hash);
  useEffect(() => {
    const on = () => setHash(window.location.hash);
    window.addEventListener("hashchange", on);
    return () => window.removeEventListener("hashchange", on);
  }, []);
  return [hash, (h) => (window.location.hash = h)];
}

export function App() {
  const token = useSyncExternalStore(subscribe, getToken);
  // Keyed by token so a different user never sees the previous user's identity.
  return token ? <SignedIn key={token} /> : <SignIn />;
}

function SignedIn() {
  const [hash, go] = useHash();
  const me = useApi<Me>("/v1/me");
  const user = me.state === "ok" ? me.data : undefined;

  const match = /^#\/cases\/([^/]+)$/.exec(hash);
  return (
    <MeContext.Provider value={me}>
      <Shell
        section={hash === "#/approvals" ? "approvals" : "queue"}
        user={user}
        showApprovals={can(user, "approve", { requestedBy: "someone" })}
        go={go}
      >
        {me.state === "error" && <p role="alert">Could not load your account: {me.message}</p>}
        {match ? (
          <CaseDetail id={match[1]} onBack={() => go("#/")} />
        ) : hash === "#/approvals" ? (
          <Approvals />
        ) : (
          <Queue onOpen={(id) => go(`#/cases/${id}`)} />
        )}
      </Shell>
    </MeContext.Provider>
  );
}
