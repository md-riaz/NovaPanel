# 03 · Codex worker handoff

## Copy into the worker's task

> Implement NovaPanel Next phase **P<n>** from [01-worker-phases.md](01-worker-phases.md), on local worktree **<path>** based on **<full canonical SHA>**. Your exclusive files are **<paths>**. You are not alone in the codebase; do not revert another worker's edits, edit another workstream's files, or switch the canonical branch. Read the spec index, your phase, [02-acceptance.md](02-acceptance.md) and the current implementations. Consult the pinned framework docs before adding a mechanism. The old panel is reference only; for UI follow the prototype design, not its demo code. Implement the phase's missing deliverables, reuse existing working behavior, and exercise your slice with exact evidence. If an interface or ownership change is required, report the proposed delta and reproduction to the lead before crossing that boundary. Work through reversible blockers yourself. No hosted CI, tags, live VPS changes or deployment. Return a local commit and the handoff below, not a generic progress recap.

Fill in the placeholders explicitly before you send it. Do not tell every worker to build the whole spec. Pick one owner per phase; split a phase only at non-overlapping file/contract boundaries and record the split first. The lead owns integration, test orchestration, review, publishing, and next-target decisions. Workers own substantial implementation and its local tests.

## Worker return format

- **Phase / base SHA / resulting SHA / owned files:** exact identifiers and diff summary.
- **Contract:** behavior or invariants preserved, approval link for any interface change, framework facilities reused or documented gap.
- **Evidence:** table with scenario, command (or screenshot/link), environment, expected result, observed result and status. Identify fixtures vs real app/daemons.
- **Lifecycle update (if external state changes):** item/ownership proof and stable ID; create/admission, replay/crash, update/rollback, deletion/retention, serialization; what cold start or restart observes. Say N/A only when an aspect actually does not apply.
- **Remaining blockers / safe recovery:** first failing checkpoint with redacted diagnostics, tests not run and why, affected scopes and proposed next action. Do not tick release gates.
- **Integration notes:** dependencies, any required merge order, and planned lab assertions without changing shared scenario ownership.

## Lead merge checklist

- Review candidate diff against file ownership, signed-off scope and dependencies. Keep one canonical tip. Review concurrent collisions, rollback/cleanup boundaries, and tests that prove state after failure.
- Start with P0 contract decisions. Integrate in small reviewed commits, usually P4/P2 as the dependencies for P3, then P1/P5 and the P6 shared scenario updates as needed. UI can be reviewed while runtime work is underway. Do not publish changes during an exact-SHA candidate freeze unless cancelling/superseding that candidate is deliberate.
- Execute the integrated preflight before authorizing a hosted run. Keep each evidence row tied to its SHA. Report separately: UI, local lab, hosted acceptance, live VPS. Keep #183 open while any release gate is pending.
