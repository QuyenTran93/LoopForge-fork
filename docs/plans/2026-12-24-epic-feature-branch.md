---
id: 2026-12-24-epic-feature-branch
title: "Epic feature branch: child-issue MRs go into the epic branch, the epic MR goes into the main branch"
status: active
parent_issue: issue-1798092599037888152 (#71)
plan_run: —
supersedes:
---
# Epic feature branch: child-issue MRs go into the epic branch, the epic MR goes into the main branch

> Analysis based on code `origin/main@1bc90d51` (2026-12-24). Every file/function cited below was re-read in this run.
> **Revision 2 (2026-12-24, owner feedback):** the platform auto-merge of child work branches into the epic branch (old D2: widening `integrateScheduledRun`/`scheduledIntegratePending`, new `EpicIntegration` flag) is **dropped**. Each child merges into the epic branch through **its own implement LOOP** (MR work → `feature/epic-N`, review, merge-check / merge / verify-merged with target = epic branch). The parent (epic) uses its own LOOP to open, review and merge `feature/epic-N` → main.

## Background & analysis

### Goal (measurable)
- 100% of child issues (`ParentID != ""`) are dispatched with `BaseBranch` and MR target = the parent's epic branch, never the main branch.
- 100% of parent issues (epics) target the repository's `DefaultBranch`.
- A child becomes `done` only when its run succeeds; with the standard implement LOOP (merge-check → merge → verify-merged) the run only succeeds after its MR has been merged into the epic branch, because every MR node/gate now targets the epic branch.
- The epic branch exists on the remote before the first child runs; otherwise the child dispatch is rejected with a clear 409.
- For child issues, `Repository.IntegrateBranch` is never used, even for scheduled runs.
- A deleted epic branch is never silently recreated from main: the run fails with a clear error.

### Users / jobs
- **Epic owner**: creates the parent, binds repositories, creates children; wants one epic → main MR.
- **Reviewer**: reviews each child MR into the epic branch inside the child LOOP, then one epic → main MR inside the parent LOOP.
- **LOOP agent**: needs a correct prompt (base + MR target = epic branch for a child; existing work branch = epic, target = main for the parent). Its merge nodes merge the MR the prompt names; the default rule "do not merge the default branch without explicit authorization" is unchanged.
- **aiSchedules**: still picks up child issues; they run on the epic branch and skip the scheduled `IntegrateBranch` flow.

### Current state in code (verified)
| Area | Location | Current behavior | Gap |
|---|---|---|---|
| Parent/child relation | `domain.Issue.ParentID`; `UnmetIssuePrerequisites` (`internal/domain/issue_dependency.go`); `IssuesRepo.issueHasChildren` (`internal/repo/issue_dependencies.go:82`) | The parent waits for every non-cancelled child to be `Completed()` | No change (kept). |
| Saving an issue | `issuesHandlers.issues` (`internal/httpapi/issues.go:~260-436`): `bindIssueRepositories` → `normalizeIssueRepositoryBranches` → `PutIssueWithRelations` | `RepositoryBranches`/`BaseBranch` only come from user input | No epic branch is created or recorded. |
| Branch rules | `issueSharedBranch` (`internal/httpapi/issue_base_branch.go:44`), `normalizeIssueRepositoryBranches`; `domain.ValidNewWorkBranchName`, `DefaultWorkBranchPrefix="feature/"`, `WorkBranchNaming{Mode,Prefix}` (`internal/domain/work_branch.go`) | Reject shared branches as work branches | Reused to validate the epic name; the epic branch must also be rejected as a child's manual work branch. |
| Remote branch ops outside a run | `Engine.gitContextForRepository` (`internal/engine/workspace_cleanup.go:366`), `gitwork.RequireNewWorkBranchOnRemote` / `DeleteRemoteWorkBranch` (`internal/gitwork/workbranch.go`) | ls-remote / push from a temp dir with the user's SSH key or HTTP credential | No "ensure branch X from Y" helper yet. |
| Dispatch | `planIssueDispatch` (`internal/httpapi/dispatch.go:82-224`) | `BaseBranch=DefaultBranch`; scheduled && !RequireExisting → `IntegrateBranch=BaseBranch=Repository.IntegrateBranch`; `WorkBranchForRepository` → `WorkBranch` + `RequireExistingWorkBranch` | Never looks at the parent. |
| Prompt | `dispatchIssue` (`dispatch.go:300-318`) | Prints `base branch`, `merge request target branch: {BaseBranch}`, `existing work branch … create or update its MR targeting {BaseBranch}`, plus a "scheduled integration branch" block when `IntegrateBranch` is set | Needs a short epic context line for a child. |
| Engine prompt / env | `engine/prompt.go:66,72,235`, `execution_scope.go:98,130` (`AGENTFLOW_BASE_BRANCH`) all use `repositoryBaseBranch(rc)` | Follow `BaseBranch` | Correct once `BaseBranch` = epic: the merge-check / merge / verify-merged nodes get "PR/MR target `feature/epic-N`". |
| Checkout | `prepareRepository` (`internal/engine/repository_workspace.go:147-290`) | Clones `--branch {BaseBranch}`; on failure only seeds when the repo is empty or `shouldSeedIntegrateBranch` (`IntegrateBranch == BaseBranch`) | With `IntegrateBranch=""` a missing epic branch is **not** recreated, but the error is a raw `git clone` failure. Needs a clear message. |
| Gate mode=mr | `verifyRunMRs` (`internal/engine/gate_mr.go:39-85`), `mrCoverageProblem` | Looks up MRs work → `repositoryBaseBranch(rc)`; accepts an open MR at the tip or a **merged** MR at the tip | Correct once `BaseBranch` = epic: the review gate needs MR → epic and the verify-merged gate needs it merged into the epic. |
| Post-LOOP scheduled merge | `integrateScheduledRun` (`integrate.go:53`) skips rcs with empty `IntegrateBranch`; `scheduledIntegratePending` (`lifecycle.go:97`) needs a non-empty `IntegrateBranch`; `autoAssignRunnerCapabilities` (`runner_auto_assign.go:99`) only needs `SupportsIntegrate` when some rc has `IntegrateBranch` | Scheduled flow only | **No change**: with `IntegrateBranch=""` for children (and the parent), all three are already no-ops. |
| Delivery → done | `DeliveryRepo.MarkIssueDeliveredFromSOP` (`internal/repo/delivery.go:172`) once the run is `succeeded` | Independent of MR merge | No change: the child LOOP's verify-merged gate is what makes "succeeded" mean "merged into the epic". |
| MR label | `ClassifyMRDeliveryState` (`internal/domain/mr.go`) | A merge into a non-default branch → "integrated" | Unchanged (out of scope, D5). |

### Domain model (sketch)
```
Issue P (epic) — has ≥1 child (ParentID = P.ID), repositories R1..Rn
  P.RepositoryBranches[Ri] = epicBranch(P, Ri)   // "feature/epic-<P.Number>" or "<WorkBranchNaming.Prefix>epic-<P.Number>"
Issue C (child) — ParentID = P.ID
  dispatch: rc.BaseBranch = P.WorkBranchForRepository(Ri), rc.IntegrateBranch = "", rc.WorkBranch generated as today
  C's LOOP: push work → MR work → epic → review → merge-check → merge → verify-merged (all target = epic)
  run succeeded ⇒ MarkIssueDeliveredFromSOP ⇒ C done
Issue P dispatch (all children done/closed): rc.WorkBranch = epic, RequireExistingWorkBranch = true, BaseBranch = DefaultBranch, IntegrateBranch = ""
  P's LOOP: MR epic → main → review → merge → verify-merged
```
- **Source of truth for "the epic branch of P in repo R"** = `P.WorkBranchForRepository(R)`. No new table/column, no new `RepositoryContext` field. If the user already set a valid manual branch for P, it is kept and treated as the epic branch (assumption in the brief: do not overwrite).
- An issue that **has children** plays the parent role (even if it also has a `ParentID`). Proper nested epics are backlog D3.

### Scope
In scope: create/record the epic branch on save (FR1, FR2, FR7); child dispatch on the epic branch incl. scheduled runs and the 409 (FR3, FR4); parent dispatch on the epic branch toward main (FR6); a clear error instead of recreation when the epic branch is gone; gate/verify-merged checked against the epic branch; docs; tests.
Out of scope / non-goals: **any platform auto-merge** (no change to `integrateScheduledRun`, `scheduledIntegratePending`, `mergeWorkBranchIntoIntegrate`, `requeueIntegrationConflict`; no `EpicIntegration` flag); no change to the agent merge rule in the default prompt; manual "MR merged" condition in `UnmetIssuePrerequisites`; AI naming; scheduled integration for non-epic issues; the `ClassifyMRDeliveryState` label; workflow/template changes (merge nodes already exist in the implement LOOP); UI changes (the issue drawer already shows `RepositoryBranches`).

### Assumptions
- A1. The child/parent LOOP is the standard implement LOOP with review + merge-check + merge + verify-merged nodes. A custom LOOP without merge nodes makes the child `done` with an open MR into the epic; that is the LOOP owner's choice and is documented, not enforced.
- A2. The parent prompt asks the agent to create or update the epic MR targeting `DefaultBranch` — this is already the wording of the existing "existing work branch … create or update its MR targeting {BaseBranch}" line.
- A3. Remote unreachable from the control plane at save time (for example SSH reachable only from the runner): the save still succeeds with a `warnings` entry, nothing is recorded, a later child dispatch returns the FR4 409; saving again retries.
- A4. Nested epics and a new MR label are **not** done in this round (D3, D5 backlog). The child MR list in the parent prompt (D4) was approved later (Q2 = yes) and is implemented in QuyenTran93/LoopForge-fork#73.

### Open questions (owner)
- Q1 (D3): nested epics: should a middle epic's branch be cut from, and merged into, the grandparent's epic branch?
- Q2 (D4): should the parent prompt list every child MR (URL + state from `child.DeliveryMRs`)? **Decided (2026-12-28): yes** — implemented in QuyenTran93/LoopForge-fork#73.
- Q3 (D5): should child → epic MRs get their own label (for example "Merged to epic") instead of "integrated"?

## Decisions (2026-12-24)
- Transcript Q1 → **option 2** (epic owner): the platform creates the epic branch when the issue is saved (rejected: the agent creates it at run time; manual creation).
- Transcript Q2 → originally option 3 (platform auto-merge). **Replaced by owner feedback on the plan (2026-12-24, issue #71 description updated):** the child merges into the epic branch through **its own LOOP** (MR → review → merge-check / merge / verify-merged, target = epic). Rejected: platform auto-merge via the scheduled integration flow (previous revision of this plan) — it duplicates what the LOOP merge nodes already do, bypasses review of the child MR, and adds a shared flag/flow with regression risk for scheduled runs. Also rejected: a "merged" condition in prerequisites.
- Transcript Q3 → **option 1** (epic owner): child issues ignore `Repository.IntegrateBranch` even for scheduled runs.
- The parent (epic) opens, reviews and merges `feature/epic-N` → main through its own LOOP (owner feedback). No automatic epic → main merge by the platform.
- Planner decisions (implementation level):
  - The epic branch is stored in the parent's `RepositoryBranches` and read through `WorkBranchForRepository`. No new storage, no new run-context field.
  - Child: `rc.BaseBranch = epic`, `rc.IntegrateBranch = ""`. Because every MR node, the gate mode=mr and verify-merged read `repositoryBaseBranch(rc)`, they target the epic branch with no engine change.
  - A missing epic branch is never recreated: `prepareRepository` already does not seed when `IntegrateBranch != BaseBranch`; D2 only turns the raw clone failure into a clear message (generic for any non-default base branch, no flag).
  - Branch creation on save uses git (ls-remote + fetch the default branch + push the ref) from a temp dir with the saving user's credentials (`gitContextForRepository` pattern), not a provider REST API, so it works the same for GitHub, Gongfeng and plain git remotes.

## Architecture note
- **Target shape (actual repo)**: Go backend (`internal/`): `httpapi` (HTTP handlers, request validation, dispatch planning, run prompt), `engine` (run lifecycle, workspace checkout, gates), `gitwork` (git primitives), `domain` (pure types/rules), `repo` (storage). The web UI (`web/app/*.js`) is a separate static frontend that only uses the REST API. This work is **backend-only**; the UI-only frontend + backend service split with an API contract is kept.
- **Boundaries**:
  - `domain`: `EpicBranchName(number, repo)` (name from prefix + validation). Pure, unit-tested.
  - `gitwork`: `EnsureRemoteBranch(ctx, remote, branch, from) (created bool, err)`. No knowledge of issues.
  - `engine`: `Engine.EnsureRemoteBranch(ctx, userID, repo, branch, from)` wraps the credential context (reuses `gitContextForRepository`); `prepareRepository` error wording only. The integration flow, gates and lifecycle are **not** touched.
  - `httpapi`: `issues.go` save hook (`ensureEpicBranches`) and `planIssueDispatch` child/parent branching + prompt line.
- **Contracts**: no new REST endpoint, no new field on `Issue` or `RepositoryContext`. The issue save response may carry an additive `warnings: []string` (A3) — old clients ignore it. Errors: 400 for an invalid epic branch name or a child manual work branch equal to the epic branch (FR7); 409 for a child dispatch without an epic branch (FR4, exact message from the brief).
- **Evolution**: stable: the name format and storage in `RepositoryBranches`. May change in v2: nested epics (D3), the label (D5), moving branch creation to a background job.
- **Reuse**: `normalizeIssueRepositoryBranches`, `issueSharedBranch`, `ValidNewWorkBranchName`, `WorkBranchForRepository`, `gitContextForRepository`, `repositoryBaseBranch`, `verifyRunMRs`, the implement LOOP's merge nodes.
- **Clean code & debt policy**: no copy of branch logic; the child/parent decision lives in one helper (`issueEpicRole`). Allowed debt: epic branch creation runs synchronously in the save request with a timeout (≤ 15 s per repo); repayment trigger: p95 save latency on epics > 3 s → background job.
- **Risks & mitigations**:
  - Scheduled-run regression: children get `IntegrateBranch=""`, which existing code already treats as "no integration"; the existing `integrate_test.go`/dispatch tests must stay green, plus new cases for scheduled child and scheduled non-epic.
  - Deleted or force-pushed epic branch: no seeding; child checkout fails with a clear message; parent fails with "existing work branch … is unavailable".
  - Credentials missing at save time: warning plus the 409 at dispatch (A3).
  - Conflicts between parallel children: each child's LOOP sees its MR become unmergeable after a sibling merges; the existing merge-check node / repair loop resolves it against the epic branch (same as conflicts against main today).

## Items

### Checklist
| Dn | Title | Size | Status | Reason (required if backlog/dropped) | Split reason (required if S) | Deps |
|---|---|---|---|---|---|---|
| D1 | Create and record the epic branch when an issue is saved | M | todo | — | — | — |
| D2 | Dispatch child/parent on the epic branch, clear error when it is gone, gates on the epic branch, docs | M | todo | — | — | D1 |
| D3 | Nested epics (a middle epic cut from and merged into the grandparent epic) | M | backlog | needs owner decision (Q1) | — | D2 |
| D4 | Parent prompt lists child MRs (URL + state) | M | done | — (Q2 decided: yes; implemented in QuyenTran93/LoopForge-fork#73) | — | D2 |
| D5 | Separate MR label for child → epic merges ("Merged to epic") | M | backlog | needs owner decision (Q3); the brief keeps `ClassifyMRDeliveryState` unchanged | — | D2 |

Split D1/D2: together ≈ 1000–1100 lines; D1 adds a save-time remote side effect (new git helper + credential wrapper + save hook, `httpapi/issues.go` + `gitwork` + `engine/epic_branch.go`) that deserves its own review, while D2 changes run behaviour (`httpapi/dispatch.go` + `engine/repository_workspace.go` + docs). Rollout order is mandatory: D2's 409 would block every child until D1 records epic branches. Files do not overlap.

### D1 — Create and record the epic branch when an issue is saved
- Status: todo
- Goal: when an issue with ≥1 child and bound repositories is saved, or when a child is saved whose parent has no epic branch yet, the platform makes sure `feature/epic-<parentNumber>` (or `<Prefix>epic-<parentNumber>`) exists on each repository's remote, created from `DefaultBranch`, and records it in the parent's `RepositoryBranches` (plus `BaseBranch` when there is one repository).
- Acceptance criteria:
  1. Saving parent P (Number N, ≥1 child, repo R with DefaultBranch `main`, no prefix configured) creates `refs/heads/feature/epic-N` on R's remote at the tip of `main`, and stored P has `RepositoryBranches[R] == "feature/epic-N"` and `BaseBranch == "feature/epic-N"`.
  2. With two repos R1 and R2, each gets the branch from its own `DefaultBranch`; `BaseBranch` stays empty.
  3. If the branch already exists on the remote, it is not pushed again (no ref update) and is only recorded.
  4. A repo with `WorkBranchNaming{Mode:"prefix", Prefix:"epic/"}` gives `epic/epic-N`. `Mode:"ai"` still uses `DefaultWorkBranchPrefix` (no AI call).
  5. A name that fails `ValidNewWorkBranchName`, or equals a shared branch (`issueSharedBranch`: default/integrate/master/main), makes the save return 400 with a message naming the repo, and nothing is pushed.
  6. If P already has a branch recorded for R (manual or from an earlier save), it is kept, and no git call is made for R (so a deleted epic branch is never recreated by a save).
  7. Saving child C (`ParentID=P`) whose parent has no epic branch for some repo creates or records it and updates stored P. C's own `RepositoryBranches` are unchanged.
  8. Saving an issue without children and without `ParentID` does not touch any remote (no git call).
  9. Remote unreachable or credentials missing: the save still returns 200 with `warnings` naming the repo; nothing is recorded for that repo.
  10. Each repo's git operations are bounded by a timeout (≤ 15 s).
- Files:
  - `internal/domain/work_branch.go` (+ `EpicBranchName`), `internal/domain/work_branch_test.go`
  - `internal/gitwork/workbranch.go` (+ `EnsureRemoteBranch`), `internal/gitwork/workbranch_test.go`
  - `internal/engine/epic_branch.go` (new: `Engine.EnsureRemoteBranch`), `internal/engine/epic_branch_test.go`
  - `internal/httpapi/issue_epic_branch.go` (new: `ensureEpicBranches`), `internal/httpapi/issues.go` (hook after `bindIssueRepositories`, before persist), `internal/httpapi/issue_epic_branch_test.go`
- Approach:
  - `domain.EpicBranchName(number int, repo Repository) (string, error)`: prefix = `repo.WorkBranchNaming.Prefix` when `Mode==prefix`, else `DefaultWorkBranchPrefix`; name = prefix + `"epic-"` + N; validated with `ValidNewWorkBranchName`.
  - `gitwork.EnsureRemoteBranch(ctx, remote, branch, from string) (created bool, err error)`: `ValidateRemoteURL`; temp dir; `ls-remote --heads` (exists ⇒ false, nil); otherwise `git init` + `fetch --depth=1 origin from` + `push origin FETCH_HEAD:refs/heads/<branch>`; on a push race, re-run ls-remote and treat "exists" as success.
  - `Engine.EnsureRemoteBranch(ctx, userID, repo domain.Repository, branch, from)`: build the `RepositoryContext`, call `gitContextForRepository(ctx, userID, rc, remote)`, then the gitwork helper.
  - `issuesHandlers.ensureEpicBranches(c, v *domain.Issue) (parentUpdate *domain.Issue, warnings []string, err error)`:
    - (a) if `v` has children (`ProjectIssues` filtered by `ParentID==v.ID`), fill `v.RepositoryBranches` for each bound repo that has no branch;
    - (b) if `v.ParentID != ""`, load the parent and fill missing repos for the **parent's** bound repos, then persist the parent with `PutIssue` after `v` is stored.
    - Validate with `issueSharedBranch` before any push. Uses the requesting user's id for credentials. The engine call is a function field on the handler deps so tests stub it.
  - Add `warnings` to `writeIssueView`'s payload only when non-empty.
- Tests: unit tests for `EpicBranchName` (default prefix, custom prefix, AI mode → default, invalid). `EnsureRemoteBranch` against a local bare repo (creates; exists → no-op; `from` missing → error). httpapi tests for AC1–AC9 with a stubbed engine hook (no real network), including the 400 shared-name case, "recorded branch kept, no git call" and the warning case.
- Deps: — . Size: M (~500 lines). Lane: backend.
- Architecture fit: domain rule + gitwork primitive + engine credential wrapper + httpapi hook. No new endpoint.
- Out of scope: dispatch/prompt/checkout error/docs (D2); nested epic base (D3).

### D2 — Dispatch child/parent on the epic branch, clear error when it is gone, gates on the epic branch, docs
- Status: todo
- Goal: a child run checks out and targets the parent's epic branch (prompt, MR nodes, gate mode=mr, verify-merged), ignores `Repository.IntegrateBranch`, and its own LOOP merges its MR into the epic branch. A parent run continues the epic branch and targets `DefaultBranch`. A deleted epic branch fails clearly and is never recreated from main.
- Acceptance criteria:
  1. Child C of P (`P.RepositoryBranches[R]="feature/epic-N"`): `planIssueDispatch` gives `rc.BaseBranch == "feature/epic-N"`, `rc.IntegrateBranch == ""`, and `rc.WorkBranch` empty (generated as today).
  2. Same for a scheduled dispatch (`ScheduleJobID` set) when R has `IntegrateBranch="agentflow/integration"`: that value appears nowhere in the rc; `scheduledIntegratePending(run)` is false, so the run settles `succeeded` right after its graph (no platform merge), and `autoAssignRunnerCapabilities` does not demand `SupportsIntegrate` for it.
  3. Child with a deferred rerun (`RunDeferral.WorkBranches`) or its own manual work branch: `WorkBranch` + `RequireExistingWorkBranch` as today, `BaseBranch` = epic, `IntegrateBranch` = "".
  4. A child whose manual work branch for R equals the parent's epic branch ⇒ 400 (the epic branch is shared for its children).
  5. P has no branch for C's repo X ⇒ 409 `Parent issue #N has no epic branch for repository X; save the parent issue with repositories bound first`.
  6. The child prompt contains `base branch: feature/epic-N`, `merge request target branch: feature/epic-N` and one context line "this issue is part of epic #N; its MR targets the epic branch feature/epic-N, not <DefaultBranch>". It does not contain the "scheduled integration branch" block. The default agent rule about merging the default branch is unchanged.
  7. Parent P (has children, all done/closed): `rc.WorkBranch = "feature/epic-N"`, `RequireExistingWorkBranch = true`, `BaseBranch = DefaultBranch`, `IntegrateBranch = ""`, both scheduled and manual. The prompt shows "existing work branch: feature/epic-N … create or update its MR targeting main". P is still blocked while a child is not done (existing `UnmetIssuePrerequisites` behaviour, asserted by a test).
  8. Gate mode=mr for a child run queries MRs `work → feature/epic-N`: an open MR at the tip passes the review gate; only a merged-at-tip MR into the epic satisfies verify-merged; an MR into main does not count. For the parent, MRs `feature/epic-N → main`.
  9. `prepareRepository` with `BaseBranch="feature/epic-N"` missing on origin (HTTP and SSH remotes) returns an error containing `base branch feature/epic-N does not exist on origin` and "it is not recreated automatically", and makes **no push** (no seeding). Scheduled non-epic seeding of `IntegrateBranch` is unchanged.
  10. Non-epic issues (manual and scheduled): all existing dispatch/integration/gate tests pass unchanged.
  11. `docs/issue-dependencies.md` (+ `.vi.md`) and `docs/api/README.md` describe the epic branch flow: naming, when it is created, child MR → epic via the child LOOP, epic MR → main via the parent LOOP, the 409, the `warnings` field, and "a deleted epic branch must be restored manually".
- Files:
  - `internal/httpapi/dispatch.go` (`planIssueDispatch` child/parent branching, child prompt line), `internal/httpapi/dispatch_epic.go` (new: `issueEpicRole`, `parentEpicBranches`), `internal/httpapi/dispatch_epic_test.go` (new)
  - `internal/engine/repository_workspace.go` (clear error on a missing non-default base branch), `internal/engine/repository_workspace_epic_test.go` (new, next to `repository_workspace_new_branch_test.go`)
  - `internal/engine/gate_mr_test.go` (epic-target cases), `internal/engine/runner_auto_assign_test.go` or the existing scheduled-capability test file (scheduled child case)
  - `docs/issue-dependencies.md`, `docs/issue-dependencies.vi.md`, `docs/api/README.md`
- Approach:
  - In `planIssueDispatch`, after `boundRepositories`, compute `role := issueEpicRole(d, issue)`:
    - `hasChildren` (ProjectIssues with `ParentID==issue.ID`) ⇒ parent: no new code path; the existing `WorkBranchForRepository` branch already gives AC7 and the `!RequireExistingWorkBranch` guard keeps `IntegrateBranch` empty. Add explicit tests.
    - else `issue.ParentID != ""` ⇒ child: load the parent, `epic := parent.WorkBranchForRepository(repo.ID)`; empty ⇒ 409 (AC5); manual/deferral branch equal to epic ⇒ 400 (AC4); set `rc.BaseBranch = epic` and skip the scheduled `Repository.IntegrateBranch` block.
  - Prompt: in `dispatchIssue`, when the issue is a child, append the epic context line after the target branch line.
  - `prepareRepository`: where the clone of `baseBranch` fails and no seeding applies (both the SSH early return and the `!shouldSeedIntegrateBranch` return), when `baseBranch != DefaultBranch`, wrap: `fmt.Errorf("base branch %s does not exist on origin; it is not recreated automatically (restore it or fix the issue's branch): %w", baseBranch, err)`.
  - No change to `integrate.go`, `lifecycle.go`, `node_*`, `run_*`, gates or workflow templates; MR nodes, gate mode=mr and verify-merged follow `repositoryBaseBranch(rc)`.
- Tests: dispatch table tests for AC1–AC7 (child manual, child scheduled with `IntegrateBranch`, child deferral, child manual branch = epic → 400, missing epic → 409 exact message, parent scheduled/manual, non-epic scheduled unchanged) with prompt assertions; `scheduledIntegratePending` false for a scheduled child run; gate mode=mr with `BaseBranch=epic` (open MR → pass, merged-at-tip → pass, MR into main → problem); `prepareRepository` against a local bare repo without the epic branch → error text, remote refs unchanged.
- Deps: D1 (end-to-end needs stored epic branches; unit tests set `RepositoryBranches` directly). Size: M (~400–550 lines incl. docs). Lane: backend + docs.
- Architecture fit: only dispatch planning and a checkout error message change; every downstream consumer reads `BaseBranch`. No new contract field.
- Out of scope: branch creation (D1); nested epics (D3); child MR list in the parent prompt (D4); labels (D5); any platform merge.

### D3 — Nested epics
- Status: backlog — needs owner decision (Q1)
- Goal: a middle epic (has children and a `ParentID`) cuts its epic branch from the grandparent's epic branch, and its LOOP opens its MR into the grandparent's epic branch.
- AC (draft): the middle epic's branch is created from `grandparent.WorkBranchForRepository`; the middle epic's run has `WorkBranch=own epic`, `RequireExistingWorkBranch=true`, `BaseBranch=grandparent epic`; v1 behaviour (parent role wins, base = DefaultBranch) is replaced.
- Files: `internal/httpapi/issue_epic_branch.go`, `internal/httpapi/dispatch_epic.go` + tests. Deps: D2. Size: M. Lane: backend.
- Out of scope: everything in D1/D2.

### D4 — Parent prompt lists child MRs
- Status: done — owner decided Q2 = yes (2026-12-28); implemented in MR QuyenTran93/LoopForge-fork#73 (child list with MR URL + state in the parent prompt; child MRs quoted by an epic run are not attributed to the epic).
- Goal: the parent run prompt lists each child (number, title, status) with its `DeliveryMRs` URL and state, so the agent can write the epic MR description.
- AC (draft): the parent prompt contains one line per non-cancelled child with its MR URL and state; with no MR it shows "no MR".
- Files: `internal/httpapi/dispatch.go`, `internal/httpapi/dispatch_epic.go`, tests. Deps: D2. Size: M (merge with D3 if both are approved). Lane: backend.

### D5 — Separate MR label for child → epic merges
- Status: backlog — needs owner decision (Q3); the brief explicitly keeps `ClassifyMRDeliveryState`
- Goal: an MR merged into an epic branch shows "Merged to epic" instead of "Merged to baseline".
- Files: `internal/domain/mr.go`, `web/app/*` labels, i18n (`web/i18n-vi.js`), tests. Deps: D2. Size: M. Lane: backend + ui.

## Risks & technical debt
- **Child done depends on the LOOP having merge nodes** (A1): with a custom LOOP without merge/verify-merged, a child becomes `done` with its MR still open into the epic. Documented in D2-AC11; enforcement is not planned.
- **The parent is saved before repositories are bound**: children get the 409 with clear guidance; saving the parent again fixes it.
- **Conflicts between parallel children**: after one child merges, siblings' MRs may conflict with the epic branch; handled by each child LOOP's merge-check/repair loop, as conflicts with main are today.
- **The epic branch is deleted or force-pushed outside the platform**: never recreated (D1-AC6, D2-AC9); child checkout and parent run fail with clear messages; a human restores the branch.
- **The "integrated" label is misleading** (the child is not on main yet): accepted for now, D5 is backlog.
- **Scheduled child runs no longer go through `IntegrateBranch`**: baseline constraints of the integration branch do not apply to epic children (owner decision Q3 option 1). Documented in D2-AC11.
- **Debt**: synchronous branch creation in the save request (repayment trigger: p95 > 3 s → background job). In v1 a middle epic is treated as a top-level parent (D3).

## Related (prior plans/proposals/PRs)
- `2026-12-09-issue-dependencies-finish` (active): `ParentID`/`dependsOn`/`UnmetIssuePrerequisites` semantics are reused unchanged. The parent waits for done/closed children; cancelled children do not block.
- `2026-12-10-schedule-prerequisite-promotion-rerun` (active): aiSchedules picks children; deferred rerun (`RunDeferral.WorkBranches`) is respected by D2-AC3.
- Scheduled integration flow (`internal/engine/integrate.go`, `lifecycle.go`): explicitly **not** reused or changed (revision 2); children simply carry an empty `IntegrateBranch`.
