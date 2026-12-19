// Every semantic foreground/background pair the UI uses, as token names in
// tokens.css. contrast.test.ts checks each against 4.5:1 in both themes, so a
// palette edit that breaks AA fails CI. Add a pair here when a component uses a
// new combination.
export const CONTRAST_PAIRS: ReadonlyArray<readonly [fg: string, bg: string]> = [
  ["--ink", "--bg"],
  ["--ink", "--panel"],
  ["--ink-muted", "--bg"],
  ["--ink-muted", "--panel"],
  ["--accent", "--bg"],
  ["--accent", "--panel"],
  ["--accent", "--accent-wash"],
  ["--accent-ink", "--accent"],
  ["--status-open-fg", "--status-open-bg"],
  ["--status-review-fg", "--status-review-bg"],
  ["--status-closed-fg", "--status-closed-bg"],
  ["--sev-low-fg", "--sev-low-bg"],
  ["--sev-med-fg", "--sev-med-bg"],
  ["--sev-high-fg", "--sev-high-bg"],
  ["--warn-fg", "--warn-bg"],
  ["--danger-fg", "--danger-bg"],
  ["--danger-fg", "--panel"],
  ["--danger-fg", "--bg"],
  ["--ink", "--accent-wash"],
  // Toast: ink on panel, its dismiss icon in muted ink on panel, and on the wash when hovered.
  // Timeline meta text and payload labels inside a highlighted item.
  ["--ink-muted", "--accent-wash"],
];

// Borders that mark an input, button, toggle or dialog edge. WCAG 1.4.11 asks
// 3:1 against the surface they sit on.
export const NON_TEXT_PAIRS: ReadonlyArray<readonly [fg: string, bg: string]> = [
  ["--hairline-strong", "--bg"],
  ["--hairline-strong", "--panel"],
  // Timeline nodes: filled (human, agent) or outlined (system) in ink.
  ["--ink", "--bg"],
  ["--ink", "--panel"],
  // Filled score-meter segments, against the page behind the queue.
  ["--sev-low-fg", "--bg"],
  ["--sev-med-fg", "--bg"],
  ["--sev-high-fg", "--bg"],
];
