import { Check, Copy } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { Icon } from "./ui/Icon";

const NOTE_MS = 2000;

type CopyState = "idle" | "copied" | "failed";

// A mono identifier with a button that copies it. If the browser refuses the
// write (no clipboard API, not a secure context, permission denied) the text is
// selected instead and the note says so; "Copied" is shown only after a write
// that succeeded.
export function CopyValue({ value, announce }: { value: string; announce: (msg: string) => void }) {
  const [state, setState] = useState<CopyState>("idle");
  const text = useRef<HTMLElement>(null);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);

  async function copy() {
    let next: CopyState = "copied";
    try {
      await navigator.clipboard.writeText(value);
    } catch {
      next = "failed";
      const sel = window.getSelection();
      if (sel && text.current) {
        const range = document.createRange();
        range.selectNodeContents(text.current);
        sel.removeAllRanges();
        sel.addRange(range);
      }
    }
    setState(next);
    announce(next === "copied" ? `Copied ${value}` : `Could not copy ${value}; it is selected, press Ctrl or Command C`);
    clearTimeout(timer.current);
    timer.current = setTimeout(() => setState("idle"), NOTE_MS);
  }

  return (
    <span className="idval">
      <code ref={text} className="mono">
        {value}
      </code>
      <button type="button" className="copy" aria-label={`Copy ${value}`} onClick={copy}>
        <Icon icon={state === "copied" ? Check : Copy} />
      </button>
      {state !== "idle" && (
        <span className="copy-note" aria-hidden="true">
          {state === "copied" ? "Copied" : "Copy failed, text selected"}
        </span>
      )}
    </span>
  );
}
