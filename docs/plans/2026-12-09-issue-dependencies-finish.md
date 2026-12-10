---
id: 2026-12-09-issue-dependencies-finish
title: "Hoàn thành dependency giữa các issue trên thiết kế upstream (dependsOn / UnmetIssuePrerequisites)"
status: active
parent_issue: issue-1796832896373653459
plan_run: run-1796833798794001280
supersedes: 2026-12-08-issue-dependencies
---
# Hoàn thành dependency giữa các issue trên thiết kế upstream (dependsOn / UnmetIssuePrerequisites)

> Phân tích dựa trên code `origin/main@32fda14` (2026-12-09). Mọi điểm dưới đây đã đọc lại trên code, không chép từ yêu cầu.

## Bối cảnh & phân tích

### Chuyện gì đã xảy ra với plan cũ
- Plan `2026-12-08-issue-dependencies` chọn field `dependsOnIssueIds` và luật "đã thỏa = delivery MR đã vào default branch". D1 của plan đó (module domain `EvaluateIssueDependencies`, `DependencyStatus`, …) đã merge qua fork PR #8 (`b153af3`).
- Sau đó upstream Tencent commit `7dc29d5` (#1932, "需求拆解与依赖编排", vào fork qua PR #11 / sync #34–#35) làm tính năng theo thiết kế riêng và đã chạy trên `main`:
  - `domain.Issue.DependsOn []string` (json `dependsOn`), `ParentID` (`parentId`), `AutoDispatch` (`autoDispatch`) — `internal/domain/issue.go:68-73`.
  - Luật: `domain.UnmetIssuePrerequisites(issue, projectIssues) []IssuePrerequisite` (`internal/domain/issue_dependency.go:43`). "Đã xong" = `Completed()` (done/closed). Dependency bị cancelled **vẫn chặn**; dependency bị xoá **không chặn**; issue cha chờ mọi issue con chưa xong (con bị cancelled không chặn). Kết quả có `relation` = `dependency` | `child`.
  - Validate: `domain.ValidateIssueRelations` (tự trỏ, không tồn tại/khác project, cha lặp, vòng chờ qua cả dependsOn và cha–con, tối đa `MaxIssueDependencies = 50`). Gọi ở `internal/httpapi/issues.go:321` (POST) và `:419` (PUT), lỗi → 400.
  - `null` giữ giá trị cũ: `applyIssueRelationEdit` (`internal/httpapi/issue_dependencies.go:19`). Sync tracker giữ field (`internal/repo/issues.go:260`). Đổi dependency ghi lịch sử (`internal/httpapi/issues.go:717`).
  - Wrapper repo: `IssuesRepo.UnmetIssuePrerequisites(issue)` (`internal/repo/issue_dependencies.go:74`).
  - Chặn dispatch tay: `internal/httpapi/dispatch.go:65` dùng `IssuePrerequisitesBlockedReason`.
  - Tự chạy: `dispatchReadyDependents` quét 30 giây/lần, chỉ với `autoDispatch` (`internal/httpapi/issue_dependencies.go:44-111`).
  - Tác vụ định kỳ: `eligibleIssues` bỏ qua issue còn prerequisite (`internal/schedule/service.go:557`).
  - UI: drawer hiện cha/con/dependency + lý do chờ (`web/app/issue-drawer.js:788`), danh sách có trạng thái "Waiting for prerequisites" (`web/app/issue-model.js:733`). Cả hai **tự tính ở client** bằng `issueUnmetPrerequisites` (`web/app/issue-model.js:481`) — chép lại luật domain sang JS.
  - Tài liệu tiếng Trung: `docs/api/collaboration.md:88,125-127`.

### Phần còn thiếu (đã kiểm trên `origin/main@32fda14`)
1. **API không trả trạng thái chờ.** `issueDeletionView` (`internal/httpapi/issue_deletion_view.go`) — view dùng cho list (`issues.go:191,230`), detail (`issue_routes.go:18`) và response ghi (`writeIssueView`) — chỉ có các trường xoá/đóng. Không có trường nào nói issue đang chờ issue nào. MCP `issues_save` (`internal/application/operations.go:43`) chỉ mô tả "Create or update an issue or requirement", không nêu `parentId`/`dependsOn`/`autoDispatch` hay luật.
2. **Tác vụ định kỳ không ghi lý do.** `eligibleIssues` chỉ `continue`. `domain.ScheduleJobBlocker` (`internal/domain/sync.go:48`) chỉ có dạng baseline (khoá theo `RepositoryID`); `mergeBlockers` (`service.go:607`) khoá theo repo; nhánh `success` (`service.go:447-449`) đặt `Blockers = nil`. `ScheduleJobExecution` (`internal/domain/schedule_execution.go:16`) không có blocker.
3. **UI.** `web/app/sync-schedule.js:738-739` chỉ hiện blocker khi `lastStatus === 'waiting'`, chỉ render dạng baseline. Bản dịch tiếng Việt: kiểm 26 chuỗi `lfT(...)` liên quan dependency/拆解 trong `web/app/*.js` → **18 đã có** trong `web/i18n-vi.js`, thiếu 3 chuỗi dependency: `前置需求未完成：`, `子需求未完成：`, `等待前置需求` (ngoài ra 5 chuỗi khác chứa chữ "依赖" nhưng là dependency runtime/phát hành, không thuộc tính năng này). Khi thiếu, `lfT` ở chế độ vi rơi về **tiếng Anh** (`web/i18n.js:46-48`). ⇒ Giả định "vi gần như chưa có" trong yêu cầu **không đúng**; phạm vi i18n nhỏ hơn: 3 chuỗi cũ + mọi chuỗi mới của plan này.
4. **Tài liệu.** `docs/api/openapi.yaml` schema `Issue` (dòng ~6256) không có `parentId`/`dependsOn`/`autoDispatch` (chỉ webhook channel có `autoDispatch`); không có schema blocker của schedule. File này được embed và phục vụ ở `GET /api/openapi.yaml` (`docs/api/embed.go`, `internal/httpapi/server.go:432`) ⇒ API spec của server cũng thiếu. Không có tài liệu EN/VI; không có hướng dẫn cho `plan-issue-creator`.
5. **Code chết của D1 (PR #8).** Trong `internal/domain/issue_dependency.go`: `DependencyStatus`, các hằng `DependencyState*`/`DependencySatisfiedBy*`, `EvaluateIssueDependencies`, `evaluateOneDependency`, `lookupDependency`, `dependencyReaches`, `DependenciesSatisfied` (dòng ~230-386) chỉ được gọi trong `issue_dependency_test.go` (`TestEvaluateIssueDependencies*`, `TestDependenciesSatisfied`). Không chỗ nào khác gọi. Bộ luật này khác luật upstream (đòi MR vào default branch) ⇒ đang có **hai bộ luật song song**.

### Người dùng / mục tiêu
- **Người vận hành**: nhìn bảng tác vụ định kỳ biết issue nào đang chờ issue nào, không phải mở từng issue.
- **Client API/MCP (LOOP `plan-issue-creator`, script ngoài)**: đọc được trạng thái chờ từ server, biết cách ghi `dependsOn` đúng luật.
- **Người dùng UI tiếng Việt**: mọi chuỗi dependency hiện tiếng Việt.
- **Người bảo trì**: một bộ luật duy nhất.
- Thành công khi: list/detail có trường chờ; job có blocker dependency mà vẫn `success`; UI không còn tự tính luật; openapi có đủ trường; không còn hàm D1 chết.

### Phạm vi
- Trong: 5 ý trên.
- Ngoài: đổi luật "đã xong" sang "MR đã vào default branch" (giữ `Completed()` của upstream — xem Quyết định 1); sắp xếp topo khi dispatch; dependency khác project; đồng bộ dependency lên TAPD/Gongfeng; dịch thông điệp lỗi server sang tiếng Việt (`locale.Language.Text` chỉ có zh/en — nợ chung của cả server, không riêng tính năng này); sửa skill trên nền tảng (ngoài repo).

### Domain model (theo upstream, không đổi)
```
Issue (project P)
  parentId: IssueID?          // cùng P; cha chờ mọi con chưa xong (con cancelled không chặn)
  dependsOn: [IssueID]        // cùng P, ≤ 50, không tự trỏ, không vòng chờ
  autoDispatch: bool          // tự chạy LOOP khi hết prerequisite
IssuePrerequisite (tính toán, không lưu)   // domain.IssuePrerequisite
  id, number, title, status, relation: dependency | child
```

## Quyết định (2026-12-09, Planner; chờ owner duyệt qua PR plan)
1. **Theo thiết kế upstream, bỏ thiết kế D2–D5 cũ.** Field `dependsOn` (không thêm `dependsOnIssueIds`), luật duy nhất `UnmetIssuePrerequisites`, shape duy nhất `IssuePrerequisite`. Loại phương án "giữ luật MR-merged của D1 cho scheduler": hai bộ luật cho cùng một câu hỏi sẽ cho kết quả khác nhau giữa UI/dispatch tay/tự chạy và tác vụ định kỳ.
2. **Gỡ code D1, không dùng lại** (ý 5). Ý 1 và 2 chỉ cần `IssuePrerequisite`. Nếu sau này muốn siết "đã xong" theo MR, sửa **bên trong** `UnmetIssuePrerequisites` (một chỗ) chứ không dựng lại module song song.
3. **Trường API**: `unmetPrerequisites: IssuePrerequisite[]` (readOnly, omitempty) trên view issue (list, detail, response ghi). Trường chứa cả `relation=dependency` và `relation=child` vì đó đúng là điều kiện chặn. Không thêm trường câu lý do dạng text: server chỉ dịch zh/en; UI dựng câu từ dữ liệu có cấu trúc để có tiếng Việt.
4. **Blocker tác vụ định kỳ**: mở rộng `ScheduleJobBlocker` bằng `kind` (`""`/`baseline` = như cũ, `dependency` = mới), `issueId`, `issueNumber`, `issueTitle`, `prerequisites []IssuePrerequisite`. Loại phương án "struct blocker riêng": UI và `mergeBlockers` phải xử lý hai danh sách. Bản ghi cũ không có `kind` = baseline ⇒ tương thích ngược, không migration (payload JSON).
5. **Trạng thái job**: chờ dependency là bình thường. Chỉ có blocker dependency ⇒ `LastStatus = success`, `LastError` rỗng, `Blockers` vẫn giữ blocker dependency. Có blocker baseline ⇒ `waiting` như cũ; `joinBlockReasons` chỉ gộp lý do baseline.
6. **Giới hạn**: tối đa 50 blocker dependency mỗi lần chạy (theo số issue tăng dần) để payload job không phình; ghi tổng thật vào `dependencyWaitingTotal` của job và lần chạy để UI hiện "và N issue khác".
7. **Thứ tự dispatch không đổi** (vẫn theo `matchingIssues`).

## Architecture note

### Target shape
```
web/app (UI-only: render dữ liệu từ API, không tự tính luật)
   │  REST JSON — contract: docs/api/openapi.yaml (embed → GET /api/openapi.yaml)
internal/httpapi        view issue: + unmetPrerequisites (thin, map lỗi 400 đã có)
internal/application    mô tả MCP issues_save (proxy PUT /api/issues)
internal/schedule       eligibleIssues → trả thêm blocker dependency; mergeBlockers theo kind
   │
internal/repo           IssuesRepo.UnmetIssuePrerequisites / ProjectIssues (đã có)
   │
internal/domain         UnmetIssuePrerequisites, ValidateIssueRelations, IssuePrerequisite (luật DUY NHẤT)
                        ScheduleJobBlocker{kind,...}, ScheduleJobExecution.blockers
```
- Backend Go hiện có là service; `web/app` thuần JS gọi API. Không thêm business vào UI.
- Một luật, một shape: `IssuePrerequisite` dùng chung cho view issue, blocker job, lần chạy, UI.

### API contract (ổn định sau plan này)
- `Issue` (đọc/ghi): `parentId: string`, `dependsOn: string[]` (≤ 50, cùng project), `autoDispatch: boolean`. Ghi: không gửi/`null` = giữ; `[]`/`""` = xoá. Sai luật ⇒ 400 `{"error": "..."}`.
- `Issue` (chỉ đọc, list/detail/response ghi): `unmetPrerequisites: [{id, number, title, status, relation}]`, omit khi rỗng.
- `ScheduleJobBlocker`: thêm `kind` (`baseline` mặc định khi rỗng | `dependency`), `issueId`, `issueNumber`, `issueTitle`, `prerequisites: IssuePrerequisite[]`.
- `ScheduleJob.dependencyWaitingTotal`, `ScheduleJobExecution.blockers`, `ScheduleJobExecution.dependencyWaitingTotal` (omitempty).

### Evolution
- Ổn định: tên `dependsOn`/`parentId`/`autoDispatch`/`unmetPrerequisites`, shape `IssuePrerequisite`, `kind` của blocker.
- Có thể đổi ở v2: luật "đã xong" (sửa trong `UnmetIssuePrerequisites`), sắp xếp topo, bảng cạnh nếu project rất lớn, thêm `kind` blocker khác.
- Không được tự đóng đường: không để UI/skill tự quyết "đã xong"; không thêm struct blocker song song; không đưa câu lý do đã dịch vào contract thay cho dữ liệu.

### Reuse
- `domain.UnmetIssuePrerequisites`, `IssuesRepo.ProjectIssues`, `domain.IssuePrerequisite` — dùng lại nguyên, không viết hàm mới cùng ý.
- Mẫu view tính toán `issueDeletionView`; khối blocker + `mergeBlockers` của schedule (mở rộng bằng `kind`).
- UI: khung `schedule-blocker-card`, `issuePrerequisiteLabel`, link mở issue có sẵn trong drawer.

### Clean-code bar
- View list tính prerequisite theo **một lần nhóm issue theo project** cho cả trang, không gọi `ProjectIssues` cho từng issue (tránh O(n²)).
- `executeJob` chỉ thêm việc nhận blocker dependency từ `eligibleIssues` (hoặc helper `dependencyBlockers`) và quyết định status; không nhồi logic vào vòng dispatch.
- Không đổi hành vi khi không có dependency/cha–con (test hồi quy bắt buộc ở D1, D2).
- UI chỉ render `unmetPrerequisites`/blocker từ API.

### Debt policy
- Cho phép: cap 50 blocker dependency/lần chạy. Trả nợ nếu người vận hành cần xem đủ → endpoint riêng có phân trang.
- Cho phép: thông điệp lỗi 400 của server chỉ zh/en. Trả nợ khi làm i18n vi phía server cho toàn bộ `locale`.
- Không cho phép: luật dependency thứ hai ở bất kỳ lớp nào; UI tự tính luật sau D3.

### Rủi ro → giảm thiểu
| Rủi ro | Giảm thiểu |
|---|---|
| Đổi `mergeBlockers` làm hỏng `Since`/hiển thị blocker baseline | Khoá `kind+repo` / `kind+issue`; test baseline cũ không đổi (D2). |
| Payload job phình khi nhiều issue chờ | Cap 50 + `dependencyWaitingTotal` (D2). |
| List chậm vì tính prerequisite từng issue | Nhóm theo project một lần mỗi request; test với nhiều issue (D1). |
| UI cũ đọc `blockers` khi `success` và render sai | D3 lọc theo `kind`; D2 merge trước nhưng UI cũ chỉ render khi `waiting` nên không vỡ. |
| Gỡ code D1 làm vỡ test | D5 xoá test D1 cùng lúc; giữ test của luật upstream. |

## Hạng mục

Wave (không hai hạng mục cùng file trong một wave):
- **Wave 1**: D1 ∥ D2 ∥ D5 — file rời nhau (httpapi/application · schedule/domain sync+execution · domain issue_dependency).
- **Wave 2**: D3 ∥ D4 — file rời nhau (D3: `web/app/*` gồm cả `issues.js`, `web/i18n-*.js`, `web/*_test.*` · D4: `docs/**`). Cả hai cần contract của D1, D2. Không hạng mục nào khác sửa `web/`, nên D3 sở hữu trọn vẹn mọi chỗ gọi luật dependency phía client.

### D1 — API: trường `unmetPrerequisites` + mô tả MCP `issues_save`
- **Goal**: Client đọc được issue đang chờ issue nào từ server; MCP mô tả đủ cách ghi quan hệ.
- **Acceptance Criteria**:
  - `issueDeletionView` có `UnmetPrerequisites []domain.IssuePrerequisite` json `unmetPrerequisites,omitempty`, tính bằng `domain.UnmetIssuePrerequisites` cho list (`GET /api/issues`, cả nhánh phân trang), detail (`GET /api/issues/{id}`) và response của `POST/PUT /api/issues`.
  - List nhóm issue theo `projectId` và lấy `ProjectIssues` **một lần mỗi project** mỗi request.
  - Mô tả MCP `issues_save` nêu `parentId`, `dependsOn`, `autoDispatch`; luật: cùng project, không tự trỏ, không vòng chờ, tối đa 50; `null`/không gửi = giữ, `[]` = xoá; dùng **id LoopForge**, không dùng số `#n`.
  - Test HTTP: B `dependsOn` A chưa xong ⇒ B có `unmetPrerequisites=[{id:A, relation:"dependency"}]`; A done ⇒ rỗng/omit; A cancelled ⇒ vẫn có; A bị xoá ⇒ không có; cha có con chưa xong ⇒ `relation:"child"`; issue không quan hệ ⇒ response không có key `unmetPrerequisites` (hồi quy).
- **Files**: `internal/httpapi/issue_deletion_view.go`, `internal/httpapi/issues.go` (chỉ nếu cần truyền project map vào chỗ gọi view), `internal/httpapi/issue_unmet_prerequisites_test.go` (mới), `internal/application/operations.go`.
- **Deps**: —
- **Size**: S
- **Lane**: backend / contract
- **Architecture fit**: view tính toán mỏng theo mẫu `issueDeletionView`, gọi luật domain duy nhất; không lưu thêm dữ liệu.
- **Ngoài phạm vi**: UI, openapi (D4), thông điệp lỗi tiếng Việt.

### D2 — Tác vụ định kỳ: ghi blocker dependency vào job và lần chạy
- **Goal**: Issue bị bỏ qua vì prerequisite được ghi lại (issue → các issue đang chặn) mà không làm job thành `waiting`/`failed`.
- **Acceptance Criteria**:
  - `ScheduleJobBlocker` thêm `Kind` (`kind,omitempty`; hằng `ScheduleBlockerBaseline=""|"baseline"`, `ScheduleBlockerDependency="dependency"`), `IssueID`, `IssueNumber`, `IssueTitle`, `Prerequisites []IssuePrerequisite`.
  - `eligibleIssues` (hoặc helper `dependencyBlockers`) trả về blocker dependency cho issue bị bỏ qua vì `UnmetIssuePrerequisites` không rỗng, chỉ với issue đã qua các điều kiện khác (workflow, chưa có task, chưa đóng…). Issue bị chặn không vào `guard`, không tính `DispatchLimit`.
  - `mergeBlockers` khoá theo `kind` + repo (baseline) / `kind` + issue (dependency), giữ `Since`; blocker baseline cũ (kind rỗng) merge và sắp xếp như trước.
  - Chỉ có blocker dependency ⇒ `LastStatus=success`, `LastError=""`, `Blockers` = blocker dependency. Có baseline ⇒ `waiting`, `LastError` chỉ từ baseline. Không có gì ⇒ `Blockers=nil` như cũ.
  - Tối đa 50 blocker dependency (theo `IssueNumber` tăng dần); `ScheduleJob.DependencyWaitingTotal` và `ScheduleJobExecution.DependencyWaitingTotal` ghi tổng thật; `ScheduleJobExecution.Blockers` lưu blocker của lần chạy.
  - Các nhánh `failed` giữ hành vi hiện tại.
  - Test: (a) B chờ A ⇒ B không dispatch, blocker nêu A, job `success`; (b) A done ⇒ lần sau dispatch B, blocker biến mất; (c) A cancelled ⇒ vẫn blocker; (d) cha chờ con ⇒ blocker `relation=child`; (e) baseline + dependency cùng lúc ⇒ `waiting`, `LastError` không chứa lý do dependency; (f) limit=1, issue đầu bị chặn ⇒ issue thứ hai được dispatch; (g) 60 issue chờ ⇒ 50 blocker, total=60; (h) job không có dependency ⇒ trạng thái/blocker như trước (hồi quy).
- **Files**: `internal/schedule/service.go`, `internal/schedule/dependency_blockers_test.go` (mới), `internal/domain/sync.go`, `internal/domain/schedule_execution.go`.
- **Deps**: — (không chung file với D1, D5)
- **Size**: M
- **Lane**: backend
- **Architecture fit**: mở rộng blocker bằng `kind`, tái dùng `IssuePrerequisite`; scheduler chỉ tiêu thụ luật domain qua repo.
- **Ngoài phạm vi**: sắp xếp topo, UI, openapi.

### D5 — Gỡ code chết của D1 (PR #8)
- **Goal**: Chỉ còn một bộ luật dependency (upstream).
- **Acceptance Criteria**:
  - Xoá khỏi `internal/domain/issue_dependency.go`: `DependencyStatus`, `DependencyState*`, `DependencySatisfiedBy*`, `EvaluateIssueDependencies`, `evaluateOneDependency`, `lookupDependency`, `dependencyReaches`, `DependenciesSatisfied`.
  - Xoá các test tương ứng trong `internal/domain/issue_dependency_test.go` (`TestEvaluateIssueDependencies*`, `TestDependenciesSatisfied`); giữ nguyên test của `UnmetIssuePrerequisites`/`ValidateIssueRelations`.
  - `grep -rn "EvaluateIssueDependencies\|DependenciesSatisfied\|DependencyState" internal web` không còn kết quả; `go build ./... && go test ./internal/domain/...` xanh.
  - Không đổi hành vi nào (chỉ xoá).
- **Files**: `internal/domain/issue_dependency.go`, `internal/domain/issue_dependency_test.go`.
- **Deps**: —
- **Size**: S
- **Lane**: shared-foundation (dọn nợ)
- **Architecture fit**: giữ "một luật, một shape"; Quyết định 2.
- **Ngoài phạm vi**: đổi luật upstream.

### D3 — UI: mục "Đang chờ dependency" + dùng trường server + bản dịch tiếng Việt
- **Goal**: Bảng tác vụ định kỳ hiện issue nào đang chờ issue nào; drawer/danh sách đọc trạng thái chờ từ server; mọi chuỗi dependency có tiếng Việt.
- **Acceptance Criteria**:
  - `sync-schedule.js`: render blocker baseline (kind rỗng/`baseline`) như cũ, chỉ khi `waiting`; thêm mục "Đang chờ dependency" cho blocker `kind=dependency`, hiện cả khi `lastStatus=success`: mỗi dòng `#n tiêu đề` → danh sách prerequisite (số, tiêu đề, trạng thái, phân biệt dependency/con), mở được issue; có "và N issue khác" khi `dependencyWaitingTotal > blockers dependency`.
  - Lịch sử lần chạy (`schedule-executions.js`) hiện blocker dependency của lần đó (nếu có).
  - `issue-model.js`/`issue-drawer.js`: lý do chờ và trạng thái "Waiting for prerequisites" lấy từ `issue.unmetPrerequisites`; bỏ hàm tự tính `issueUnmetPrerequisites` (giữ phần hiển thị danh sách cha/con/dependency vì đó là dữ liệu, không phải luật).
  - Mọi chỗ gọi `issueUnmetPrerequisites` / `issuePrerequisiteBlockReason` phải chuyển sang dữ liệu server **trong cùng PR** (kiểm bằng `grep -rn issueUnmetPrerequisites web/` = 0 kết quả):
    - `web/app/issues.js:546` `issueRelationChips` (chip "Prerequisites x/y" ở danh sách): đếm unmet từ `issue.unmetPrerequisites` lọc `relation=dependency`; tooltip vẫn dùng `issuePrerequisiteBlockReason`.
    - `web/app/issues.js:802,813` (modal sửa issue: dòng "đang chờ" và ẩn nút "启动 LOOP") và `web/app/issue-drawer.js:802,1070` gọi `issuePrerequisiteBlockReason`; hàm này giữ tên/chữ ký, chỉ đổi nguồn sang `issue.unmetPrerequisites` (issue thiếu trường → coi như không chờ).
    - Modal sửa issue dùng `v=issue||{…}` (`issues.js:779`): `issue` phải là object lấy từ list/detail của server (đã có `unmetPrerequisites` sau D1), không phải bản sao rút gọn; nếu modal dựng lại object thì phải chép trường này. Test: mở modal cho issue đang chờ → nút "启动 LOOP" ẩn và có dòng "暂不能启动 LOOP".
  - Test danh sách hiện có `web/issues_list_harness_test.go` (render `issueRelationChips`) vẫn xanh; thêm case chip tính từ `unmetPrerequisites`.
  - `web/i18n-vi.js` có: `前置需求未完成：`, `子需求未完成：`, `等待前置需求` và mọi chuỗi mới của D3. Chuỗi mới dùng `lfT(zh,en)` như code hiện có.
  - Test JS (+ harness Go theo mẫu `web/*_test.go`): render mục dependency khi `success`; baseline giữ nguyên markup; issue có/không có `unmetPrerequisites`; kiểm có key vi cho các chuỗi trên.
- **Files**: `web/app/sync-schedule.js`, `web/app/schedule-executions.js`, `web/app/issue-model.js`, `web/app/issue-drawer.js`, `web/app/issues.js` (chip danh sách `issueRelationChips` + modal sửa issue), `web/issues_list_harness_test.go`, `web/i18n-vi.js`, `web/i18n-en.js` (chỉ nếu cần), `web/sync.css`, `web/schedule_dependency_blockers_test.js` + `web/schedule_dependency_blockers_test.go` (mới).
- **Deps**: D1, D2
- **Size**: M
- **Lane**: ui
- **Architecture fit**: UI-only, dùng lại card blocker và label prerequisite; contract từ D1/D2.
- **Ngoài phạm vi**: dịch lỗi 400 của server; đồ thị trực quan.

### D4 — Tài liệu: openapi + EN/VI + hướng dẫn `plan-issue-creator`
- **Goal**: Contract đầy đủ trong spec phục vụ bởi server, có tài liệu EN/VI và hướng dẫn cho LOOP tạo issue có dependency.
- **Acceptance Criteria**:
  - `docs/api/openapi.yaml`: schema `Issue` thêm `parentId`, `dependsOn` (maxItems 50), `autoDispatch`, `unmetPrerequisites` (readOnly) + schema `IssuePrerequisite`; schema blocker của `ScheduleJob` có `kind`, `issueId`, `issueNumber`, `issueTitle`, `prerequisites`; `dependencyWaitingTotal`; `ScheduleJobExecution.blockers`. `go test ./docs/api/...` xanh.
  - `docs/issue-dependencies.md` (EN) và `docs/issue-dependencies.vi.md` (VI): khái niệm cha/con/dependsOn/autoDispatch, "đã xong" = done/closed, cancelled chặn / bị xoá không chặn, tác vụ định kỳ bỏ qua và ghi blocker (job vẫn `success`), ví dụ request/response.
  - Hướng dẫn `plan-issue-creator` (trong cả hai file): tạo issue theo thứ tự wave (dependency trước), lưu id LoopForge trả về, rồi `issues_save` với `dependsOn` = id LoopForge (không phải `#n` hay `Dn`); vẫn giữ dòng `Deps:` trong mô tả cho người đọc; dùng `parentId` = issue yêu cầu gốc nếu muốn issue cha chờ con; không tự đánh dấu dependency là xong; xử lý 400.
  - `docs/api/collaboration.md` thêm một dòng trỏ tới `unmetPrerequisites` và blocker dependency; `docs/ai-scheduled-task-capabilities.md` thêm đoạn về blocker dependency.
- **Files**: `docs/api/openapi.yaml`, `docs/api/collaboration.md`, `docs/ai-scheduled-task-capabilities.md`, `docs/issue-dependencies.md` (mới), `docs/issue-dependencies.vi.md` (mới).
- **Deps**: D1, D2 (tên trường chốt trong code)
- **Size**: S
- **Lane**: content / contract
- **Architecture fit**: contract cho client ngoài; openapi là spec duy nhất server phục vụ.
- **Ngoài phạm vi**: sửa skill trên nền tảng (người vận hành dán hướng dẫn sau khi merge).

## Cập nhật tiến độ (2026-12-10)
- Đã merge: D1 (PR #14, `a5fea825`), D3 phần issue/danh sách/drawer (`0c17dc76`), D4 (PR #18, `bb34819d`), D5 (PR #17, `2baa0201`).
- Chưa merge: D2 (branch `feature/requirement-12-20261209-2353`, `314d21e`). Phần UI bảng tác vụ định kỳ của D3 (mục "Đang chờ dependency") chưa làm — chuyển sang D6 của `2026-12-10-schedule-prerequisite-promotion-rerun`.
- Quyết định 7 ("thứ tự dispatch không đổi") được thay bởi Quyết định 9 của `2026-12-10-schedule-prerequisite-promotion-rerun` (đẩy prerequisite, opt-in theo job).

## Rủi ro & nợ kỹ thuật
- Luật "đã xong" = done/closed, không kiểm MR vào default branch — chấp nhận theo upstream; nếu cần siết thì sửa một chỗ trong `UnmetIssuePrerequisites`.
- Thông điệp lỗi server chỉ zh/en (vi thấy tiếng Trung) — nợ chung của `internal/locale`.
- Cap 50 blocker dependency/lần chạy.
- Quét issue cùng project O(n) mỗi lần chạy job/list — chấp nhận như upstream.

## Liên quan (plan/proposal/PR trước)
- Thay thế `docs/plans/2026-12-08-issue-dependencies.md` (status superseded). Dùng lại: phân tích về lưu payload JSON (không migration), mẫu `null=giữ/[]=xoá`, ý tưởng blocker có `kind` và job `success` khi chỉ chờ dependency (Quyết định 6 cũ). Bỏ: field `dependsOnIssueIds`, luật MR-merged, `DependencyStatus`.
- Fork PR #8 (`b153af3`, D1 cũ) — code được gỡ ở D5.
- Upstream `7dc29d5` (#1932), vào fork qua PR #11 và sync `puma2k/LoopForge#34`–`#35`.
- `docs/plans/2026-12-08-runner-agent-done-finish.md`, `docs/plans/2026-12-08-sync-fork-upstream-pr.md`: không phụ thuộc.
