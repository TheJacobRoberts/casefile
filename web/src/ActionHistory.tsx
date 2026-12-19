import { formatTime } from "./format";
import type { CaseAction } from "./types";
import { Badge, type Tone } from "./ui/Badge";

// An action's state as a badge: the word is always shown, the tone only adds
// to it. The states are internal/casework's (requested, approved, rejected,
// executed).
export const ACTION_TONE: Record<string, Tone> = { requested: "warn", approved: "review", rejected: "danger", executed: "low" };

// The case's actions, in the order the API sends them.
export function ActionHistory({ actions }: { actions: CaseAction[] }) {
  return (
    <ul className="actions" role="list">
      {actions.map((a) => (
        <li key={a.id}>
          <div className="act-head">
            <strong>{a.kind}</strong>
            <Badge tone={ACTION_TONE[a.state] ?? "closed"}>{a.state}</Badge>
            <time dateTime={a.requested_at}>{formatTime(a.requested_at)}</time>
          </div>
          <p className="act-who">
            requested by <span className="mono">{a.requested_by}</span>
            {a.decided_by && (
              <>
                , decided by <span className="mono">{a.decided_by}</span>
              </>
            )}
          </p>
          {a.decision_reason && <p className="act-reason">{a.decision_reason}</p>}
        </li>
      ))}
    </ul>
  );
}
