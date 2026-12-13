import { useEffect, useState, useSyncExternalStore } from "react";
import { CaseDetail } from "./CaseDetail";
import { Queue } from "./Queue";
import { SignIn } from "./SignIn";
import { getToken, setToken, subscribe } from "./auth";

// Two views, so a hash is all the routing needed: "#/" or "#/cases/<id>".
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
  const [hash, go] = useHash();

  if (!token) return <SignIn />;

  const match = /^#\/cases\/([^/]+)$/.exec(hash);
  return (
    <main>
      <header>
        <h1>Casefile</h1>
        <span className="banner">dev sign-in</span>
        <button type="button" onClick={() => setToken(null)}>
          Sign out
        </button>
      </header>
      {match ? (
        <CaseDetail id={match[1]} onBack={() => go("#/")} />
      ) : (
        <Queue onOpen={(id) => go(`#/cases/${id}`)} />
      )}
    </main>
  );
}
