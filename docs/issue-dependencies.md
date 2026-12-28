# Issue dependencies

[Tiếng Việt](issue-dependencies.vi.md)

A requirement (issue) can wait for other requirements of the same project before its LOOP starts. This page explains the fields, the "completed" rule, how to make a breakdown run by itself in dependency order with a scheduled trigger job (aiSchedules), and the conventions for creating issues from a plan.

The contract is the `Issue` and `IssuePrerequisite` schemas in [`docs/api/openapi.yaml`](api/openapi.yaml) (served by the server). Field details for `PUT /api/issues` are in [`docs/api/collaboration.md`](api/collaboration.md#需求拆解与依赖).

## Concepts

| Field | Meaning |
| --- | --- |
| `parentId` | The parent requirement (same project). A parent waits for all of its unfinished children, which makes it a good place for an integration/acceptance LOOP. A cancelled child left the parent's scope and no longer blocks it. |
| `dependsOn` | Ids of same-project requirements that must complete before this one may start a LOOP. Deduplicated, at most 50 entries. |
| `autoDispatch` | `true` = when the requirement declares at least one prerequisite (`dependsOn` or children), the platform checks every 30 seconds and starts the bound LOOP as soon as every prerequisite has completed. The task's `triggerOrigin` is `dependency`; each start or failure is written to the issue's operation log (a repeated failure only once). |
| `unmetPrerequisites` | Read-only, computed on every issue response (list, detail, save), never stored. Lists what the requirement still waits for: unfinished `dependsOn` entries in their listed order, then unfinished children by number. Omitted when nothing is unmet. Each entry is an `IssuePrerequisite`: `id`, `number`, `title`, `status`, `relation` (`dependency` or `child`). |

Rules:

- **"Completed" means status `done` or `closed`.** The platform sets `done` when the requirement's LOOP succeeds and records delivery, or when its MR is merged; people can also set `done`/`closed` by hand. Anything else (`backlog`, `todo`, `in_progress`, `in_review`, `blocked`, `cancelled`) is still unfinished.
- **A cancelled dependency still blocks.** The downstream requirement lost an input; someone must replace it (edit `dependsOn`) or finish it.
- **A deleted dependency no longer blocks.** Ids that no longer exist are ignored when computing `unmetPrerequisites`.
- **A cancelled child does not block its parent** (see `parentId`).
- Ids are LoopForge issue ids (`issue-…`), never display numbers (`#12`) or plan item labels (`D3`).
- Validation (`400`): the related requirement must exist in the same project; a requirement cannot depend on itself, be its own parent or be placed under one of its own descendants; relations must not form a waiting cycle (e.g. `The dependencies would wait on each other: #2 → #4 → #2`); `dependsOn` holds at most 50 entries.
- On update, omitting `parentId`/`dependsOn`/`autoDispatch` (or sending `null`) keeps the stored value; `""`, `[]` and `false` clear it. Tracker sync (Gongfeng/TAPD) keeps the three fields.

### Example

Create the dependent requirement (the prerequisite `issue-1001` = `#11` already exists and is still `in_progress`):

```bash
curl -u "$AGENTFLOW_USER:$AGENTFLOW_PASS" -X PUT \
  -H 'Content-Type: application/json' \
  -d '{
    "projectId": "platform",
    "title": "[D3] UI: show waiting prerequisites",
    "description": "Deps: D1 (#11, `issue-1001`)",
    "status": "todo",
    "dependsOn": ["issue-1001"],
    "syncTarget": "gongfeng"
  }' \
  "$AGENTFLOW_URL/api/issues"
```

Response `200` (trimmed):

```json
{
  "id": "issue-1003",
  "number": 13,
  "projectId": "platform",
  "title": "[D3] UI: show waiting prerequisites",
  "status": "todo",
  "dependsOn": ["issue-1001"],
  "unmetPrerequisites": [
    {"id": "issue-1001", "number": 11, "title": "[D1] API: issue relations", "status": "in_progress", "relation": "dependency"}
  ]
}
```

While `unmetPrerequisites` is non-empty:

- `POST /api/issues/{issueId}/dispatch` (and the `issues_dispatch` tool) returns `409` with the waiting reason, e.g. `Prerequisites not completed: #11 [D1] API: issue relations (In progress)`.
- Trigger jobs skip the requirement (see below).
- `autoDispatch` does not start it.

Once `#11` becomes `done`, `GET /api/issues/issue-1003` returns no `unmetPrerequisites` field and the requirement can start.

## Running issues in dependency order with aiSchedules

The recommended way to let a whole breakdown run by itself is a **trigger job** for the project (Studio → scheduled tasks, or `PUT /api/schedule-jobs` / the `schedule_jobs_save` tool):

```json
{
  "name": "Run ready issues",
  "projectId": "platform",
  "enabled": true,
  "skipDispatch": false,
  "workflowId": "wf-dev",
  "useIssueWorkflow": true,
  "issueStatuses": ["todo"],
  "maxDispatch": 3,
  "cron": "*/10 * * * *"
}
```

- `skipDispatch: false` makes it a trigger job (scan issues and start a LOOP); `workflowId` is required, `useIssueWorkflow: true` prefers the issue's own LOOP.
- `issueStatuses` must include `todo`. Send exactly `["todo"]` so that `backlog` items (waiting for a human decision) are never started. **If you omit the list, the job saves the default `["backlog","todo"]`** — remove `backlog` explicitly.
- `maxDispatch` (1–10, default 10) caps successful starts per execution.
- Schedule with `intervalSec` (e.g. `600`) or a 5-field `cron` (Asia/Shanghai).

How it orders the work: on every execution the job scans the matching issues and **skips any issue that has no LOOP, already has a task (except a deferred one that is ready to rerun, see below), is locked/closed/finished/ignored, or still has `unmetPrerequisites`**. An issue skipped for `unmetPrerequisites` does not use up `maxDispatch` and does not put the job into `waiting`, but it **is** recorded as a `kind: "dependency"` blocker (`ScheduleJobBlocker`: `issueId`, `issueNumber`, `prerequisites`; at most 50 per execution, the real count is `dependencyWaitingTotal`), so the job list shows what waits for what. Issues skipped for any other reason are not recorded. When its prerequisites reach `done`/`closed`, the next execution picks it up. As a result, issues without dependencies run first, and dependent issues run in later executions, wave by wave, without anyone dispatching them.

Comparison:

| | Trigger job (aiSchedules) | `autoDispatch` | Manual dispatch |
| --- | --- | --- | --- |
| Scope | Every matching issue of the project | Per issue (opt-in field) | One issue |
| When it checks | On the job's schedule | Every 30 seconds | When someone clicks / calls `issues_dispatch` |
| Issue with unmet prerequisites | Skipped and listed as a dependency blocker, picked up by a later run; with `promotePrerequisites` the job starts the prerequisites first | Waits, starts when all are complete | Rejected with `409` and the waiting reason |
| Issue without prerequisites | Started | Not started by `autoDispatch` (needs at least one prerequisite) | Started |
| Deferred issue (`defer`) | Reruns within one cycle after its prerequisites are done (needs `todo` in `issueStatuses`) | Reruns within 30 seconds | Rerun by hand like any task |
| Backlog prerequisite | Started only with `promotePrerequisites: true` | Never | Started |
| Limits | `issueStatuses`, `maxDispatch`, baseline guard | none besides the prerequisite rule | — |

Use the trigger job for a planned breakdown. `autoDispatch` is useful for a single requirement that should start the moment its prerequisites finish (no need to wait for the next schedule). Do not rely on both for the same issue unless you accept that whichever checks first starts it (the task reservation prevents a double start).

## Deferring and rerunning automatically

An agent that finds, before changing anything, that a prerequisite is missing from the base branch must not ask a human. It ends its step with the gate decision **`defer`** (`submit_gate_result`): `decision: "defer"`, `reason`, and `waitFor` (1–10 LoopForge ids `issue-…` or `#n` numbers of the same project). The engine offers `defer` only to runners whose gate server supports it (see [runner-agent-done.md](runner-agent-done.md#gate-decisions)).

The platform accepts it only when all of these hold; otherwise it turns the decision into `human` and says why in `actionRequired`:

- the run belongs to an issue and every `waitFor` resolves to an issue of the same project;
- at least one `waitFor` entry is not completed yet;
- adding them to `dependsOn` creates no cycle or invalid relation;
- the issue has been deferred fewer than **3** consecutive times (`MaxIssueDeferrals`).

On acceptance, the platform adds `waitFor` to the issue's `dependsOn`, writes an operation, stops the running nodes and ends the run as `cancelled` with `Run.deferral` (`nodeId`, `reason`, `at`, `waitFor`, `workBranches`). The task becomes `deferred` and the issue goes back to **`todo`** (not `cancelled`, so issues that depend on it keep waiting correctly). A manual cancel is unchanged. While the newest task is deferred, the read-only `Issue.deferral` shows `taskId`, `runId`, `count` and the current state of each `waitFor`.

Rerun happens once per deferral, when the newest task is `deferred`, `unmetPrerequisites` is empty and fewer than 3 deferrals happened in a row:

- the **trigger job** reruns it within one cycle (the issue must match the job's filters, so `issueStatuses` includes `todo`), or
- **`autoDispatch`** reruns it within 30 seconds, independently of the job filters.

The rerun task id is deterministic (`task-rerun-<deferredTaskId>`), so the job, `autoDispatch` and several instances never start it twice. The rerun reuses the work branch recorded in `Run.deferral.workBranches`; without one, the branch is created as for a normal dispatch. With `AGENTFLOW_EPIC_BRANCHES` enabled, an issue that gained children while it was deferred (a middle or top-level epic) keeps its recorded epic branch instead, because that branch holds the children's merged work: when the deferred work branch differs, the rerun is refused with `409` (`Issue #N has children now and records the epic branch … but its deferred LOOP pushed the work branch …`) and a scheduled job skips it; merge the deferred branch into the epic branch if needed, then rerun the LOOP explicitly. A third deferral in a row is turned into `human`.

## Promoting prerequisites

By default a job never starts what is outside its filters, so a `todo` issue that waits for a `backlog` prerequisite waits until someone starts it. A trigger job with **`promotePrerequisites: true`** (default `false` on create; omitting it on update keeps the saved value, so send `false` to turn it off; trigger jobs only) starts those prerequisites itself:

- For each waiting issue (by number) it walks the unfinished prerequisites and children, **deepest first**, then by issue number, and dispatches the ones that can start now.
- A prerequisite can be promoted when it is in the same project, not completed, not `cancelled`/`blocked`/ignored/locked/without a LOOP, a workflow resolves, and it has **no task yet** — or its newest task is a deferral ready to rerun. Prerequisites that are running, failed or awaiting approval are left alone and appear in the blocker's `stuck` list with the reason.
- Order inside one execution: promoted prerequisites first, then the normal eligible issues (including reruns). They share `maxDispatch`; each issue starts at most once per execution; the baseline guard applies to promoted issues too.
- Operations: the prerequisite gets "aiSchedule `<job>` ran first because #A waits for it", the waiting issue gets "aiSchedule `<job>` started prerequisite #B". Nothing is written when nothing is dispatched.
- The dependency blocker of the waiting issue carries `promoted` (`issueId`, `issueNumber`, `runId`), `stuck` (`issueId`, `reason`) and `rerun`.

**Consequence for owners:** by convention `backlog` means "do not start automatically". Turning this on lets the job start a `backlog` issue when a `todo` issue depends on it. Enable it only if the project owner accepts that.

Recommended job for a plan's issues: `issueStatuses: ["todo"]` plus `promotePrerequisites: true` (when backlog prerequisites may run), so the set runs in dependency order and deferred issues rerun without anyone touching them:

```json
{
  "name": "Run plan issues",
  "projectId": "platform",
  "enabled": true,
  "skipDispatch": false,
  "workflowId": "wf-dev",
  "useIssueWorkflow": true,
  "issueStatuses": ["todo"],
  "promotePrerequisites": true,
  "maxDispatch": 3,
  "cron": "*/10 * * * *"
}
```

Sample agent prompts that create `dependsOn` and use `defer` are in [plan-issue-creator](agent-prompts/plan-issue-creator.dependencies.md) and [implement](agent-prompts/implement.prerequisites.md). Applying them to the platform agents is a manual step outside this repository.

## Epic branches

With `AGENTFLOW_EPIC_BRANCHES` on (off by default, see [deployment](deployment.md#epic-feature-branches)), a parent issue with children works as an **epic**: every child delivers into one shared epic branch, and the parent delivers that branch into the main branch.

- **Name.** `feature/epic-<parent number>`, or `<prefix>epic-<parent number>` when the repository's work-branch naming uses `prefix` mode (`ai` mode still uses `feature/`). A branch already recorded on the parent (for example a manual branch) is kept and used as the epic branch.
- **When it is created.** When an issue that has children is saved, or a child is saved whose parent has no epic branch yet for one of its repositories. The platform creates the branch on each bound repository's remote from that repository's main branch (`defaultBranch`) — a middle epic's from its parent's epic branch, see **Nested epics** — with the saving user's credentials, and records it in the parent's `repositoryBranches` (and `baseBranch` when the parent has one repository). Finished or cancelled epics get no new branch. A save never recreates a branch that is already recorded.
- **`warnings`.** If a remote is unreachable or credentials are missing, the save still succeeds; the response carries `warnings` (one message per repository) and nothing is recorded for that repository. Saving again retries. A recorded epic branch left blank by an edit is kept and also reported in `warnings`.
- **Child run → epic branch.** A child is dispatched with base branch = the epic branch and MR target = the epic branch, also for scheduled runs: the repository's scheduled integration branch is ignored and no platform merge happens after the LOOP. The work branch is generated as usual (or the child's own branch / the deferred run's branch is continued). The child's prompt says `this issue is part of epic #N; its MR targets the epic branch …, not <main branch>`. The child's own LOOP opens the MR work → epic, reviews it and merges it (merge-check, merge, verify-merged); gate `mode=mr` and verify-merged only accept an MR into the epic branch. With the standard implement LOOP the child becomes `done` only after its MR is merged into the epic branch; a custom LOOP without merge nodes leaves it `done` with an open MR (the LOOP owner's choice).
- **Parent run → main branch.** A top-level parent still waits for all unfinished children (`unmetPrerequisites`). Once they are done or closed, it is dispatched on the existing epic branch (`existing work branch: feature/epic-N … create or update its MR targeting <main branch>`), and its own LOOP opens, reviews and merges the epic MR into the main branch. The platform never merges the epic into the main branch by itself.
- **Child list in the epic prompt.** The run prompt of an epic (top-level or middle) lists its children that are not cancelled, ordered by number, one line each: `- #N <title> [status: <status>] — MR: <repository>: <url> (<state>); …` from the child's delivery MRs, or `— no MR` when it has none (a missing status or MR state shows `unknown`). Titles are folded onto one line and cut at 200 characters; after 50 children the list ends with `... and N more child issues`. The agent uses it to describe the epic MR. These child MRs stay linked to their children: when an epic run quotes them (in its MR description, closeout or reports), they are never taken as the epic's own delivery MR, so the epic is not marked delivered by a child's MR and the child keeps its MR. The list is shown only with `AGENTFLOW_EPIC_BRANCHES` on.
- **`409` on child dispatch.** `Parent issue #N has no epic branch for repository X; save the parent issue with repositories bound first`: the parent has no epic branch recorded for one of the child's repositories (for example the save could not reach the remote, or the flag was turned on after the parent was saved). Bind the repository on the parent and save it again.
  Two more `409` refusals: `Parent issue #N is done; its epic branch no longer receives child merge requests …` (the parent is done, closed or cancelled, closed in its tracker even while the local status lags, or its epic MR is already merged; the message says what to do: reopen the parent (in its tracker when it was closed there), or for a delivered parent detach the child or move it under an open epic)., and `Parent issue #N uses the shared branch main as its epic branch …` (the parent's branch is the main, `master` or integration branch: record a dedicated feature branch on the parent). A scheduled job skips a child refused this way and keeps dispatching its other issues; the skipped child is listed under the job's waiting requirements (a `dependency` blocker whose `reason` and `stuck` entry for the parent carry the refusal). A scheduled child with no responsible user (no assignee and no project Owner) is skipped and reported the same way (a `dependency` blocker with that reason) instead of failing the job.
- **Scheduled baseline.** A child does not use the integration baseline, so the scheduled baseline guard neither aligns nor blocks a repository for it, and an integration conflict on that repository does not hold the child back.
- **`400` on child dispatch.** A child's own work branch (manual or from a deferred run) cannot be the epic branch: it is shared by every child.
- **A deleted epic branch must be restored manually.** It is never recreated from the main branch, because that would silently drop the work already merged into it. A child run then fails at checkout with `base branch feature/epic-N does not exist on origin; it is not recreated automatically (…)`, and a parent run fails because its existing work branch is unavailable. The run fails at once, on the platform and on a remote execution machine alike; the checkout failure is not handed to the agent, which could otherwise recreate the branch. Restore the branch on the remote (or record another branch on the parent) and rerun.
- **Nested epics.** An issue that is both a child and a parent is a **middle epic**: its epic branch is cut from its parent's epic branch for the same repository (not from the main branch), and it is dispatched on its own epic branch with base branch = MR target = the parent's epic branch, so its LOOP merges it into the parent epic, which in turn merges into the main branch. If the same save also creates the parent's epic branch, that one is pushed first; when it fails, the middle epic branch is skipped. When the parent has no epic branch for a repository, is finished, or uses a shared branch, the middle epic branch of that repository is skipped and reported in `warnings` (`… of issue #N was not created because it is cut from its parent's epic branch: …`); the rest of the save is stored, and the branch is never cut from the main branch. A source branch that no longer exists on the remote is reported as such (`the branch X it is cut from does not exist on the remote`). A middle epic branch that already exists on the remote is recorded only when the platform created it for this issue from the same parent epic branch (the source is stored as pending before the push, so a concurrent save or a retry after a failed record recognises the platform's own branch); otherwise it may hold a former parent's work and is reported in `warnings` and not recorded. Scheduled runs treat a middle epic like a child: the integration baseline is ignored, and a middle epic refused at dispatch is skipped like a refused child instead of failing the job.
- **`409` on save: moving an epic that has a branch.** Changing the parent of an epic, or detaching it, while it keeps an epic branch it already records (any branch while it has children, or a branch named like its own epic branch after its children were detached; finished epics included) and that was cut from the epic branch of a parent that still exists and whose work has not reached the main branch returns `Issue #N already records the epic branch … cut from the epic branch of parent issue #M; changing its parent would merge that parent's work into the new target …` (`PUT` and `POST /api/issues`). Merge the branch into the parent's epic branch if needed and delete it on the remote, then save with `clearEpicBranches: true` (branch fields may be omitted: the epic branch is cut again from the new base, the new parent's epic branch or the main branch) or record a different branch. While a cleared branch named like the epic's own epic branch still exists on the remote, or the remote cannot be checked, the move is refused (`Issue #N cannot clear the epic branch …`), so no later save records the old branch again under the new parent; a cleared manually named branch is never planned again and may stay on the remote. When the issue changes while the remote is checked, the move is refused (`Issue #N changed while its epic branches were checked on the remote …`) instead of overwriting that change: reload it and save again. Nested epics below the moved epic that record branches cut from its old epic branch are named in `warnings` when the move clears or replaces that branch; merge them if needed, delete them and save each with its branch blank and `clearEpicBranches: true`. A top-level epic (cut from the main branch, unless `epicBranchSources` records its kept branch as cut from a former parent's epic branch, e.g. after that parent was deleted), an epic whose kept branch the platform recorded as cut from the main branch (`epicBranchSources`; moving a top-level epic under an epic records its kept branches that way, so it can be moved back) and an epic whose parent is delivered (marked delivered with its delivery MRs really merged, one merged MR per repository when the MRs name their repositories or the epic spans more than one repository (an MR that names no repository only counts for an epic bound to a single repository), and the same for every ancestor, so its work is in the main branch) move without a `409`; a nested epic may also move to the ancestor whose epic branch already holds its parent's merged work (a nested epic's delivery MR merged into its own parent's epic branch is recorded as integrated and counts). A detach, or a move straight under another epic, allowed because the parent is delivered records the kept branch as cut from the main branch, so the move can be corrected later; a move to an ancestor that only holds the parent's work keeps the recorded source. The source is reset per repository: when the parent's work reached the main branch only on some repositories, only those repositories' kept branches are recorded as cut from the main branch, and the others stay guarded. A parent that is only done or closed, or whose delivery MR is still open or missing (or only integrated for a top-level epic), does not count. A move that clears or replaces an epic branch marks the nested epics' recorded sources naming the old branch as cut from a recut parent epic branch (a fixed marker in `epicBranchSources`, not a branch name), so a nested branch cut from it is not recorded again once the branch is recut under the same name, nor recorded as cut from the main branch once the nested epic is detached. When the parent was deleted (or moved to another project), saving the epic without a parent is stored with a warning that the kept branch may still hold the former parent's work (a kept branch without a recorded source is then recorded as cut from a deleted former parent's epic branch), and moving it under another epic is refused, in one save or two. A branch whose epic moved, or whose parent's epic branch changed, while another save was creating it is not recorded (`warnings`), and is not pushed at all when the move is seen before the push; when two saves try to create the same branch from different sources, its pending source is marked unknown, so no later save (a retry included) records the branch while it exists on the remote: delete it (merge it first if needed) and save again.
- **`409` on middle epic dispatch.** An epic with children whose parent was deleted or moved to another project while it keeps its recorded epic branch (generated or manually named), or such an issue whose children were all removed while it keeps a branch named like its own epic branch or recorded as cut from another epic's branch, is refused (`The parent issue of #N no longer exists, but #N keeps the epic branch …`) instead of silently targeting the main branch; save it without a parent first. A middle epic under a finished parent is refused with advice that matches the save rule above: detach or move it once the parent is delivered, move it under the grandparent once the parent's work merged there, otherwise reopen the parent, or merge its epic branch if needed and delete it before moving it.
- **Turning the flag on with nested epics.** Save top-level epics before nested ones, so each middle epic branch can be cut from its parent's epic branch.

## Convention: creating issues from a plan

For the `plan-issue-creator` LOOP and for people creating issues by hand from a plan in `docs/plans/`:

1. **Create in dependency order.** Create the items without dependencies first, then each wave whose prerequisites already exist. Keep the LoopForge id returned by each `issues_save` (`id`, e.g. `issue-1796…`) — later items need it.
2. **Status follows the plan's Checklist table.**
   - `todo` = may run automatically, **even when it has dependencies** (the trigger job waits for them).
   - `backlog` = needs a human decision or is deferred; write the reason in the description (e.g. `Backlog: waiting for product decision on X`).
   - If the plan has no Checklist status for an item, use `todo` unless the plan says it needs a decision.
3. **The project's trigger job scans only `todo`** (`"issueStatuses": ["todo"]`). The default job also includes `backlog` — remove it, otherwise deferred items start too.
4. **`dependsOn` holds LoopForge ids** (`issue-…`) of the prerequisites, never `#n` or `Dn`. Use `parentId` only if the original requirement should wait for its children (e.g. an integration LOOP on the parent).
5. **Keep the `Deps:` line in the description** for readers, e.g. ``Deps: D1 (#11, `issue-1001`)``. It is documentation only; the platform reads `dependsOn`.
6. **Never mark a dependency as completed yourself** (`done`/`closed`) to unblock another item. Prerequisites complete through their own LOOP/MR or a human.
7. **Handle `400`.** Read the error: an unknown id usually means the prerequisite was not created yet or belongs to another project (create it first, use the id from the response); a waiting cycle means the plan's dependency graph is wrong — stop and report it instead of dropping edges; more than 50 entries — split the item. Do not retry the same request unchanged.
