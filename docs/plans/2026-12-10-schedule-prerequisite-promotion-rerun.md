---
id: 2026-12-10-schedule-prerequisite-promotion-rerun
title: "aiSchedules tự đẩy prerequisite lên chạy trước và tự rerun issue đã hoãn vì chờ prerequisite"
status: active
parent_issue: issue-1796914349527282545
plan_run: run-1796914899505262249
supersedes:
---
# aiSchedules tự đẩy prerequisite lên chạy trước và tự rerun issue đã hoãn vì chờ prerequisite

> Phân tích trên code `origin/main@f7e8d40` (2026-12-10), đọc lại từng chỗ, không chép từ yêu cầu.
> Plan này **mở rộng** `2026-12-09-issue-dependencies-finish` (#10), không thay thế nó: #10 còn D2 chưa merge, phần UI lịch của D3 chưa làm (xem "Liên quan"). Plan này thay **Quyết định 7** của #10 ("thứ tự dispatch không đổi").

## Bối cảnh & phân tích

### Hiện tượng (project `quyentran-bitgert-website`, 2026-12-10)
- Job `job-20261210024813.358418077`: `issueStatuses: [todo]`, `maxDispatch: 2`, 15 phút/lần.
- D21 (#20) và D22 (#21) bị dispatch cùng lúc (10:10:24) dù D22 cần D21. Lý do: cả 34 issue bitgert **không có** `dependsOn`/`parentId`/`autoDispatch`; quan hệ chỉ nằm trong mô tả, nên `eligibleIssues` không biết để chặn.
- `run-1796897424421897476` (D22): agent `implement` phát hiện thiếu D21 trên `master`, nộp `human` → run treo `waiting_approval`. Không ai trigger lại.
- `run-1796897424634439991` (D21): người vận hành phải cho `implement` chạy lại tay (attempt 2).

### Cơ chế đang có (đã đọc code)
| Chỗ | Hành vi | Giới hạn |
|---|---|---|
| `schedule.Service.eligibleIssues` (`internal/schedule/service.go:548`) | Bỏ qua issue có task (`IssueHasTask`), khoá/đóng/xong/cancelled/ignored, còn `UnmetIssuePrerequisites` | Chỉ nhìn issue khớp `matchingIssues` (lọc `issueStatuses`, source, project). Không bao giờ nhìn tới prerequisite nằm ngoài bộ lọc. |
| `executeJob` (`service.go:399-452`) | Lặp `eligible` theo thứ tự `matchingIssues`, tối đa `DispatchLimit()` | Không ưu tiên issue đang chặn issue khác. |
| `planIssueDispatch` (`internal/httpapi/dispatch.go:139`) | `scheduled && IssueHasTask` → 409 "already gone through LOOP" | Issue đã từng chạy (kể cả bị hoãn) không bao giờ được job nhận lại. |
| `dispatchIssue` rerun (`dispatch.go:303`) | `Rerun` → task id `task-<nanos>`, `dispatchMode=rerun` | Task id ngẫu nhiên ⇒ hai nguồn rerun cùng lúc (job + autoDispatch) **không** bị `ReserveIssueDispatch` chặn trùng. |
| `dispatchReadyDependents` (`internal/httpapi/issue_dependencies.go:67`) | 30 giây/lần, chỉ `autoDispatch=true` + có khai báo prerequisite + `!IssueHasTask` | Cùng chặn vĩnh viễn issue đã có task. |
| `taskStatusFromRun` / `issueStatusFromLatestTask` (`internal/httpapi/tasks.go:230-260`) | run `failed` → task `failed` → issue `blocked`; run `cancelled` → issue `cancelled` | Không có trạng thái "hoãn chờ prerequisite": huỷ run để hoãn sẽ làm issue thành `cancelled`, và một issue `cancelled` lại **chặn** mọi issue phụ thuộc nó. |
| Gate (`internal/domain/gate_result.go:30`, `internal/gatemcp/server.go:53,233`, `internal/engine/gate_submit.go:59`) | Chỉ `pass|rework|fail|human` | Agent thấy thiếu điều kiện chỉ có `human` (treo) hoặc `fail` (issue `blocked`, không phân biệt được với lỗi thật). |
| `gatemcp` chạy trong binary `cmd/agentflow-gate-mcp` (phát cùng runner) | Validate decision ở cả hai đầu | Runner cũ sẽ từ chối decision mới ⇒ cần cổng phiên bản runner (mẫu `RunnerVersion*` ở `internal/domain/runner.go:100-140`). |
| MCP `issues_save` (`internal/application/operations.go:43`) | Mô tả đủ `dependsOn`/`parentId`/`autoDispatch`, luật, dùng id LoopForge | Agent tạo issue (plan-issue-creator, cấu hình trên nền tảng, **không** nằm trong repo) chưa làm theo. |
| `docs/issue-dependencies*.md` (D4 của #10) | Có quy ước tạo issue từ plan | Dòng "issue bị bỏ qua … không bị ghi thành blocker" sẽ sai khi D2 của #10 merge; chưa nói gì về hoãn/rerun/đẩy prerequisite. |
| Plan #10 D2 (blocker `kind=dependency`, `dependencyWaitingTotal`) | Code nằm ở branch `feature/requirement-12-20261209-2353` (`314d21e`), merge sạch vào `main` | **Chưa vào `main`**. Plan này dựng tiếp trên shape blocker đó. |

### Người dùng / mục tiêu
- **Người vận hành**: bật job một lần, bộ issue có dependency tự chạy đúng thứ tự, không phải bấm tay, không còn run treo vì thiếu prerequisite; nhìn bảng job biết A chờ B, B đã được đẩy, A sẽ được rerun.
- **Agent `implement`** (và mọi node của LOOP gắn issue): có một đường kết thúc gọn "hoãn vì chờ prerequisite" thay cho `human`.
- **Agent tạo issue** (plan-issue-creator): ghi `dependsOn` thật.
- **Chủ project**: không có issue `backlog` nào tự chạy nếu không cho phép.

Thành công (theo yêu cầu):
1. A (`todo`) phụ thuộc B (`backlog`), job bật đẩy prerequisite: sau ≤ 1 chu kỳ B được dispatch, A không chạy trước B.
2. B `done`: A tự chạy (lần đầu hoặc rerun) trong ≤ 1 chu kỳ job, hoặc ≤ 30 giây nếu `autoDispatch`.
3. Không còn run `waiting_approval` chỉ vì prerequisite chưa xong.
4. Issue không có dependency: hành vi không đổi (test hồi quy).

### Phạm vi
- Trong: (1) đẩy prerequisite; (2) hoãn + rerun; (3) dependency vào dữ liệu (agent tạo issue, agent implement, backfill); (4) hiển thị.
- Ngoài: dependency khác project; đổi `Completed()`; đồng bộ dependency lên TAPD/Gongfeng; job AI (`assistantPrompt`) — chỉ trigger job; huỷ/đẩy prerequisite xuyên job khác project.

### Domain model (thêm vào mô hình của #10)
```
Issue A ──dependsOn──▶ Issue B ──dependsOn──▶ Issue C      (đồ thị không vòng, ValidateIssueRelations)
Run
  deferral?: RunDeferral          // chỉ có khi node nộp decision "defer" hợp lệ
    nodeId, reason, at
    waitFor: [IssueID]            // prerequisite chưa xong lúc hoãn (đã resolve từ #n / id)
    workBranches: {repoId: branch}// nhánh work đã có trên remote lúc hoãn (để rerun dùng lại)
Task.status += "deferred"         // suy ra từ Run{status=cancelled, deferral!=nil}
Issue (view, chỉ đọc) += deferral: {taskId, runId, waitFor, at, count}   // từ task mới nhất
ScheduleJob += promotePrerequisites: bool
ScheduleJobBlocker(kind=dependency) += promoted: [{issueId, number, runId}], rerun: bool, stuck: [{issueId, number, reason}]
PrerequisiteFrontier(A) = các prerequisite (đệ quy, cha–con + dependsOn) chưa xong của A
                           mà bản thân đã hết prerequisite chưa xong  → ứng viên đẩy, theo thứ tự topo
```

## Quyết định (2026-12-10, Planner; owner duyệt qua PR plan)

1. **Hoãn = decision gate mới `defer`**, không phải `fail`/`human`/huỷ run.
   - Payload: `decision:"defer"`, `reason` (bắt buộc), `waitFor: string[]` (bắt buộc, 1–10 phần tử; nhận id `issue-…` hoặc số `#n`/`n` cùng project, engine resolve).
   - Engine chỉ chấp nhận khi: run gắn issue (`ExecutionContext.IssueID`), mọi `waitFor` resolve được về issue cùng project, **ít nhất một** phần tử đang chưa `Completed()`, thêm vào `dependsOn` không vi phạm `ValidateIssueRelations`, và số lần hoãn liên tiếp của issue < `MaxIssueDeferrals = 3`.
   - Hợp lệ ⇒ engine (một giao dịch) ghi `dependsOn ∪ waitFor` lên issue + operation, dừng các node đang chạy, kết thúc run với `status=cancelled` và `Run.Deferral`. Không hợp lệ ⇒ **hạ thành `human`** với `actionRequired` nêu rõ lý do từ chối (không bao giờ rerun vô hạn, không bao giờ mất tín hiệu).
   - Loại: (a) `fail` + mã lý do trong text — không phân biệt chắc chắn được, issue thành `blocked`; (b) agent tự `issues_save` rồi `human` — vẫn treo; (c) thêm run status `deferred` — đụng mọi chỗ liệt kê run status (UI, metrics, retention) cho một khác biệt mà `Run.Deferral` mô tả được.
2. **Phân biệt task hoãn với task thất bại**: task status mới `deferred`, chỉ sinh ra từ `Run{status=cancelled, Deferral≠nil}`. Issue có task mới nhất `deferred` ⇒ issue status `todo`. Huỷ tay, lỗi, `fail` giữ nguyên hành vi cũ.
3. **Chống rerun vô hạn**: rerun chỉ khi task mới nhất `deferred` **và** `UnmetIssuePrerequisites` rỗng **và** số task `deferred` liên tiếp cuối cùng < 3. Mỗi lần hoãn bắt buộc chỉ ra một prerequisite đang chưa xong ⇒ mỗi vòng hoãn→rerun phải có ít nhất một issue chuyển sang xong. Lần hoãn thứ 3 bị hạ thành `human`.
4. **Rerun một lần duy nhất cho mỗi lần hoãn**: task id rerun tất định `task-rerun-<deferredTaskId>` ⇒ `ReserveIssueDispatch` chặn trùng giữa job, `autoDispatch` và nhiều instance. Dispatch mode `rerun`; nếu `Run.Deferral.workBranches` có nhánh thì dùng lại với `RequireExistingWorkBranch`, không có thì tạo nhánh như dispatch thường.
5. **Ai rerun**: cả trigger job (≤ 1 chu kỳ, nếu issue khớp bộ lọc — issue đã về `todo`) và `dispatchReadyDependents` (≤ 30 giây, nếu `autoDispatch`). Không cần `autoDispatch` để job rerun.
6. **Đẩy prerequisite là opt-in theo job**: `ScheduleJob.promotePrerequisites` (mặc định `false`, job cũ giữ hành vi). Lý do: theo quy ước plan, `backlog` = "chưa được chạy tự động"; tự chạy `backlog` là thay đổi ý nghĩa nên chủ job phải bật. Tài liệu khuyến nghị bật cho job chạy bộ issue theo plan. *(Điểm owner cần xác nhận khi duyệt PR plan: mặc định `false`.)*
7. **Cách đẩy = dispatch trực tiếp** prerequisite trong cùng lần thực thi (không đổi `backlog → todo` rồi chờ chu kỳ sau): đạt "≤ 1 chu kỳ" kể cả khi job không lọc `todo`; dùng chung đường `dispatchScheduledRun`. Ghi operation trên B ("aiSchedule `<job>` chạy trước vì #A đang chờ") và A ("aiSchedule `<job>` đã chạy prerequisite #B").
8. **Điều kiện được đẩy** (B thuộc `PrerequisiteFrontier(A)`): cùng project; không `Completed()`; không `cancelled`/`blocked`/`AutomationState=ignored`/`WithoutSOP()`/`DeliveryLocked()`/`ExecutionBlockedReason()`; resolve được workflow (`job.ResolveWorkflow`); **chưa có task** — hoặc task mới nhất `deferred` và đủ điều kiện rerun (Quyết định 3). B có task khác (đang chạy, lỗi, chờ duyệt) ⇒ không đụng, ghi vào `stuck` của blocker để người vận hành thấy.
9. **Thứ tự & giới hạn**: mỗi lần thực thi, suất `maxDispatch` dùng theo thứ tự (1) prerequisite cần đẩy — duyệt các A đang chờ theo số tăng dần, frontier của mỗi A theo thứ tự topo (sâu nhất trước, rồi số issue); (2) issue `eligible` thường (gồm rerun). Mỗi issue dispatch tối đa một lần mỗi lần thực thi. Cổng baseline (`guard`) áp cho cả issue được đẩy. Thay Quyết định 7 của #10.
10. **Dependency vào dữ liệu**: (a) instruction gate trong repo (engine) dạy mọi agent của LOOP gắn issue dùng `defer` — đòn bẩy chính, không phụ thuộc cấu hình agent; (b) prompt mẫu cho plan-issue-creator / implement lưu trong repo, **áp lên nền tảng là thao tác ngoài repo** (D8, backlog); (c) backfill issue cũ là issue riêng chỉ chạy khi owner duyệt (D9, backlog).

## Architecture note

### Target shape
```
web/app (UI-only)          sync-schedule.js: mục "Đang chờ dependency" (+ đã đẩy / sẽ rerun / kẹt), form job: promotePrerequisites
                           issue-drawer.js: huy hiệu "Hoãn – chờ #n, sẽ tự chạy lại"
   │ REST JSON — contract: docs/api/openapi.yaml
internal/httpapi           tasks.go: run(cancelled+deferral) → task deferred → issue todo
                           dispatch.go: rerun sau hoãn (scheduled được phép, task id tất định, dùng lại nhánh)
                           issue_dependencies.go: autoDispatch cũng rerun; issue view += deferral
                           schedule.go: lưu/validate promotePrerequisites
internal/schedule          eligibleIssues: + ứng viên rerun; executeJob: đẩy frontier trước, ghi promoted/stuck
internal/engine            gate_defer.go: validate + ghi dependsOn + kết thúc run có Deferral; instruction "defer"
internal/gatemcp           schema decision += defer, waitFor
   │
internal/repo              IssuesRepo.DeferredRerunReady(issue) / LatestDeferredTask / ProjectIssues (đã có)
   │
internal/domain            ParseGateResult(+defer), GateResult.WaitFor, RunDeferral, TaskStatusDeferred,
                           MaxIssueDeferrals, PrerequisiteFrontier (thuần, không I/O), RunnerVersionGateDefer
```
- Backend Go là service; UI chỉ render dữ liệu API. Luật "đã xong" vẫn duy nhất ở `UnmetIssuePrerequisites`; frontier là hàm thuần dựng trên nó.
- Một predicate cho rerun (`repo`), dùng chung bởi scheduler, `dispatchReadyDependents`, `planIssueDispatch` và issue view — không viết lại điều kiện ở từng nơi.

### API contract (thêm, đều `omitempty`, tương thích ngược)
- Gate (`submit_gate_result`): `decision` += `defer`; `waitFor: string[]` (bắt buộc với `defer`, cấm với decision khác).
- `Run.deferral`: `{nodeId, reason, at, waitFor: string[], workBranches: {repoId: branch}}`.
- `Task.status` += `deferred`.
- `Issue.deferral` (chỉ đọc): `{taskId, runId, waitFor: IssuePrerequisite[], at, count}` — có khi task mới nhất `deferred`.
- `ScheduleJob.promotePrerequisites: boolean`.
- `ScheduleJobBlocker` (`kind=dependency`, từ #10 D2) += `promoted: [{issueId, issueNumber, runId}]`, `rerun: boolean` (issue này là rerun sau hoãn, đang chờ), `stuck: [{issueId, issueNumber, reason}]`.

### Evolution
- Ổn định: tên `defer`/`waitFor`, `Run.deferral`, task `deferred`, `promotePrerequisites`, các trường blocker mới.
- Đổi được ở v2: `MaxIssueDeferrals` thành cấu hình project; đẩy prerequisite sang job của project khác; chính sách thứ tự (ưu tiên theo số issue bị chặn); thêm nguồn hoãn khác (script node) dùng cùng `Run.Deferral`.
- Không tự đóng đường: không mã hoá "hoãn" trong text lý do; không thêm run status mới; không để scheduler tự tính "đã xong"; không để UI suy luận frontier.

### Reuse
- `domain.UnmetIssuePrerequisites`, `ValidateIssueRelations`, `NormalizeIssueRelations`, `IssuePrerequisite`.
- `IssuesRepo.ProjectIssues`, `ReserveIssueDispatch`, `PatchIssue` + `AppendOperation` (mẫu `recordDependencyOperation`).
- `dispatchIssue`/`dispatchScheduledRun` (không viết đường dispatch thứ hai), `engine.SupersedeIssueRuns`.
- Blocker `kind=dependency` + `mergeBlockers` theo key của #10 D2; `schedule-blocker-card` UI.
- Mẫu cổng phiên bản runner `versionAtLeast` (`internal/domain/runner.go`).

### Clean-code bar
- `PrerequisiteFrontier` thuần (input: issue, project issues, predicate `promotable`), có test bảng; không gọi repo trong domain.
- `executeJob` gọi helper `planDispatchOrder(job, matched)` trả về danh sách có lý do (`promoted`/`eligible`/`rerun`), vòng dispatch giữ gọn như hiện tại.
- Engine xử lý `defer` trong file riêng `gate_defer.go`; `applyGateResult` chỉ thêm một nhánh.
- Mọi đường mới có test hồi quy "issue không có dependency/không hoãn ⇒ không đổi".

### Debt policy
- Cho phép: `MaxIssueDeferrals` hằng số 3; frontier quét O(n) issue của project mỗi lần thực thi (như #10). Trả nợ khi project > vài nghìn issue → chỉ mục cạnh.
- Cho phép: prompt agent trên nền tảng cập nhật tay (D8). Trả nợ khi nền tảng có seed agent theo repo.
- Không cho phép: điều kiện rerun viết lặp ở nhiều chỗ; nhận diện hoãn qua chuỗi lỗi; tự đổi status `backlog` của issue khi job không bật `promotePrerequisites`.

### Rủi ro → giảm thiểu
| Rủi ro | Giảm thiểu |
|---|---|
| Runner cũ (gatemcp cũ) từ chối `defer` ⇒ agent kẹt | Engine chỉ đưa lựa chọn `defer` vào instruction khi runner ≥ `RunnerVersionGateDefer`; nếu không, giữ instruction cũ (D2). |
| Agent lạm dụng `defer` để né việc | Bắt buộc ≥ 1 `waitFor` chưa xong; cap 3; mỗi lần ghi operation + `dependsOn` thấy được trên issue. |
| Rerun trùng (job + autoDispatch + nhiều instance) | Task id tất định `task-rerun-<deferredTaskId>` + `ReserveIssueDispatch` (D3, có test song song). |
| Tự chạy issue `backlog` ngoài ý chủ project | Opt-in `promotePrerequisites`, mặc định tắt; operation ghi rõ job nào đẩy. |
| Đẩy B làm hết suất của issue thường | Có chủ đích (B mở khoá A); `maxDispatch` vẫn là trần tổng; UI hiện `promoted`. |
| Issue hoãn về `todo` nhưng job không lọc `todo` | Tài liệu yêu cầu `issueStatuses` có `todo`; `autoDispatch` vẫn rerun độc lập bộ lọc. |
| D2 của #10 chưa merge ⇒ chưa có blocker `kind=dependency` | D5 và D6 phụ thuộc D2 #10 (ghi rõ ở Deps); D1–D4 không cần nó. |
| Đổi `cancelled`→`deferred` làm issue phụ thuộc bị chặn sai | Issue hoãn về `todo` (không `cancelled`), nên issue phụ thuộc nó vẫn chờ đúng; test ở D3. |

## Hạng mục

Wave (không hai hạng mục sửa chung file trong một wave):
- **Wave 1**: D1.
- **Wave 2**: D2 ∥ D3 (engine/gatemcp · httpapi tasks/dispatch/issue view/repo) — file rời nhau.
- **Wave 3**: D4 (scheduler rerun) — cần D3; sau đó D5 (đẩy prerequisite) — cùng `internal/schedule/service.go` nên **nối tiếp** D4, cần thêm D2 của plan #10.
- **Wave 4**: D6 (UI) ∥ D7 (docs + prompt mẫu).
- D8, D9: backlog.

Phụ thuộc ngoài plan: **#10-D2** = issue "Tác vụ định kỳ: ghi blocker dependency vào job và lần chạy" của plan `2026-12-09-issue-dependencies-finish` (branch `feature/requirement-12-20261209-2353`). Khi tạo issue, tra id LoopForge của issue đó trong project và thêm vào `dependsOn` của D5, D6; nếu nó đã `done` thì bỏ qua.

### Checklist
| Dn | Tiêu đề | Trạng thái | Lý do (bắt buộc nếu backlog/dropped) | Deps |
|---|---|---|---|---|
| D1 | Domain: decision `defer`, `RunDeferral`, task `deferred`, `PrerequisiteFrontier` | todo | — | — |
| D2 | Engine + gate MCP: xử lý `defer` (ghi `dependsOn`, kết thúc run gọn), instruction có cổng phiên bản runner | todo | — | D1 |
| D3 | API: task/issue state sau hoãn, đường dispatch rerun (scheduled + autoDispatch), view `deferral` | todo | — | D1 |
| D4 | Scheduler: nhận issue đã hoãn để rerun khi prerequisite xong | todo | — | D3 |
| D5 | Scheduler: `promotePrerequisites` — đẩy prerequisite theo thứ tự topo, ghi operation + blocker | todo | — | D1, D4, #10-D2 |
| D6 | UI: bảng job hiện chờ / đã đẩy / sẽ rerun / kẹt; form job; huy hiệu hoãn trên issue; vi/en | todo | — | D3, D5, #10-D2 |
| D7 | Tài liệu + openapi + prompt mẫu (plan-issue-creator, implement) | todo | — | D2, D3, D5 |
| D8 | Áp prompt mẫu lên agent plan-issue-creator / implement trên nền tảng | backlog | cần thao tác thủ công ngoài repo (cấu hình agent trên nền tảng LoopForge) | D7 |
| D9 | Backfill `dependsOn` cho issue cũ (bitgert D9, D20, D23–D26, D40…) + dọn run D22 đang treo | backlog | cần owner quyết: sửa dữ liệu thật của project bitgert, chỉ chạy khi owner duyệt danh sách đề xuất | — |

### D1 — Domain: decision `defer`, `RunDeferral`, task `deferred`, `PrerequisiteFrontier`
- Trạng thái: todo
- **Goal**: Đặt mọi kiểu dữ liệu và luật thuần cho hoãn/rerun/đẩy ở một chỗ để D2–D5 chỉ tiêu thụ.
- **Acceptance Criteria**:
  - `GateResult` thêm `WaitFor []string` (`waitFor,omitempty`). `ParseGateResult` nhận `defer`: bắt buộc `reason` và 1–10 `waitFor` không rỗng (trim, bỏ trùng), cấm `route`; decision khác mà có `waitFor` ⇒ lỗi. Test bảng cho mọi nhánh; 4 decision cũ không đổi.
  - `RunDeferral{NodeID, Reason, At, WaitFor []string, WorkBranches map[string]string}`; `Run.Deferral *RunDeferral` (`deferral,omitempty`).
  - Hằng `TaskStatusDeferred = "deferred"`, `MaxIssueDeferrals = 3`, `RunnerVersionGateDefer` (giá trị = phiên bản runner phát hành kèm D2, ghi trong code comment) + `Runner.SupportsGateDefer()`.
  - `PrerequisiteFrontier(issue Issue, projectIssues []Issue, promotable func(Issue) (bool, string)) (ready []Issue, stuck []FrontierStuck)`: đi đệ quy qua cùng quan hệ `UnmetIssuePrerequisites` dùng (dependsOn + con chưa xong), chống lặp bằng visited, trả `ready` = prerequisite chưa xong mà bản thân không còn prerequisite chưa xong và `promotable` = true, theo thứ tự topo (sâu nhất trước, cùng mức theo số issue); `stuck` = prerequisite không đẩy được kèm lý do. Test: chuỗi A→B→C (chỉ C ready), kim cương A→{B,C}→D (D một lần), B cancelled (stuck), B đã xong (bỏ qua), con chưa xong của A, issue không có prerequisite (rỗng).
  - `go test ./internal/domain/...` xanh; không đổi hành vi nào ngoài thêm.
- **Files**: `internal/domain/gate_result.go`, `internal/domain/run.go`, `internal/domain/task.go`, `internal/domain/runner.go`, `internal/domain/issue_prerequisite_frontier.go` (mới), `internal/domain/issue_prerequisite_frontier_test.go` (mới), `internal/domain/gate_result_test.go` (thêm case; tạo mới nếu chưa có).
- **Deps**: —
- **Size**: S
- **Lane**: shared-foundation / contract
- **Architecture fit**: luật thuần trong `domain`, dựng trên `UnmetIssuePrerequisites`; không I/O.
- **Ngoài phạm vi**: engine, httpapi, scheduler.

### D2 — Engine + gate MCP: xử lý `defer`
- Trạng thái: todo
- **Goal**: Agent thấy thiếu prerequisite thì kết thúc run gọn, issue tự ghi `dependsOn`; không còn `waiting_approval` vì lý do này.
- **Acceptance Criteria**:
  - `internal/gatemcp`: schema `decision` có `defer`, thêm `waitFor` (mảng chuỗi, mô tả: "LoopForge issue ids (issue-…) or #numbers in the same project that must be delivered first"); validate dùng `domain.ParseGateResult` (không lặp luật).
  - `engine/gate_defer.go`: khi node nộp `defer`:
    - Run không gắn issue ⇒ hạ thành `human` (`actionRequired` nêu "defer chỉ dùng cho LOOP gắn issue").
    - Resolve từng `waitFor` (id hoặc `#n`/`n`) về issue cùng project; không resolve được, không còn chưa-xong nào, vi phạm `ValidateIssueRelations` khi gộp vào `dependsOn`, hoặc issue đã có ≥ `MaxIssueDeferrals - 1` task `deferred` liên tiếp ⇒ hạ thành `human` kèm lý do cụ thể.
    - Hợp lệ ⇒ `PatchIssue`: `dependsOn = dependsOn ∪ resolved` (giữ thứ tự cũ, normalize) + `AppendOperation{Actor:"LoopForge", Action:"defer", Detail:"Hoãn chờ #n…: <reason>"}`; dừng node khác đang chạy; ghi `Run.Deferral` (gồm `workBranches` của các repo mà nhánh work đã tồn tại trên remote, kiểm bằng cơ chế git hiện có; lỗi kiểm ⇒ bỏ trống, không chặn); kết thúc run `cancelled` với message "Deferred: waiting for #n…". Không đổi trạng thái issue ở đây (D3 suy ra).
  - Instruction gate (`appendSubmitGateInstruction`, cả en và zh) thêm dòng `defer` **chỉ khi** run gắn issue và runner `SupportsGateDefer()`: "defer: the work cannot start or continue because another requirement in this project must be delivered first (e.g. its code is not on the base branch). Put those requirements in waitFor. The platform records the dependency, ends this run and reruns it automatically when they are done. Do not use defer for any other problem." Bản retry cũng liệt kê `defer` theo cùng điều kiện.
  - Test engine: (a) defer hợp lệ ⇒ run `cancelled` + `Deferral`, issue có `dependsOn` + operation, không có node `waiting_approval`; (b) `waitFor` đã xong hết ⇒ `human`; (c) id khác project ⇒ `human`; (d) tạo vòng ⇒ `human`; (e) lần hoãn thứ 3 ⇒ `human`; (f) run không gắn issue ⇒ `human`; (g) runner cũ ⇒ instruction không có `defer`; (h) `pass/rework/fail/human` không đổi (hồi quy). Test gatemcp chấp nhận/từ chối payload.
- **Files**: `internal/gatemcp/server.go`, `internal/gatemcp/server_test.go`, `internal/engine/gate_submit.go`, `internal/engine/gate_defer.go` (mới), `internal/engine/gate_defer_test.go` (mới), `internal/engine/node_outcome.go` (chỉ nhánh gọi defer), `internal/engine/node_execute.go` (chỉ nếu cần truyền runner/issue vào instruction).
- **Deps**: D1
- **Size**: M
- **Lane**: backend
- **Architecture fit**: thêm một nhánh decision, logic riêng file; dùng luật domain cho validate; engine đã có `repo` để patch issue.
- **Ngoài phạm vi**: rerun (D3/D4), UI.

### D3 — API: trạng thái sau hoãn + đường dispatch rerun + view `deferral`
- Trạng thái: todo
- **Goal**: Run hoãn làm issue về `todo`; một predicate duy nhất quyết khi nào được rerun; dispatch rerun an toàn chống trùng và dùng lại nhánh; `autoDispatch` tự rerun.
- **Acceptance Criteria**:
  - `tasks.go`: run `cancelled` có `Deferral` ⇒ task `deferred` (kể cả khi đồng bộ lại sau restart); `issueStatusFromLatestTask(…, "deferred")` ⇒ `todo` (trừ closed/tracker closed/delivery locked giữ luật cũ). Run `cancelled` không có `Deferral` ⇒ như cũ (`cancelled`).
  - `IssuesRepo.DeferredRerunReady(issue) (deferredTask domain.Task, ok bool)`: task mới nhất `deferred`, issue không `Completed`/`cancelled`/`blocked`/ignored/`WithoutSOP`/`ExecutionBlockedReason`, `UnmetIssuePrerequisites` rỗng, số task `deferred` liên tiếp cuối < `MaxIssueDeferrals`. Là chỗ **duy nhất** chứa điều kiện này.
  - `planIssueDispatch`: `scheduled && IssueHasTask` vẫn 409, **trừ** khi `DeferredRerunReady` ⇒ đi đường rerun. `dispatchIssue` với rerun sau hoãn: task id `task-rerun-<deferredTaskId>`, `dispatchMode=rerun`, giữ `ScheduleJobID`/`TriggerOrigin` của nguồn gọi; repo có trong `Deferral.WorkBranches` ⇒ `rc.WorkBranch` + `RequireExistingWorkBranch=true`. Rerun tay hiện có (`Rerun:true` từ UI) không đổi.
  - Hàm export cho scheduler (vd `dispatchRerunAfterDeferral` hoặc mở rộng `dispatchScheduledRun`) để D4 không phải biết chi tiết task id.
  - `dispatchReadyDependents`: issue `autoDispatch` có `DeferredRerunReady` ⇒ rerun (operation "Prerequisite đã xong, tự chạy lại LOOP"); issue chưa có task giữ hành vi cũ.
  - `issueDeletionView` thêm `Deferral *issueDeferralView` (`deferral,omitempty`): `{taskId, runId, at, count, waitFor: IssuePrerequisite[]}` (trạng thái hiện tại của từng `waitFor`), chỉ khi task mới nhất `deferred`; list tính theo một lần nạp task/issue mỗi request (không O(n²)).
  - Test: (a) run hoãn ⇒ task `deferred`, issue `todo`; (b) huỷ tay ⇒ `cancelled` như cũ; (c) B chưa xong ⇒ không rerun (409 cho scheduled, autoDispatch bỏ qua); (d) B done ⇒ autoDispatch rerun một lần, task id tất định, nhánh dùng lại; (e) gọi rerun song song hai lần ⇒ đúng một run; (f) 3 task `deferred` liên tiếp ⇒ không rerun; (g) issue không quan hệ, chưa có task ⇒ dispatch/autoDispatch như cũ (hồi quy); (h) view có/không `deferral`.
- **Files**: `internal/httpapi/tasks.go`, `internal/httpapi/dispatch.go`, `internal/httpapi/issue_dependencies.go`, `internal/httpapi/issue_deletion_view.go`, `internal/httpapi/schedule.go` (chỉ `dispatchScheduledRun`), `internal/repo/issue_dependencies.go`, `internal/httpapi/issue_deferral_test.go` (mới), `internal/repo/issue_deferral_test.go` (mới).
- **Deps**: D1
- **Size**: M
- **Lane**: backend / contract
- **Architecture fit**: một predicate trong repo, dùng lại `dispatchIssue` + `ReserveIssueDispatch`; view tính toán theo mẫu `unmetPrerequisites`.
- **Ngoài phạm vi**: scheduler (D4), UI (D6).

### D4 — Scheduler: rerun issue đã hoãn khi prerequisite xong
- Trạng thái: todo
- **Goal**: Trigger job tự nhận lại issue đã hoãn trong ≤ 1 chu kỳ sau khi prerequisite xong.
- **Acceptance Criteria**:
  - `eligibleIssues`: issue có task nhưng `DeferredRerunReady` ⇒ eligible (đánh dấu rerun); issue có task khác ⇒ bỏ qua như cũ. Dispatch rerun qua hàm của D3; tính vào `maxDispatch`; qua `guard` baseline như issue thường.
  - Issue đã hoãn mà prerequisite chưa xong ⇒ vẫn vào nhóm chờ (blocker dependency của #10-D2 nếu đã merge; không thì chỉ bỏ qua).
  - `exec.Runs` ghi run rerun; lỗi "already ran" từ cuộc đua với autoDispatch ⇒ `continue` như hiện tại (không làm job `failed`).
  - Test: (a) A hoãn chờ B, B `done` ⇒ lần chạy kế tiếp rerun A đúng một lần; (b) B chưa xong ⇒ không rerun; (c) autoDispatch đã rerun trước ⇒ job bỏ qua, không lỗi; (d) issue có task `failed` ⇒ vẫn bỏ qua (hồi quy); (e) job không có dependency ⇒ hành vi cũ.
- **Files**: `internal/schedule/service.go`, `internal/schedule/deferred_rerun_test.go` (mới).
- **Deps**: D3
- **Size**: S
- **Lane**: backend
- **Architecture fit**: scheduler chỉ hỏi predicate của repo; không tự suy luận trạng thái task.
- **Ngoài phạm vi**: đẩy prerequisite (D5).

### D5 — Scheduler: `promotePrerequisites`
- Trạng thái: todo
- **Goal**: Job đang thấy A chờ B thì tự chạy B (đệ quy theo thứ tự topo) trong cùng lần thực thi, tôn trọng `maxDispatch` và các trạng thái không được đụng.
- **Acceptance Criteria**:
  - `ScheduleJob.PromotePrerequisites bool` (`promotePrerequisites,omitempty`); lưu qua `PUT /api/schedule-jobs` và tool `schedule_jobs_save` (chỉ trigger job; job AI bỏ qua); job cũ = `false`.
  - Khi bật: với mỗi A trong nhóm chờ (theo số tăng dần), gọi `domain.PrerequisiteFrontier` với predicate theo Quyết định 8 (dùng `DeferredRerunReady` cho B đã hoãn); gom `ready` không trùng; dispatch theo Quyết định 9: prerequisite trước, rồi `eligible`; tổng ≤ `DispatchLimit()`; mỗi issue tối đa một lần mỗi lần thực thi; issue `eligible` cũng là prerequisite thì tính một lần (ở nhóm đầu).
  - Mỗi B được dispatch: operation trên B và trên từng A liên quan (Quyết định 7), ghi job id. Không ghi operation khi không dispatch (không spam mỗi chu kỳ).
  - Blocker dependency (shape của #10-D2) của A thêm `promoted` (B đã dispatch lần này, kèm `runId`), `stuck` (B không đẩy được + lý do), `rerun=true` nếu A đang chờ để rerun. `mergeBlockers` giữ `Since` như #10-D2.
  - Tắt (mặc định): không đẩy gì; thứ tự dispatch như cũ (hồi quy).
  - Test: (a) A `todo` → B `backlog`, `maxDispatch=2` ⇒ B dispatch, A không; operation trên A và B; (b) A→B→C (C chưa xong, không prerequisite) ⇒ chỉ C; (c) B `blocked`/`cancelled`/ignored/`sopMode=none`/đang chạy ⇒ không dispatch, có trong `stuck`; (d) `maxDispatch=1` với 2 A chờ 2 B ⇒ đúng 1 dispatch, ưu tiên A số nhỏ; (e) B đã hoãn và đủ điều kiện ⇒ rerun B; (f) cờ tắt ⇒ như trước; (g) cổng baseline chặn repo của B ⇒ B không dispatch, job `waiting` như luật hiện có.
- **Files**: `internal/schedule/service.go`, `internal/schedule/promote_prerequisites_test.go` (mới), `internal/domain/sync.go`, `internal/httpapi/schedule.go` (chỉ phần lưu/validate job), `internal/application/operations.go` (mô tả `schedule_jobs_save`).
- **Deps**: D1, D4, #10-D2
- **Size**: M
- **Lane**: backend / contract
- **Architecture fit**: helper `planDispatchOrder` trong scheduler; graph walk ở domain; dispatch qua đường có sẵn; blocker mở rộng shape của #10-D2, không thêm struct mới.
- **Ngoài phạm vi**: đẩy xuyên project; đổi status `backlog → todo`.

### D6 — UI: bảng job + issue
- Trạng thái: todo
- **Goal**: Người vận hành thấy A chờ B, B đã được đẩy (run nào), A sẽ được rerun, B nào đang kẹt; bật/tắt đẩy prerequisite trên form job; issue hiện trạng thái hoãn.
- **Acceptance Criteria**:
  - `sync-schedule.js`: mục "Đang chờ dependency" cho blocker `kind=dependency`, hiện cả khi `lastStatus=success` (phần UI lịch còn thiếu của D3 plan #10): mỗi dòng `#A tiêu đề` → prerequisite (số, tiêu đề, trạng thái, dependency/con); nhãn "đã đẩy · run …" (link run) cho `promoted`, "kẹt: <lý do>" cho `stuck`, "sẽ tự chạy lại khi xong" khi `rerun`; "và N issue khác" khi `dependencyWaitingTotal` lớn hơn số blocker. Blocker baseline giữ markup cũ.
  - Form trigger job: checkbox "Tự chạy trước các prerequisite (kể cả issue backlog)" ↔ `promotePrerequisites`, có mô tả ngắn hệ quả; ẩn với job AI.
  - `schedule-executions.js`: lịch sử lần chạy hiện blocker dependency + promoted của lần đó.
  - `issue-drawer.js`/`issue-model.js`: issue có `deferral` ⇒ huy hiệu "Hoãn – chờ #n… (lần k/3), sẽ tự chạy lại" + link run hoãn; danh sách task/run hiển thị status `deferred` có nhãn riêng (không hiển thị như lỗi).
  - Mọi chuỗi mới qua `lfT(zh,en)` và có key trong `web/i18n-vi.js`.
  - Test JS + harness Go theo mẫu `web/*_test.go`: render khi `success`; promoted/stuck/rerun; checkbox round-trip; issue có/không `deferral`; có key vi.
- **Files**: `web/app/sync-schedule.js`, `web/app/schedule-executions.js`, `web/app/issue-drawer.js`, `web/app/issue-model.js`, `web/i18n-vi.js`, `web/i18n-en.js`, `web/sync.css`, `web/schedule_dependency_promotion_test.js` + `web/schedule_dependency_promotion_test.go` (mới), `web/issue_deferral_test.js` + `web/issue_deferral_test.go` (mới).
- **Deps**: D3, D5, #10-D2
- **Size**: M
- **Lane**: ui
- **Architecture fit**: UI-only, chỉ render trường API; dùng lại card blocker và `issuePrerequisiteLabel`.
- **Ngoài phạm vi**: đồ thị trực quan; dịch lỗi server.

### D7 — Tài liệu, openapi, prompt mẫu
- Trạng thái: todo
- **Goal**: Contract đủ; người vận hành và agent biết dùng `defer`, `promotePrerequisites`; có prompt mẫu để áp lên agent nền tảng.
- **Acceptance Criteria**:
  - `docs/api/openapi.yaml`: `Run.deferral`, `Task.status` có `deferred`, `Issue.deferral` (readOnly), `ScheduleJob.promotePrerequisites`, blocker `promoted`/`stuck`/`rerun` (cùng chỗ blocker dependency của #10-D2; nếu #10-D2 chưa thêm schema blocker dependency thì D7 thêm đầy đủ). `go test ./docs/api/...` xanh.
  - `docs/issue-dependencies.md` + `.vi.md`: sửa đoạn "không bị ghi thành blocker" cho khớp #10-D2; thêm mục "Hoãn và tự chạy lại" (decision `defer`, `waitFor`, cap 3, issue về `todo`, ai rerun, dùng lại nhánh) và "Đẩy prerequisite" (`promotePrerequisites`, điều kiện, thứ tự, operation); cập nhật bảng so sánh job/autoDispatch/tay; khuyến nghị job chạy bộ issue theo plan: `issueStatuses:["todo"]` + `promotePrerequisites:true` nếu chủ project chấp nhận chạy `backlog` là prerequisite.
  - `docs/runner-agent-done.md`: thêm `defer` vào danh sách decision và yêu cầu phiên bản runner.
  - `docs/ai-scheduled-task-capabilities.md`: đoạn về đẩy prerequisite và rerun.
  - `docs/agent-prompts/plan-issue-creator.dependencies.md` và `docs/agent-prompts/implement.prerequisites.md` (mới, EN, đoạn dán được): plan-issue-creator — tạo issue theo wave, giữ id trả về, `issues_save` với `dependsOn` id LoopForge, `autoDispatch` chỉ khi plan yêu cầu chạy ngay, status theo Checklist; implement — trước khi sửa code kiểm prerequisite trong mô tả/`dependsOn` có trên base branch chưa, thiếu thì `defer` với `waitFor`, không hỏi người.
- **Files**: `docs/api/openapi.yaml`, `docs/issue-dependencies.md`, `docs/issue-dependencies.vi.md`, `docs/runner-agent-done.md`, `docs/ai-scheduled-task-capabilities.md`, `docs/agent-prompts/plan-issue-creator.dependencies.md` (mới), `docs/agent-prompts/implement.prerequisites.md` (mới).
- **Deps**: D2, D3, D5
- **Size**: S
- **Lane**: content / contract
- **Architecture fit**: openapi là spec server phục vụ; prompt mẫu versioned trong repo.
- **Ngoài phạm vi**: áp prompt lên nền tảng (D8).

### D8 — Áp prompt mẫu lên agent nền tảng
- Trạng thái: backlog — cần thao tác thủ công ngoài repo (cấu hình agent plan-issue-creator / implement của LOOP `analysis-plan` và LOOP giao hàng trên nền tảng)
- **Goal**: Agent thật tạo issue có `dependsOn` và dùng `defer`.
- **Acceptance Criteria**: prompt của agent tạo issue và agent `implement` (các LOOP mà project bitgert và LoopForge-fork dùng) chứa đoạn của D7; chạy thử một plan 2 hạng mục có dependency ⇒ issue thứ hai có `dependsOn` = id issue thứ nhất; runner của project ≥ `RunnerVersionGateDefer`.
- **Files**: — (cấu hình nền tảng)
- **Deps**: D7
- **Size**: S
- **Lane**: infra / ops
- **Architecture fit**: không sửa code; instruction gate (D2) đã là lớp bảo vệ chính kể cả khi bước này chậm.
- **Ngoài phạm vi**: sửa skill/agent của project khác.

### D9 — Backfill `dependsOn` cho issue cũ + dọn run treo
- Trạng thái: backlog — cần owner quyết: sửa dữ liệu thật của project bitgert; chỉ chạy khi owner duyệt danh sách đề xuất
- **Goal**: Issue cũ chỉ ghi dependency bằng chữ được điền `dependsOn`; run D22 đang treo được xử lý.
- **Acceptance Criteria**:
  - Bước 1 (chỉ đọc): agent/người đọc mô tả các issue chưa xong của project (dòng `Deps:`, "phụ thuộc Dk", "#n"), map `Dk`/`#n` → id LoopForge qua plan `docs/plans/*` của project, xuất bảng đề xuất `issue → dependsOn` (gồm bitgert D9, D20, D23–D26, D40 …) kèm trích dẫn câu gốc; không ghi gì.
  - Bước 2 (sau khi owner duyệt bảng): `issues_save` từng issue với `dependsOn`; lỗi 400 (vòng/khác project) ⇒ dừng mục đó, báo lại.
  - Run `run-1796897424421897476` (D22, `waiting_approval`): owner chọn từ chối/huỷ rồi để D22 chạy lại bằng job (sau D3–D4: nếu cần, rerun tay một lần); ghi operation.
- **Files**: — (dữ liệu nền tảng; không sửa code)
- **Deps**: — (dùng `dependsOn` đã có trên `main`)
- **Size**: S
- **Lane**: ops
- **Architecture fit**: chỉ dùng API/MCP công khai; không thêm parser "Deps:" vào server (heuristic chữ không thành luật).
- **Ngoài phạm vi**: tự động backfill định kỳ.

## Rủi ro & nợ kỹ thuật
- Phụ thuộc #10-D2 chưa merge: nếu bị bỏ, D5/D6 phải tự thêm blocker `kind=dependency` (shape đã chốt ở #10 Quyết định 4) — ghi trong issue D5.
- `MaxIssueDeferrals` cứng = 3; frontier O(n) mỗi lần thực thi.
- Runner cũ không có `defer` ⇒ agent vẫn chỉ có `human` cho tới khi nâng runner (D8 kiểm).
- `promotePrerequisites` chạy issue `backlog` — đổi ý nghĩa `backlog` cho job bật cờ; giảm bằng opt-in + operation.
- Run hoãn kết thúc `cancelled` (+ `deferral`): công cụ ngoài chỉ đọc `run.status` sẽ thấy "cancelled"; tài liệu (D7) nói rõ.
- Nợ chung: thông điệp lỗi server chỉ zh/en.

## Liên quan (plan/proposal/PR trước)
- `2026-12-09-issue-dependencies-finish` (#10) — **active**. Dùng lại: luật `UnmetIssuePrerequisites`, `IssuePrerequisite`, blocker `kind=dependency` + `dependencyWaitingTotal` + `mergeBlockers` theo key (D2, branch `feature/requirement-12-20261209-2353` @ `314d21e`, chưa merge), view `unmetPrerequisites` (D1, PR #14), UI đọc trạng thái chờ từ server (D3 phần issue, `0c17dc76`), tài liệu + quy ước tạo issue (D4, PR #18), gỡ code chết (D5, PR #17). Thay **Quyết định 7** (thứ tự dispatch) bằng Quyết định 9 ở đây; phần UI lịch còn thiếu của #10-D3 gộp vào D6.
- `2026-12-08-issue-dependencies` (superseded) — không dùng lại thêm.
- `docs/issue-dependencies*.md` — quy ước plan-issue-creator đã có, D7 bổ sung.
- Upstream `7dc29d5` (#1932): `dependsOn`/`parentId`/`autoDispatch`, `dispatchReadyDependents`.
