import { Check, Copy } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { formatTime } from "./format";
import { eventAnchor } from "./evidence";
import type { CaseEvent } from "./types";
import { Icon } from "./ui/Icon";

const EVENT_LABELS: Record<string, string> = {
  created: "Case opened",
  rule_hit: "Rule hit",
  assigned: "Assigned",
  reassigned: "Reassigned",
  commented: "Comment added",
  closed: "Case closed",
  reopened: "Case reopened",
  action_requested: "Action requested",
  action_approved: "Action approved",
  action_rejected: "Action rejected",
  action_executed: "Action executed",
  recommendation: "AI recommendation (advice only)",
};

export function eventLabel(type: string): string {
  return EVENT_LABELS[type] ?? type.replace(/_/g, " ");
}

export type ActorKind = "human" | "agent" | "system";

// The timeline API gives only the actor's id, not its kind, so the kind is
// derived here. Hand-copied from Go: the scorer writes as
// timeline.SystemActor ("scorer", internal/platform/timeline/timeline.go) and the
// triage agent is devusers.TriageAgent ("triage-agent",
// internal/platform/devusers/devusers.go). Every other actor is a signed-in human.
const SYSTEM_ACTORS = new Set(["scorer"]);
const AGENT_ACTORS = new Set(["triage-agent"]);

export function actorKind(actor: string): ActorKind {
  if (SYSTEM_ACTORS.has(actor)) return "system";
  if (AGENT_ACTORS.has(actor)) return "agent";
  return "human";
}

// A payload field holds identifiers when its key is "id" or ends in _id or _ids.
export function isIdKey(key: string): boolean {
  return /(^|_)ids?$/.test(key);
}

function detailValue(v: unknown): string {
  if (Array.isArray(v)) return v.map((x) => (typeof x === "object" && x !== null ? JSON.stringify(x) : String(x))).join(", ");
  return typeof v === "object" ? JSON.stringify(v) : String(v);
}

function isIdValue(v: unknown): v is string | number {
  return typeof v === "string" || typeof v === "number";
}

const NOTE_MS = 2000;

type CopyState = "idle" | "copied" | "failed";

// A mono identifier with a button that copies it. If the browser refuses the
// write (no clipboard API, not a secure context, permission denied) the text is
// selected instead and the note says so; "Copied" is shown only after a write
// that succeeded.
function CopyValue({ value, announce }: { value: string; announce: (msg: string) => void }) {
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

function Pair({ name, value, announce }: { name: string; value: unknown; announce: (msg: string) => void }) {
  let body: React.ReactNode;
  if (isIdKey(name) && isIdValue(value)) {
    body = <CopyValue value={String(value)} announce={announce} />;
  } else if (isIdKey(name) && Array.isArray(value) && value.length > 0 && value.every(isIdValue)) {
    body = (
      <span className="idlist">
        {value.map((v, i) => (
          <CopyValue key={`${i}-${v}`} value={String(v)} announce={announce} />
        ))}
      </span>
    );
  } else if (typeof value === "object" && !Array.isArray(value)) {
    body = <code className="mono">{detailValue(value)}</code>;
  } else {
    body = detailValue(value);
  }
  return (
    <>
      <dt>{name.replace(/_/g, " ")}</dt>
      <dd>{body}</dd>
    </>
  );
}

function Payload({ payload, announce }: { payload: CaseEvent["payload"]; announce: (msg: string) => void }) {
  if (!payload) return null;
  // A comment is prose: shown as written, not as a field.
  if (typeof payload.text === "string") return payload.text ? <p className="tl-text">{payload.text}</p> : null;
  const fields = Object.entries(payload).filter(([, v]) => v !== null && v !== "");
  if (fields.length === 0) return null;
  return (
    <dl className="pairs">
      {fields.map(([k, v]) => (
        <Pair key={k} name={k} value={v} announce={announce} />
      ))}
    </dl>
  );
}

// The case's events, oldest first, on a rail with one node per event. The
// node's shape shows who acted (circle human, diamond agent, square system) and
// the actor's kind is also written out, so shape and text carry it, not colour.
// highlight is the DOM id of the item an evidence chip just jumped to.
export function Timeline({
  events,
  highlight,
  onBlurItem,
}: {
  events: CaseEvent[];
  highlight: string | null;
  onBlurItem: (anchor: string) => void;
}) {
  const [note, setNote] = useState("");
  return (
    <>
      <ol className="timeline" role="list">
        {events.map((e) => {
          const kind = actorKind(e.actor);
          const anchor = eventAnchor(e.id);
          return (
            <li
              key={e.id}
              id={anchor}
              tabIndex={-1}
              data-hit={highlight === anchor ? "true" : undefined}
              onBlur={(ev) => {
                if (!ev.currentTarget.contains(ev.relatedTarget)) onBlurItem(anchor);
              }}
            >
              <span className="tl-node" data-kind={kind} aria-hidden="true" />
              <div className="tl-head">
                <strong>{eventLabel(e.type)}</strong>
                <span className="tl-actor">
                  by <span className="mono">{e.actor}</span> <span className="tl-kind">{`(${kind})`}</span>
                </span>
                <time dateTime={e.at}>{formatTime(e.at)}</time>
              </div>
              <Payload payload={e.payload} announce={setNote} />
            </li>
          );
        })}
      </ol>
      <p role="status" className="sr-only">
        {note}
      </p>
    </>
  );
}
