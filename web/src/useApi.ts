import { useEffect, useRef, useState } from "react";
import { api } from "./api";

export type Remote<T> =
  | { state: "loading" }
  | { state: "error"; message: string }
  | { state: "ok"; data: T };

// Fetches path whenever it changes; null means "do not fetch". Bumping reload
// refetches the same path and keeps showing the old data until the new answer
// arrives.
export function useApi<T>(path: string | null, reload = 0): Remote<T> {
  const [result, setResult] = useState<{ path: string | null; remote: Remote<T> }>({
    path: null,
    remote: { state: "loading" },
  });

  useEffect(() => {
    if (path === null) return;
    const ctl = new AbortController();
    // A response that arrives after the path changed (or the component went
    // away) must not overwrite a newer one, even if the transport ignored the
    // abort.
    api<T>(path, ctl.signal).then(
      (data) => {
        if (!ctl.signal.aborted) setResult({ path, remote: { state: "ok", data } });
      },
      (err: unknown) => {
        if (ctl.signal.aborted) return;
        setResult({
          path,
          remote: { state: "error", message: err instanceof Error ? err.message : String(err) },
        });
      },
    );
    return () => ctl.abort();
  }, [path, reload]);

  // Stale results for a previous path count as loading.
  return result.path === path ? result.remote : { state: "loading" };
}

export type SubmitResult = "ok" | "failed" | "ignored";

export interface Submitter {
  pending: boolean;
  error: string | null;
  // run executes fn unless a request is already in flight (a ref, so even two
  // clicks in the same tick post once). It resolves "ok" or "failed", or
  // "ignored" when another request was already in flight and fn never ran.
  run: (fn: () => Promise<unknown>) => Promise<SubmitResult>;
  // Forgets the last error (a dialog opened or cancelled, so it is not stale).
  dismiss: () => void;
}

export function useSubmit(): Submitter {
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const busy = useRef(false);

  async function run(fn: () => Promise<unknown>): Promise<SubmitResult> {
    if (busy.current) return "ignored";
    busy.current = true;
    setPending(true);
    setError(null);
    try {
      await fn();
      return "ok";
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      return "failed";
    } finally {
      busy.current = false;
      setPending(false);
    }
  }
  return { pending, error, run, dismiss: () => setError(null) };
}
