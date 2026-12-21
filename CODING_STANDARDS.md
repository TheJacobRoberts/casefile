# Coding standards

What review checks in every change, beyond the ticket's acceptance criteria. These are judgement calls; anything a machine can check lives in `make verify` instead (lint, `checks/`, `docs/links_test.go`, the dashboard and alert tests). A change that breaks one of these fails review.

## Claims match the code

Every guarantee written down is one the code keeps: doc comments, test names, `docs/`, runbooks, alert descriptions, the README and CLAUDE.md.

- A stated guarantee ("never delivered later", "redelivers nothing", "the table never exceeds the cap") is backed by a test that would fail without it, or reworded to what is true, with the bound and its precondition.
- Numbers say how they were obtained: measured (with the run), or extrapolated (with the basis). A range of runs is quoted as a range, not its best value.
- A test's name says what it proves, and no more.
- When behaviour changes, the section of `docs/design/` (and any runbook or alert text) that describes it changes in the same diff.

## Tests fail when the code is broken

- For each new guard, branch or ordering rule, removing or inverting it makes a test fail. Check this by mutation: break it, run the tests, restore it.
- A subtest asserts that its path actually ran (`r.Error == ""`, the expected call count), so it cannot pass vacuously.
- A test that guards a timeout or a hang fails by assertion within a deadline (run in a goroutine and `select`), never by hanging the binary.
- Assertions stay as strict as before: a refactor keeps role-based and exact-set checks rather than loosening them to text matches.
- Tests wait for a positive signal (the handler ran, the offset committed) before asserting a negative ("no case opened").
- Tests are repeatable: they pass under `go test -count=2` on the shared test containers.

## Failure behaviour is bounded and visible

- Every call to a network dependency has a timeout. Retries back off and have a ceiling.
- A loop that waits on something outside the process reports the underlying error while it waits, and gives up early on errors that cannot clear (bad credentials, unknown resource).
- Permission checks fail closed: a missing field denies.
- An alert's expression still fires when a series it compares against is absent (`unless`, not `and ... == 0`), and has a promtool case for that.
- A new lock is checked against every other writer of the same rows for lock order; the order is written in the design doc.

## Scope and voice

- The diff stays within the ticket. Problems noticed elsewhere are reported, not fixed.
- Text in tracked files is written for a reader of the repository in a neutral voice: no replies to a conversation, no details of who built it or why personally.
- Nothing from `PLAN.local.md` beyond technical scope reaches a tracked file.
- CLAUDE.md holds only what every agent needs on every task (invariants, commands, pointers). Area detail goes in `docs/design/`. A change never deletes another area's text.
- A hand-copied list that mirrors server code (option lists in `web/`, the permission mirror) carries a comment naming its source of truth.
- Shell scripts pass shellcheck. A pattern that detects output matches only the exact line the producer prints, not the producer's own source or a trace of it.

## Web UI

Mechanical rules live in `make verify` (tokens only, banned visual patterns, motion tokens); these are the judgement calls.

- jsdom is not evidence for focus, layout, scroll, contrast or forced colours: verify those in real Chrome. jsdom keeps focus on a disabled button where Chrome drops it to `<body>`, so a focus test drops focus first, the way a browser would.
- After any request, removal or dismissal, focus lands on a named element and never on `<body>`; code that restores focus yields to a user who has moved it.
- A test of CSS structure or cascade renders the real components, not a hand-built fixture that drifts from the markup.
- A guard over a list is tested in the middle of the list, not only at its ends, so swapping "next" for "previous" fails a test.
- A measured number in docs names the viewport and the run, and a range is quoted as a range.
