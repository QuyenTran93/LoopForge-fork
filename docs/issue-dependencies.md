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

How it orders the work: on every execution the job scans the matching issues and **skips any issue that has no LOOP, already has a task, is locked/closed/finished/ignored, or still has `unmetPrerequisites`**. A skipped issue does not use up `maxDispatch`, is not recorded as a blocker and does not put the job into `waiting`. When its prerequisites reach `done`/`closed`, the next execution picks it up. As a result, issues without dependencies run first, and dependent issues run in later executions, wave by wave, without anyone dispatching them.

Comparison:

| | Trigger job (aiSchedules) | `autoDispatch` | Manual dispatch |
| --- | --- | --- | --- |
| Scope | Every matching issue of the project | Per issue (opt-in field) | One issue |
| When it checks | On the job's schedule | Every 30 seconds | When someone clicks / calls `issues_dispatch` |
| Issue with unmet prerequisites | Skipped silently, picked up by a later run | Waits, starts when all are complete | Rejected with `409` and the waiting reason |
| Issue without prerequisites | Started | Not started by `autoDispatch` (needs at least one prerequisite) | Started |
| Limits | `issueStatuses`, `maxDispatch`, baseline guard | none besides the prerequisite rule | — |

Use the trigger job for a planned breakdown. `autoDispatch` is useful for a single requirement that should start the moment its prerequisites finish (no need to wait for the next schedule). Do not rely on both for the same issue unless you accept that whichever checks first starts it (the task reservation prevents a double start).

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
