"use strict";
// AC7/AC9: the issue form's MR target branch field is separate from the
// existing work branch, per repository, and locked to the epic branch for a
// child of an epic when epic branches are enabled.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const source = fs.readFileSync(process.argv[2], "utf8");
const page = fs.readFileSync(path.join(__dirname, "index.html"), "utf8");
const en = fs.readFileSync(path.join(__dirname, "i18n-en.js"), "utf8");
const vi = fs.readFileSync(path.join(__dirname, "i18n-vi.js"), "utf8");

for (const id of ["issueTargetBranch", "issueTargetBranches", "issueTargetBranchHint", "issueBaseBranch"]) {
  assert.ok(page.includes(`id="${id}"`), id);
}
assert.ok(page.includes(">MR 目标分支（可选）</label>"), "target branch label");
assert.ok(page.indexOf('id="issueBaseBranch"') < page.indexOf('id="issueTargetBranch"'), "target branch follows the work branch");
// EN/VI: the target is "MR target branch" / "Nhánh đích của MR", the other
// field the existing work branch.
assert.match(en, /"MR 目标分支（可选）": ?"MR target branch \(optional\)"/);
assert.match(vi, /"MR 目标分支（可选）": ?"Nhánh đích của MR \(tùy chọn\)"/);
assert.match(en, /"继续开发分支（可选）": ?"Existing work branch \(optional\)"/);
assert.match(vi, /"继续开发分支（可选）": ?"Nhánh làm việc có sẵn \(tùy chọn\)"/);

function load(ctx, names) {
  for (const name of names) {
    const start = source.search(new RegExp("^(?:async )?function " + name + "\\(", "m"));
    assert.ok(start >= 0, name);
    const rest = source.slice(start), next = /\n(?:async )?function \w+\(/.exec(rest);
    vm.runInContext(next ? rest.slice(0, next.index) : rest, ctx);
  }
}
function element(value = "") {
  return {value, dataset: {}, hidden: false, disabled: false, readOnly: false, attrs: {}, textContent: "", innerHTML: "", placeholder: "", rows: [],
    setAttribute(name, v) { this.attrs[name] = String(v); }, removeAttribute(name) { delete this.attrs[name]; },
    querySelectorAll(selector) { return selector === "[data-target-branch]" ? this.rows : []; }};
}
const elements = {"#issueTargetBranch": element(), "#issueTargetBranches": element(), "#issueTargetBranchHint": element()};
const parentSelect = {value: ""};
elements["#issueForm"] = {elements: {parentId: parentSelect}};
const ctx = {
  state: {data: {capabilities: {epicBranches: true}, repositories: [
    {id: "r1", name: "API", defaultBranch: "release/2026.10"},
    {id: "r2", name: "Web", defaultBranch: "main"},
  ], issues: [
    {id: "epic", number: 7, repositoryIds: ["r1", "r2"], repositoryBranches: {r1: "feature/epic-7", r2: "feature/epic-7-web"}},
    {id: "single-epic", number: 8, repositoryIds: ["r1"], repositoryId: "r1", baseBranch: "feature/epic-8"},
  ]}},
  $: selector => elements[selector],
  escapeHTML: s => String(s).replace(/[&<>"]/g, c => ({"&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;"}[c])),
  issueKeyLabel: issue => "#" + issue.number,
  lfT: (zh, en) => en || zh,
};
vm.createContext(ctx);
load(ctx, ["issueEpicTargetParent", "issueEpicBranchFor", "selectedIssueTargetBranches", "renderIssueTargetBranchInputs"]);
const input = elements["#issueTargetBranch"], host = elements["#issueTargetBranches"], hint = elements["#issueTargetBranchHint"];

// Single repository: one input, stored value, default branch placeholder.
ctx.renderIssueTargetBranchInputs(["r1"], {r1: "release/1.2"});
assert.equal(input.value, "release/1.2");
assert.equal(input.hidden, false);
assert.equal(input.disabled, false);
assert.equal(host.hidden, true);
assert.match(input.placeholder, /release\/2026\.10/);
assert.match(hint.textContent, /not the existing work branch/);
input.value = " release/1.3 ";
assert.deepEqual({...ctx.selectedIssueTargetBranches()}, {r1: "release/1.3"});
input.value = "";
assert.deepEqual({...ctx.selectedIssueTargetBranches()}, {r1: ""}, "a blank value is sent so the server clears it");

// Multiple repositories: one row per repository.
ctx.renderIssueTargetBranchInputs(["r1", "r2"], {r2: "develop"});
assert.equal(input.hidden, true);
assert.equal(host.hidden, false);
assert.match(host.innerHTML, /data-target-branch="r1"[^>]*value=""/);
assert.match(host.innerHTML, /data-target-branch="r2"[^>]*value="develop"/);
assert.match(host.innerHTML, /MR target branch for Web/);
host.rows = [{dataset: {targetBranch: "r1"}, value: ""}, {dataset: {targetBranch: "r2"}, value: " develop "}];
assert.deepEqual({...ctx.selectedIssueTargetBranches()}, {r1: "", r2: "develop"});
host.rows = [];

// Child of an epic: locked to the parent's epic branch, nothing is sent.
parentSelect.value = "epic";
ctx.renderIssueTargetBranchInputs(["r1", "r2"], {r1: "release/1.2"});
assert.match(host.innerHTML, /data-target-branch="r1"[^>]*value="feature\/epic-7"[^>]*readonly aria-readonly="true"/);
assert.match(host.innerHTML, /data-target-branch="r2"[^>]*value="feature\/epic-7-web"[^>]*readonly aria-readonly="true"/);
assert.doesNotMatch(host.innerHTML, /disabled/, "locked rows stay focusable");
assert.match(hint.textContent, /child of #7/);
assert.deepEqual({...ctx.selectedIssueTargetBranches()}, {});
parentSelect.value = "single-epic";
ctx.renderIssueTargetBranchInputs(["r1"], {});
assert.equal(input.value, "feature/epic-8");
assert.equal(input.disabled, false, "locked field stays in the Tab order");
assert.equal(input.readOnly, true);
assert.equal(input.attrs["aria-readonly"], "true");
// Leaving the epic restores what was typed before locking, never the epic branch.
parentSelect.value = "";
ctx.renderIssueTargetBranchInputs(["r1"]);
assert.equal(input.value, "");
assert.equal(input.disabled, false);
assert.equal(input.readOnly, false);
assert.equal(input.attrs["aria-readonly"], undefined);
input.value = "release/9";
parentSelect.value = "single-epic";
ctx.renderIssueTargetBranchInputs(["r1"]);
assert.equal(input.value, "feature/epic-8");
assert.deepEqual({...ctx.selectedIssueTargetBranches()}, {});
parentSelect.value = "";
ctx.renderIssueTargetBranchInputs(["r1"]);
assert.equal(input.value, "release/9");

// Epic branches disabled: a child chooses freely.
ctx.state.data.capabilities.epicBranches = false;
parentSelect.value = "epic";
ctx.renderIssueTargetBranchInputs(["r1"], {r1: "release/1.2"});
assert.equal(input.value, "release/1.2");
assert.equal(input.disabled, false);
console.log("ok");
