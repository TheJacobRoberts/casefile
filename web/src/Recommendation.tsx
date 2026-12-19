import { formatTime } from "./format";
import type { EvidenceTarget } from "./evidence";
import type { Recommendation as Advice } from "./types";
import { Badge, type Tone } from "./ui/Badge";

const VERDICT_LABELS: Record<string, string> = {
  fraud: "Likely fraud",
  legitimate: "Likely legitimate",
  needs_manual_triage: "Needs manual triage",
};

// The verdict is always written out; the tone only adds to it.
const VERDICT_TONE: Record<string, Tone> = { fraud: "danger", legitimate: "low", needs_manual_triage: "warn" };

// The triage agent's advice. Visually it is a dashed, labelled box, unlike the
// solid panels around it, and it carries the guardrail wording whenever it is
// shown, so it never reads as a decision or an action. An evidence ID that names
// a payment or timeline event on the page is a button that jumps to it; any
// other ID is plain text.
export function Recommendation({
  advice: r,
  resolve,
  onJump,
}: {
  advice: Advice;
  resolve: (id: string) => EvidenceTarget | null;
  onJump: (anchor: string) => void;
}) {
  return (
    <div className="advice">
      <p className="advice-label">Advice only</p>
      <p className="advice-guardrail">
        <em>Advice from an AI model, not a decision. The decision is yours; it cannot act on the account.</em>
      </p>
      <p className="advice-verdict">
        <Badge tone={VERDICT_TONE[r.verdict] ?? "warn"}>{VERDICT_LABELS[r.verdict] ?? r.verdict}</Badge>
        {r.verdict !== "needs_manual_triage" && <span className="mono">confidence {Math.round(r.confidence * 100)}%</span>}
      </p>
      <p className="advice-reasoning">{r.reasoning}</p>
      {r.evidence_ids.length > 0 && (
        <div className="advice-evidence">
          <span id="evidence-label">Evidence cited</span>
          <div role="group" aria-labelledby="evidence-label" className="evidence">
            {r.evidence_ids.map((id, i) => {
              const target = resolve(id);
              return target ? (
                <button
                  key={`${i}-${id}`}
                  type="button"
                  className="evidence-chip mono"
                  aria-label={`Show ${id} in ${target.where === "timeline" ? "the timeline" : "recent payments"}`}
                  onClick={() => onJump(target.anchor)}
                >
                  {id}
                </button>
              ) : (
                <code key={`${i}-${id}`} className="evidence-chip evidence-plain mono">
                  {id}
                </code>
              );
            })}
          </div>
        </div>
      )}
      <p className="advice-meta">
        <small>
          Model {r.model}, prompt {r.prompt_version}, written {formatTime(r.created_at)}
        </small>
      </p>
    </div>
  );
}
