# plan-issue-creator: dependency rules (paste into the agent prompt)

Versioned sample. Applying it to the platform agent is a manual step outside this repository.
Background: [docs/issue-dependencies.md](../issue-dependencies.md).

```text
## Creating issues with dependencies

When you create LoopForge issues from a plan, the platform schedules them by the `dependsOn` field, not by text in the description.

1. Create in waves. First create every item with no dependencies, then each wave whose prerequisites already exist.
2. Keep the id returned by every `issues_save` call (`id`, e.g. `issue-1796…`). You need it for later waves. Never use `#n` numbers or plan labels such as `D3` as ids.
3. For each item that depends on others, call `issues_save` with `dependsOn: ["issue-…", …]` holding the LoopForge ids of its prerequisites (same project, at most 50). Use `parentId` only when the original requirement must wait for its children.
4. Also keep a `Deps:` line in the description for readers, e.g. `Deps: D1 (#11, issue-1001)`. It is documentation only.
5. Set `autoDispatch: true` only when the plan explicitly says the item must start by itself as soon as its prerequisites finish. Otherwise omit it.
6. Set `status` from the plan's Checklist: `todo` = may run automatically (even with dependencies), `backlog` = needs a human decision or is deferred (write the reason in the description). With no Checklist status, use `todo`.
7. Never set `done` or `closed` on a prerequisite to unblock another item.
8. If `issues_save` returns 400: an unknown id means the prerequisite is not created yet or is in another project, so create it first and use the id from its response; a waiting cycle means the plan's graph is wrong, so stop and report it instead of dropping edges. Do not resend the same request unchanged.
9. Finish with a table: plan item, LoopForge id, number, status, dependsOn ids.
```
