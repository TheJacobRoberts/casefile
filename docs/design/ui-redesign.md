# Analyst UI redesign

The plan for restyling the `web/` analyst UI. It describes the target, not the current build: [ui.md](ui.md) stays the description of what exists and changes as each ticket lands. The spec is the GitHub issue that links this file; the build tickets are its sub-tickets.

## Why

The UI works and is well tested, but it is unstyled: system font, default controls, a `<dl>` for the case header, a numbered list for the timeline, a bare `<table>`. An analyst working a queue all day gets no hierarchy: score, status and assignee look the same, the AI advice looks like body text, and the timeline is a wall of `key: value; key: value`.

The goal is a tool that looks built on purpose: quiet, dense, fast, precise. Two things to avoid at the same time:

- **The unstyled look** (what exists now).
- **The generic "AI product" look**: purple-blue gradients, glassmorphism, oversized rounded cards with soft shadows, emoji or sparkle icons, a hero on the sign-in page, centred everything, stock illustrations.

## Direction: "case ledger"

A fraud backoffice is read like a ledger or a lab notebook: lots of small, exact facts, scanned quickly. The design leans on that.

**Principles**

1. **Information first.** Dense but not cramped; rows over cards. Every pixel of chrome has to earn its place.
2. **Colour means something.** The surface is neutral. Colour appears only for state (case status, score severity, action state, verdict) and for one accent used for focus, links and the primary button.
3. **Numbers and identifiers are typographic objects.** Scores, amounts, account and event IDs use a monospace face with tabular figures, so columns align and IDs are recognisable at a glance.
4. **The AI is labelled, not decorated.** The recommendation is visually distinct (a dashed outline and an "Advice only" label, no sparkle or gradient) and always carries the existing guardrail wording. The treatment must never make it look like a decision or an action.
5. **Motion explains.** Short, ease-out transitions that show where something came from or went. Nothing bounces, nothing loops, and everything respects `prefers-reduced-motion`.
6. **Keyboard first.** An analyst should be able to triage a queue without the mouse.

**Visual language**

| Element | Decision |
|---|---|
| Typefaces | IBM Plex Sans for text and IBM Plex Mono for data, self-hosted as WOFF2 (no CDN, so the dev stack works offline). Tabular figures on for every number. |
| Scale | 4 px spacing grid; type sizes 12, 13, 14 (base), 16, 20, 28. Base text is 14 px, dense and legible. |
| Surfaces | Warm off-white paper (`#f7f6f3`-ish) with white panels, or deep neutral graphite in dark mode. Separation by 1 px hairlines, not shadows. Shadows only on floating layers (menus, dialogs). |
| Radius | 4 px on controls, 6 px on panels and dialogs. Nothing fully round except status dots. |
| Accent | One deep ink-teal. Interactive state only. No gradients anywhere. |
| Semantic colour | Status (open, in review, closed), score severity (three steps, with the number always shown so colour is never the only signal), verdict, action state. Each pair is checked for 4.5:1 contrast in both themes. |
| Themes | Light and dark from the same tokens; follows `prefers-color-scheme`, with a manual override kept in `localStorage`. |
| Icons | A single outline set (Lucide, imported per icon), 16 px, 1.5 px stroke. Used for actions and states, never as decoration. |
| Components | Hand-built on CSS custom properties, native elements wherever they exist (`<dialog>`, `popover`, `<details>`). No component library; one small icon dependency only. |

**Signature details** (what stops it looking like boilerplate)

- **Score meter.** In the queue, the score is a number in mono plus a thin 3-segment bar, not a coloured pill.
- **Master-detail.** On wide screens the queue stays on the left and the open case slides in on the right, so triage never loses its place. Narrow screens fall back to two full pages.
- **Timeline rail.** A vertical hairline with a node per event; the node shape shows who acted (human, agent, system). Payload fields render as small labelled pairs, with IDs in mono and copyable, instead of a semicolon string.
- **Evidence chips.** Evidence IDs in a recommendation are chips that jump to and highlight the matching payment or event in the page.
- **Status line.** The case header is a single dense strip: rule, score meter, status, assignee, account, age. Detail timestamps move to a tooltip; the list shows relative time ("4 min ago") with the exact time on hover.
- **Skeletons, not "Loading…".** Placeholder shapes that match the final layout; no layout shift when data arrives.
- **Quiet confirmations.** Mutations show an inline toast ("Assigned to you"), not a page reload feel; the timeline gains the new entry with a short highlight.

## Screens

| Screen | Changes |
|---|---|
| Sign-in | Centred single panel, product name in mono, the dev-only warning as a persistent, plain notice (the wording stays). Dev users as a list of rows (name, role), not buttons in a bullet list. |
| Shell | Slim left rail (queue, approvals for leads, theme toggle) and a top strip with the identity menu and sign-out. The `dev sign-in` banner becomes a thin strip. |
| Queue | Segmented control for status, filter chips for rule and assignee, dense table with the score meter, status badge, assignee avatar-initials, relative time. Row focus, `j`/`k` to move, `Enter` to open, `/` to focus the filters. Empty state says what the filters excluded. |
| Case | Status line, an action bar (assign, comment, close, request freeze) instead of a stack of forms, with close and freeze opening a dialog that states the consequence. Then, in two columns: timeline and recommendation on the left; account context (payments, linked accounts) and action history on the right. |
| Approvals | A decision list: each request shows the case, who asked, the account state and the reason field inline. Approve and reject are visually distinct and need the reason, as now. A lead's own request still shows no Approve. |

## Constraints (not up for change)

- **No API or Go changes.** Everything is on the existing endpoints.
- **Behaviour is unchanged.** The permission mirror, the four-eyes rule, one in-flight mutation at a time, refetch after each success, and the server's error text in an alert all stay. The redesign is presentation and interaction.
- **The guardrail wording stays** on the recommendation: advice only, the decision is the analyst's.
- **Accessibility.** WCAG 2.2 AA: contrast, visible focus, full keyboard operation, correct roles and names, reduced motion, 200% zoom without loss.
- **Tests stay behavioural.** `App.test.tsx` and `Actions.test.tsx` assert through roles and accessible names. Where a redesign legitimately renames a control, the test changes with it in the same ticket; a ticket never loosens an assertion to make a restyle pass.
- **Hand-copied lists keep their source-of-truth comments** (rules, resolutions, dev users).
- **The Go image build never sees `web/`**; fonts and icons are bundled by Vite.
- **Synthetic data only**; the screenshots use the seed data.

## How it is built

Slices, each demoable on its own, in order:

1. Design foundation: tokens, fonts, themes, base primitives, applied to sign-in.
2. App shell and navigation.
3. Queue.
4. Case header and action bar.
5. Timeline and recommendation.
6. Account context and action history.
7. Approvals.
8. Motion and feedback.
9. Keyboard, responsive and accessibility pass.
10. Screenshots, README images and [ui.md](ui.md).

Slices 3, 4 and 7 can run in parallel once the shell exists; 5 and 6 follow 4.

## How it is verified

- `make verify` stays green on every ticket (typecheck, Vitest).
- Each ticket attaches `make screenshots` output (light and dark) for the screens it touches; Read displays the PNGs.
- An automated accessibility check (axe through the existing Playwright setup) runs against every screen in both themes in the final pass.
- Contrast pairs are listed in the token file and checked by a unit test, so a palette tweak that breaks AA fails CI.

## Not in scope

A component library, a router, new endpoints (users or rules lists, pagination), i18n, a mobile layout below tablet width, charts or analytics views, and any change to what the triage agent says or can do.
