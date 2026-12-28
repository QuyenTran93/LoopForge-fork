# MR target branch of an issue

An issue can choose the branch that receives its own MR, per bound repository. It is meant for small
changes that run the implement LOOP directly, without an epic. Vietnamese version:
[issue-target-branch.vi.md](issue-target-branch.vi.md).

## Two different branch fields

| Field | Form label | Meaning |
|---|---|---|
| `repositoryBranches` / `baseBranch` | Existing work branch | An existing branch to continue working on. Blank creates a new work branch. |
| `targetBranches` | MR target branch | The branch the work branch is cut from and the MR targets. Blank uses the repository default branch. |

The target branch belongs to the issue. It is never a repository setting. The repository `defaultBranch`
is only used when the issue leaves the target blank.

## API

`PUT/POST /api/issues` (and the MCP tool `issues_save`) accept
`targetBranches: {"<repository id>": "<branch>"}`.

- A repository that is missing from the map, or mapped to `""`, uses its default branch. A scheduled run
  still uses that repository's integration branch.
- Omitting the field on an edit keeps the stored value for repositories that stay bound. `{}` clears it.
- `400` is returned when the branch name is invalid, when the repository is not bound to the issue, or
  when the target equals that repository's existing work branch, because an MR cannot target its own source
  branch.
- Saving does not check that the branch exists on the remote.

## Run behaviour

When a repository has a target `X`:

- the new work branch is cut from `origin/X`, and an existing work branch is continued with its MR
  targeting `X`;
- `AGENTFLOW_BASE_BRANCH` is `X`, so the merge-check / merge / verify-merged scripts of the implement
  LOOP target `X`;
- the run prompt states `merge request target branch: X` and adds a line saying `X` was selected on the
  issue instead of the repository default branch;
- the target wins over the repository's scheduled integration branch, so that repository skips the
  integration flow (no baseline alignment, no baseline blocker, no merge back into the integration
  branch);
- if `X` does not exist on the remote, the run stops with an error that names the branch and the
  repository (`repository <name>: base branch X does not exist on origin; it is not recreated
  automatically ...`). The branch is never created and the run never falls back to the default branch.
  This holds on the platform and on remote execution machines.

## Epics

With `AGENTFLOW_EPIC_BRANCHES` enabled, a child of an epic always targets its parent's epic branch:

- the form locks the field and shows the epic branch;
- the API refuses any other value with `400` (sending the epic branch itself is accepted and not stored);
- moving an issue that has a target under an epic clears the old target, and the save response carries
  a warning about it (also when the save sends the stored target back unchanged);
- a top-level epic that selected a target `X` cuts its epic branch from `X`, not from the repository
  default branch, since its own MR targets `X`. The epic branch source (`epicBranchSources[].from`) is
  recorded as `X` (empty when `X` is the default branch);
- such an epic, with its epic branch cut from `X`, cannot be moved under another epic: the save returns
  `409` (`Issue #N keeps the epic branch ..., cut from a branch other than the default branch ...`),
  because that branch holds `X`'s work. Merge it if needed, delete it on the remote and save with the new
  parent and `clearEpicBranches: true`;
- once a top-level epic keeps an epic branch, changing its target to a branch other than the one the
  epic branch was cut from returns `409` (`Issue #N keeps the epic branch ...; changing its MR target
  branch would ...`, code `epic_branch_target_change`; the web form offers to clear and recut the
  branch). Delete the epic branch on the remote and save with the new target and
  `clearEpicBranches: true` (branch fields may be omitted) to cut a new one from the new target; the
  save is refused again while the old branch still exists on the remote. Nested epics below that
  still record branches cut from the old epic branch are named in the save warnings.
- if the epic's target changes (another save) while a save is creating its epic branch, the branch
  is not created or not recorded, and the save warns `... because the MR target branch of issue #N
  changed from X since the save started ...`; delete a branch already pushed (merge it first if
  needed) and save the issue again to cut it from the new target.

In a scheduled job, an issue with a target that cannot be dispatched (no responsible user, or its
work branch is its target) is skipped and reported; the job keeps dispatching its other issues.

When a delivery MR was merged into the issue's own target, the issue shows "MR merged" (the MR link
shows "Merged into target branch") instead of "Merged into baseline". Closed MRs of the issue are
ignored for this label. The delivery dashboard counts such an MR as a merged PR (`mrMerged`, with
`mrMergedTarget` for the selected-target share), not as a baseline merge, in its totals, filters and
exported report. An MR is only compared with the target selected for its own repository, so on an issue
bound to several repositories a merge into a branch selected for another repository stays a baseline
merge. "Delivered" still counts the default branch only.

With epic branches disabled, an issue with a parent chooses its target freely.
