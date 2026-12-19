import { X } from "lucide-react";
import { createContext, useCallback, useContext, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { Icon } from "./Icon";

// How long a toast stays, counted only while the pointer and focus are away
// from it (WCAG 2.2.1: hovering or focusing it stops the clock).
export const TOAST_MS = 6000;
// At most this many show at once; later ones wait their turn.
export const TOAST_MAX = 3;

type Toast = { id: number; message: string };
const ToastContext = createContext<(message: string) => void>(() => {});

/** Returns a function that shows a short, polite confirmation. */
export function useToast(): (message: string) => void {
  return useContext(ToastContext);
}

function ToastItem({ message, onDismiss, onPress }: { message: string; onDismiss: () => void; onPress: () => void }) {
  // Hovering the toast or focusing something in it pauses the countdown; the
  // time left is kept, so leaving resumes rather than restarts.
  const [paused, setPaused] = useState(false);
  const left = useRef(TOAST_MS);
  const dismiss = useRef(onDismiss);
  dismiss.current = onDismiss;
  useEffect(() => {
    if (paused) return;
    const started = Date.now();
    const timer = setTimeout(() => dismiss.current(), left.current);
    return () => {
      clearTimeout(timer);
      left.current -= Date.now() - started;
    };
  }, [paused]);
  return (
    <div
      className="toast"
      onMouseEnter={() => setPaused(true)}
      onMouseLeave={() => setPaused(false)}
      onFocus={() => setPaused(true)}
      onBlur={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget)) setPaused(false);
      }}
    >
      <p>{message}</p>
      <button type="button" className="toast-close" aria-label="Dismiss notification" onClick={onPress}>
        <Icon icon={X} />
      </button>
    </div>
  );
}

// Hosts the live region the toasts appear in. Rendered once near the root. A
// toast never takes focus: it is announced politely and is out of the way
// until someone tabs to its button. The region is role="log" (a polite live
// region that appends) rather than role="status" because the case and
// approvals pages each already have one status line, and a second one would
// make every "the status" query ambiguous.
export function ToastHost({ children }: { children: ReactNode }) {
  const [toasts, setToasts] = useState<Toast[]>([]);
  const next = useRef(0);
  const host = useRef<HTMLDivElement>(null);
  // What held focus before it entered the notifications, so a dismissed toast
  // can hand focus back instead of dropping it to the page body.
  const origin = useRef<HTMLElement | null>(null);
  // Set when the dismiss button that was pressed had focus: the place it held
  // among the visible toasts, so the one that moves up into it takes focus.
  const refocus = useRef<number | null>(null);
  const keepOrigin = useRef(false);
  const push = useCallback((message: string) => {
    setToasts((t) => [...t, { id: next.current++, message }]);
  }, []);
  const remove = (id: number) => setToasts((t) => t.filter((x) => x.id !== id));
  const press = (id: number) => {
    const buttons = [...(host.current?.querySelectorAll<HTMLElement>(".toast-close") ?? [])];
    const at = buttons.findIndex((b) => b === document.activeElement);
    refocus.current = at >= 0 ? at : null;
    remove(id);
  };
  useLayoutEffect(() => {
    const at = refocus.current;
    if (at === null) return;
    refocus.current = null;
    const buttons = host.current?.querySelectorAll<HTMLElement>(".toast-close");
    const target = buttons?.[at];
    if (target) {
      // The pressed button is already gone, so this focus looks like one from outside: keep the origin.
      keepOrigin.current = true;
      target.focus();
      keepOrigin.current = false;
      return;
    }
    // No toast left to move to: back to where focus came from, or the page.
    const back = origin.current?.isConnected ? origin.current : document.querySelector<HTMLElement>("main");
    if (back && back.tabIndex < 0 && !back.hasAttribute("tabindex")) back.tabIndex = -1; // <main> is not focusable by default
    back?.focus();
  }, [toasts]);
  return (
    <ToastContext.Provider value={push}>
      {children}
      <div
        ref={host}
        role="log"
        aria-live="polite"
        aria-label="Notifications"
        className="toast-host"
        onFocus={(e) => {
          // Only a move in from outside names the place to go back to.
          if (!keepOrigin.current && !e.currentTarget.contains(e.relatedTarget)) origin.current = e.relatedTarget instanceof HTMLElement ? e.relatedTarget : null;
        }}
      >
        {toasts.slice(0, TOAST_MAX).map((t) => (
          <ToastItem key={t.id} message={t.message} onDismiss={() => remove(t.id)} onPress={() => press(t.id)} />
        ))}
      </div>
    </ToastContext.Provider>
  );
}
