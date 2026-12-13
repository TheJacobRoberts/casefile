import { useEffect, useState } from "react";
import { api } from "./api";

export type Remote<T> =
  | { state: "loading" }
  | { state: "error"; message: string }
  | { state: "ok"; data: T };

// Fetches path whenever it changes; null means "do not fetch".
export function useApi<T>(path: string | null): Remote<T> {
  const [result, setResult] = useState<{ path: string | null; remote: Remote<T> }>({
    path: null,
    remote: { state: "loading" },
  });

  useEffect(() => {
    if (path === null) return;
    const ctl = new AbortController();
    api<T>(path, ctl.signal).then(
      (data) => setResult({ path, remote: { state: "ok", data } }),
      (err: unknown) => {
        if (ctl.signal.aborted) return;
        setResult({
          path,
          remote: { state: "error", message: err instanceof Error ? err.message : String(err) },
        });
      },
    );
    return () => ctl.abort();
  }, [path]);

  // Stale results for a previous path count as loading.
  return result.path === path ? result.remote : { state: "loading" };
}
