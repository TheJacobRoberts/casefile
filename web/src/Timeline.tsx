import { useState } from "react";
import { formatTime } from "./format";
import { eventAnchor } from "./evidence";
import type { CaseEvent } from "./types";
import { CopyValue } from "./CopyValue";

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
// highlight is the DOM id of the item an evidence chip just jumped to. An item
// that was not in the list when the timeline first showed (it arrived with a
// refetch after a change) carries data-new, which plays a one-off wash fade;
// that is decoration, separate from data-hit, and the list as first loaded
// never gets it.
export function Timeline({
  events,
  highlight,
  onBlurItem,
  announce,
}: {
  events: CaseEvent[];
  highlight: string | null;
  onBlurItem: (anchor: string) => void;
  // Says a copy outcome through the page's one status line.
  announce: (msg: string) => void;
}) {
  const [first] = useState(() => new Set(events.map((e) => e.id)));
  return (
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
            data-new={first.has(e.id) ? undefined : "true"}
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
            <Payload payload={e.payload} announce={announce} />
          </li>
        );
      })}
    </ol>
  );
}
