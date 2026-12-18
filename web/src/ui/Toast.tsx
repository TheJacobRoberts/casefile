import { createContext, useCallback, useEffect, useContext, useRef, useState, type ReactNode } from "react";

const TOAST_MS = 4000;

type Toast = { id: number; message: string };
const ToastContext = createContext<(message: string) => void>(() => {});

/** Returns a function that shows a short, polite confirmation. */
export function useToast(): (message: string) => void {
  return useContext(ToastContext);
}

// Hosts the live region the toasts appear in and removes each after a few
// seconds. Rendered once near the root.
export function ToastHost({ children }: { children: ReactNode }) {
  const [toasts, setToasts] = useState<Toast[]>([]);
  const next = useRef(0);
  const timers = useRef(new Set<ReturnType<typeof setTimeout>>());
  useEffect(() => {
    const pending = timers.current;
    return () => pending.forEach(clearTimeout);
  }, []);
  const push = useCallback((message: string) => {
    const id = next.current++;
    setToasts((t) => [...t, { id, message }]);
    const timer = setTimeout(() => {
      timers.current.delete(timer);
      setToasts((t) => t.filter((x) => x.id !== id));
    }, TOAST_MS);
    timers.current.add(timer);
  }, []);
  return (
    <ToastContext.Provider value={push}>
      {children}
      <div role="status" aria-live="polite" className="toast-host">
        {toasts.map((t) => (
          <p key={t.id} className="toast">
            {t.message}
          </p>
        ))}
      </div>
    </ToastContext.Provider>
  );
}
