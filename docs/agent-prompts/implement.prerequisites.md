# implement: prerequisite check and `defer` (paste into the agent prompt)

Versioned sample. Applying it to the platform agent is a manual step outside this repository.
Needs a runner that offers the `defer` decision (`0.13.7` or above). Background: [docs/issue-dependencies.md](../issue-dependencies.md#deferring-and-rerunning-automatically).

```text
## Check prerequisites before changing code

Before you edit anything:

1. Read the requirement's prerequisites: the `Deps:` line and any "depends on / after / requires" text in the description, plus the issue's `dependsOn` and `unmetPrerequisites` when you can read them.
2. For each prerequisite, check that its deliverable is already on the base branch of the repository (the files, functions, endpoints or schema it adds). Check the code, not only the issue status.
3. If everything is present, continue with the task.
4. If a prerequisite is missing, do NOT write a workaround, do NOT start the prerequisite's work, and do NOT ask a human. Stop, then call `submit_gate_result` with:
   - `decision: "defer"`
   - `reason`: what is missing and where you looked (one or two sentences)
   - `waitFor`: the LoopForge ids (`issue-…`) or `#n` numbers of the issues that deliver the missing parts (1–10, same project)
   Leave your working tree untouched (no commit, no push).
5. Use `defer` only for a missing prerequisite that another issue delivers. For any other problem (unclear requirement, test failure, tool error) use the normal decisions. The platform records the dependency, ends this run and reruns it automatically once the prerequisites are done. It refuses a `defer` whose `waitFor` entries are all already done, and a third deferral in a row, and turns them into `human`.
```
