import { SEVERITY_FILLED, SEVERITY_LABEL, severity } from "./severity";

// The score as a mono number and a three-step bar. Severity is carried by the
// number, how many segments are filled, and text for assistive technology;
// colour only tints the filled segments.
export function ScoreMeter({ score }: { score: number }) {
  const sev = severity(score);
  return (
    <span className={`score score-${sev}`} title={`${SEVERITY_LABEL[sev]} severity`}>
      <span className="score-num mono">{score}</span>
      <span className="meter" aria-hidden="true">
        {[1, 2, 3].map((n) => (
          <span key={n} className={n <= SEVERITY_FILLED[sev] ? "meter-seg meter-on" : "meter-seg"} />
        ))}
      </span>
      <span className="sr-only">{SEVERITY_LABEL[sev]} severity</span>
    </span>
  );
}
