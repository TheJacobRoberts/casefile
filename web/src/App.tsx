import { useEffect, useState, useSyncExternalStore } from "react";
import { Approvals } from "./Approvals";
import { CaseDetail } from "./CaseDetail";
import { INITIAL_VIEW, Queue } from "./Queue";
import { Shell } from "./Shell";
import { SignIn } from "./SignIn";
import { getToken, subscribe } from "./auth";
import { MeContext } from "./me";
import { can } from "./permissions";
import type { Me } from "./types";
import { useTitle } from "./useTitle";
import { ToastHost } from "./ui/Toast";
import { useMediaQuery } from "./ui/useMediaQuery";
import { useApi } from "./useApi";

// Wide enough to hold the queue and an open case side by side (the rail plus
// --width-queue, --width-case, the gap and the page padding come to about
// 80rem). Below it the queue and the case are two pages. The same width is not repeated in CSS: the layout
// switch is done here.
const WIDE = "(min-width: 80rem)";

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
  const caseId = match ? match[1] : null;
  useTitle(hash === "#/approvals" ? "Approvals" : caseId ? `Case ${caseId}` : "Case queue");
  const wide = useMediaQuery(WIDE);
  // The queue's filters and cursor live here so they survive the queue being
  // replaced by a case page on the two-page layout.
  const [view, setView] = useState(INITIAL_VIEW);
  // Bumped when a case changed, so the queue beside it shows the new state.
  const [queueReload, setQueueReload] = useState(0);

  const queue = (
    <Queue view={view} setView={setView} openId={wide ? caseId : null} onOpen={(id) => go(`#/cases/${id}`)} reload={queueReload} />
  );
  let page;
  if (hash === "#/approvals") {
    page = <Approvals />;
  } else if (wide) {
    page = (
      <div className="split">
        <div className="split-queue">{queue}</div>
        <div className="split-detail">
          {caseId ? (
            // key is defensive: useApi already unmounts the controls while a new case loads.
            <CaseDetail key={caseId} id={caseId} onChanged={() => setQueueReload((n) => n + 1)} />
          ) : (
            <p className="split-empty muted">
              Select a case to read it here. Press <kbd>j</kbd> or <kbd>k</kbd> to move through the queue, <kbd>Enter</kbd> to open.
            </p>
          )}
        </div>
      </div>
    );
  } else if (caseId) {
    page = <CaseDetail key={caseId} id={caseId} onBack={() => go("#/")} focusHeading />;
  } else {
    page = queue;
  }

  return (
    <MeContext.Provider value={me}>
      <ToastHost>
        <Shell
          section={hash === "#/approvals" ? "approvals" : "queue"}
          user={user}
          showApprovals={can(user, "approve", { requestedBy: "someone" })}
          go={go}
        >
          {me.state === "error" && <p role="alert">Could not load your account: {me.message}</p>}
          {page}
        </Shell>
      </ToastHost>
    </MeContext.Provider>
  );
}
