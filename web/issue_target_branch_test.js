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
// Review-auto F6: an MR merged into the issue's own MR target branch is the
// delivery the issue asked for, not a baseline merge.
const dctx = {issueManuallyClosed: () => false, deliveryMRLinked: () => true};
vm.createContext(dctx);
load(dctx, ["deliveryMRList", "issueSelectedTargetBranches", "deliveryMRBoundRepository", "deliveryMRIntoSelectedTarget", "deliveryMergedIntoSelectedTarget", "deliveryLockedLabel"]);
const mr = (extra) => ({url: "https://git.example/g/api/-/merge_requests/1", state: "integrated", ...extra});
const targeted = (mrs, extra = {}) => ({deliveryMrState: "integrated", deliveryMrs: mrs, targetBranches: {r1: "release/1.2"}, repositoryIds: ["r1"], ...extra});
assert.equal(dctx.deliveryLockedLabel(targeted([mr({repositoryId: "r1", targetBranch: "release/1.2"})])), "MR 已合入");
assert.equal(dctx.deliveryLockedLabel(targeted([mr({targetBranch: "release/1.2"})])), "MR 已合入");
assert.equal(dctx.deliveryLockedLabel(targeted([mr({})])), "MR 已合入", "single repository without a recorded target");
assert.equal(dctx.deliveryLockedLabel(targeted([mr({repositoryId: "r1", targetBranch: "agentflow/integration"})])), "已合入基线");
assert.equal(dctx.deliveryLockedLabel(targeted([mr({repositoryId: "r2"})], {repositoryIds: ["r1", "r2"]})), "已合入基线", "a repository without a target keeps the baseline label");
assert.equal(dctx.deliveryLockedLabel(targeted([mr({})], {repositoryIds: ["r1", "r2"]})), "已合入基线", "unknown repository of a multi-repository issue");
assert.equal(dctx.deliveryLockedLabel(targeted([mr({repositoryId: "r1"})], {targetBranches: {}})), "已合入基线", "no target selected: unchanged");
assert.equal(dctx.deliveryLockedLabel(targeted([mr({repositoryId: "r1"}), {url: "https://git.example/g/web/-/merge_requests/2", state: "merged", repositoryId: "r2"}], {repositoryIds: ["r1", "r2"]})), "MR 已合入");
// Review-auto F6: a closed (abandoned) MR next to the one merged into the
// target is ignored; closed MRs alone are not a merge into the target.
const closedMR = {url: "https://git.example/g/api/-/merge_requests/3", state: "closed", repositoryId: "r1", targetBranch: "release/1.2"};
assert.equal(dctx.deliveryLockedLabel(targeted([closedMR, mr({repositoryId: "r1", targetBranch: "release/1.2"})])), "MR 已合入", "closed MR ignored");
assert.equal(dctx.deliveryMergedIntoSelectedTarget(targeted([closedMR])), false, "only closed MRs");
assert.equal(dctx.deliveryLockedLabel(targeted([closedMR, mr({repositoryId: "r1", targetBranch: "agentflow/integration"})])), "已合入基线");
// Review-auto F18: an MR of a repository the issue is not bound to does not
// count as merged into the selected target even when its branch name matches.
assert.equal(dctx.deliveryMRIntoSelectedTarget(targeted([]), mr({targetBranch: "release/1.2", unboundRepository: true})), false, "unbound repository MR");
assert.equal(dctx.deliveryLockedLabel(targeted([mr({targetBranch: "release/1.2", unboundRepository: true})])), "已合入基线", "unbound repository MR keeps the baseline label");
// Review-auto F21: the issue's own deliveryMrs carry no unboundRepository
// flag; an MR without a repositoryId whose project is none of the bound
// repositories' projects keeps the baseline label on the issue page too.
dctx.state = {data: {repositories: [{id: "r1", gongfengProjectId: "g/api"}, {id: "r2", gongfengProjectId: "g/web"}]}};
assert.equal(dctx.deliveryLockedLabel(targeted([mr({project: "g/other", targetBranch: "release/1.2"})])), "已合入基线", "unbound project on the issue page");
assert.equal(dctx.deliveryMRIntoSelectedTarget(targeted([]), mr({project: "G/API", targetBranch: "release/1.2"})), true, "bound project resolves to its repository");
assert.equal(dctx.deliveryMRIntoSelectedTarget(targeted([], {repositoryIds: ["r1", "r2"]}), mr({project: "g/web", targetBranch: "release/1.2"})), false, "a bound project is compared with its own repository's target");
assert.equal(dctx.deliveryMRIntoSelectedTarget(targeted([], {repositoryIds: ["r1", "r3"]}), mr({project: "g/other", targetBranch: "release/1.2"})), true, "a bound repository without a known project leaves it unknown");
delete dctx.state;
assert.match(en, /"已合入目标分支": ?"Merged into target branch"/);
assert.match(vi, /"已合入目标分支": ?"Đã hợp nhất vào nhánh đích"/);
// Review-auto F6: the other delivery views use the same label: the
// conversation stage, and the delivery dashboard's MR label and filters.
load(dctx, ["conversationIssueStage", "obsMRIntoSelectedTarget", "obsMrLabel", "obsDeliveryMRs", "obsDeliveryMatches"]);
dctx.lfT = (zh) => zh;
const stage = dctx.conversationIssueStage(targeted([mr({repositoryId: "r1", targetBranch: "release/1.2"})]));
assert.equal(stage.label, "MR 已合入");
assert.equal(dctx.conversationIssueStage(targeted([mr({repositoryId: "r1", targetBranch: "agentflow/integration"})])).label, "已合入基线");
assert.equal(dctx.conversationIssueStage(targeted([closedMR, mr({repositoryId: "r1", targetBranch: "release/1.2"})])).label, "MR 已合入", "closed MR ignored in the conversation stage");
const item = {targetBranches: {r1: "release/1.2"}, repositoryIds: ["r1"], mrs: [mr({repositoryId: "r1", targetBranch: "release/1.2", project: "g/api", iid: 1})]};
assert.match(dctx.obsMrLabel("integrated", item, item.mrs[0]), /已合入目标分支/);
assert.match(dctx.obsMrLabel("integrated", {}, item.mrs[0]), /已合入基线/);
assert.equal(dctx.obsDeliveryMatches(item, "mr"), true);
assert.equal(dctx.obsDeliveryMatches(item, "baseline"), false);
assert.equal(dctx.obsDeliveryMatches({...item, targetBranches: {}}, "baseline"), true);
// Review-auto F12: the merged-PR totals and the exported report name the
// selected-target merges counted in mrMerged, apart from baseline merges.
load(dctx, ["obsMergedPRFoot", "obsMergedPRReportNote"]);
assert.match(dctx.obsMergedPRFoot({mrMergedTarget: 2, mrIntegrated: 1}), /2 个已合入目标分支，1 个已合入基线/);
assert.equal(dctx.obsMergedPRFoot({mrIntegrated: 3}), "按 PR 计数 · 默认分支；3 个已合入基线");
assert.equal(dctx.obsMergedPRReportNote({mrMergedTarget: 2, mrIntegrated: 1}), "2 已合入目标分支 · 1 已合入基线");
assert.equal(dctx.obsMergedPRReportNote({}), "0 已合入基线");
console.log("ok");
