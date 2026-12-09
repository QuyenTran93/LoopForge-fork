---
id: 2026-12-08-issue-dependencies
title: "Dependency giữa các issue để tác vụ định kỳ chọn đúng yêu cầu xử lý"
status: superseded
parent_issue: issue-1796316522328876151 (#2)
plan_run: run-1796724723413055981
supersedes:
---
# Dependency giữa các issue để tác vụ định kỳ chọn đúng yêu cầu xử lý

> Phân tích dựa trên code `origin/main@ce2f3f4` (2026-12-08). Yêu cầu này chỉ tạo requirement + plan, **chưa dispatch**.

> **Superseded** bởi [`2026-12-09-issue-dependencies-finish`](2026-12-09-issue-dependencies-finish.md).

## Cập nhật 2026-12-09
- **D1 đã merge** qua fork PR #8 (`b153af3`), nhưng sau đó không chỗ nào gọi: luật và shape `DependencyStatus` của D1 bị thay bởi thiết kế upstream. Code D1 sẽ được gỡ (D5 của plan mới).
- **D2–D4 phần lớn do upstream Tencent `7dc29d5` (#1932, "需求拆解与依赖编排") làm**, vào fork qua PR #11 và sync `puma2k/LoopForge#34`–`#35`, theo thiết kế riêng: field `dependsOn` (không phải `dependsOnIssueIds`) kèm `parentId` và `autoDispatch`; luật `UnmetIssuePrerequisites` ("đã xong" = done/closed; cancelled vẫn chặn; bị xoá thì không chặn); validate `ValidateIssueRelations` trả 400; `null` giữ giá trị cũ; sync tracker giữ field; đổi dependency ghi lịch sử; tác vụ định kỳ bỏ qua issue chưa đủ điều kiện; drawer/danh sách hiện lý do chờ (tính ở client); tài liệu tiếng Trung `docs/api/collaboration.md`.
- **Phần còn thiếu chuyển sang plan mới**: trường `unmetPrerequisites` trong API + mô tả MCP; blocker dependency của tác vụ định kỳ (job vẫn `success`); UI bảng tác vụ định kỳ + bản dịch tiếng Việt còn thiếu; openapi + tài liệu EN/VI + hướng dẫn `plan-issue-creator`; gỡ code chết của D1. D5 cũ (tài liệu) gộp vào D4 của plan mới.
- Các quyết định dưới đây về `dependsOnIssueIds`, luật MR-merged và `DependencyStatus` **không còn hiệu lực**; giữ lại để tra cứu.

## Bối cảnh & phân tích

### Mục tiêu / người dùng
- **Người vận hành LoopForge**: để tác vụ định kỳ (trigger job) tự giao deliverable theo đúng thứ tự, không phải canh tay.
- **LOOP analysis-plan / plan-issue-creator**: ghi dependency giữa các issue con thành dữ liệu, không chỉ ghi chữ "Deps: D1" trong mô tả.
- **Người xem lịch chạy**: biết vì sao một issue chưa được giao (đang chờ dependency nào).
- Chỉ số thành công: không còn lần dispatch nào cho issue có dependency chưa merge vào default branch; issue cũ (không có dependency) giữ nguyên hành vi.

### Hiện trạng code (đã kiểm lại)
- `domain.Issue` (`internal/domain/issue.go`) không có quan hệ giữa các issue. `DependsOn` hiện có chỉ nằm trên `IssueSOPBinding` / `RequirementLane` (thứ tự bước LOOP trong một requirement).
- **Lưu trữ**: bảng `issues` lưu cả issue trong cột `payload` JSON (`internal/repo/issues.go` `issueValues` → `mustJSON(v)`). Cột riêng chỉ có id/project/number/title/status/kind/source/workflow/assignee/external_id. ⇒ Thêm trường mới vào `domain.Issue` **không cần migration DB**. Đây là điểm khác với giả định ban đầu trong yêu cầu ("cần migration DB").
- **Ghi issue**: `PUT/POST /api/issues` (`internal/httpapi/issues.go`), MCP `issues_save` chỉ là proxy tới route này (`internal/application/operations.go`). Khi sửa, `mergeIssueEdit` giữ giá trị cũ cho trường bị bỏ trống (mẫu `SOPBindings`: `nil` = giữ, `[]` = xoá). Lưu thật qua `IssuesRepo.prepareIssueForSave` dưới `r.mu`.
- **Đồng bộ tracker**: `PutSyncedIssue` ghi đè issue bằng bản tracker và chỉ giữ một số trường local (status, automationState, operations, delivery...). Trường dependency mới **sẽ bị xoá ở lần sync** nếu không thêm vào danh sách giữ lại.
- **Tác vụ định kỳ** (`internal/schedule/service.go` `executeJob`): `matchingIssues` → `eligibleIssues` → `BaselineGuard` (chặn theo repo) → dispatch theo thứ tự tới `DispatchLimit`. Không biết gì về quan hệ issue.
- **Blocker của job**: `domain.ScheduleJobBlocker` (`internal/domain/sync.go`) được thiết kế cho baseline: khoá theo `RepositoryID`; `mergeBlockers` dùng `RepositoryID` làm key để giữ `Since`. `LastStatus = "waiting"` chỉ khi có blocker. UI (`web/app/sync-schedule.js`) chỉ hiện blocker khi `lastStatus === 'waiting'`. `ScheduleJobExecution` (lịch sử từng lần chạy) chỉ có `Runs`, không có blocker.
- **"Đã merge vào default branch" đã có sẵn dưới dạng dữ liệu**:
  - `Issue.DeliveryMRs[]` (một MR/repo) với `State` đã phân loại bởi `domain.ClassifyMRDeliveryState`: `merged` **chỉ khi** MR đã merge **và** target là default branch của repo; merge vào baseline/nhánh khác là `integrated`; target rỗng là `unknown`.
  - `domain.AggregateDeliveryMRState`: issue là `merged` khi **mọi** MR còn sống đều đã vào default branch.
  - Vòng `tracker.StartMRStateSync` (5 phút/lần) làm mới trạng thái MR từ host (GitHub: cờ `merged` + base branch; Gongfeng: thêm kiểm tra commit nguồn của work MR có nằm trong default branch qua `get_commit_refs` → `ApplyDefaultBranchLanding` nâng/hạ `merged`↔`integrated`).
  - Kết luận: không cần bộ chọn tự chạy `git` khi dispatch; nguồn sự thật "đã merge" đã được host xác nhận và lưu trên issue.
- Skill create-issues / plan-issue-creator **không nằm trong repo** (là cấu hình LOOP trên nền tảng). Repo chỉ quyết định hợp đồng API/MCP mà skill đó dùng.

### Phạm vi
- Trong phạm vi: trường dependency trên issue; kiểm tra khi ghi; API/MCP đọc-ghi; bộ chọn của tác vụ định kỳ bỏ qua issue chưa thỏa và ghi lý do; UI sửa/xem dependency và xem lý do chờ; tài liệu API + hướng dẫn cho LOOP tạo issue.
- Ngoài phạm vi: tạo tác vụ định kỳ mới; dispatch/merge; requirement #1 (runner treo); quan hệ "relates/duplicates"; dependency khác project; tự đổi thứ tự sắp xếp dispatch (ngoài việc bỏ qua issue bị chặn); đồng bộ dependency ngược lên TAPD/Gongfeng.

### Domain model
```
Issue (project P)
  dependsOnIssueIds: [IssueID]   // cùng project P, không tự trỏ, không vòng lặp, không trùng
DependencyStatus (tính toán, không lưu)
  issueId, number, title
  state: satisfied | pending | integrated | cancelled | missing | cycle
  satisfiedBy: merged_mr | status   // khi satisfied
  reason: text ngắn cho người xem
```
- Quan hệ thuộc về **issue phụ thuộc** (cạnh đi ra). Danh sách "ai đang chờ tôi" (cạnh đi vào) là truy vấn ngược trong cùng project, không lưu.

### Câu hỏi đã trả lời trong plan này
1. **Nguồn sự thật cho "đã merge"** → trạng thái delivery MR đã phân loại (xem Quyết định 2). Không chạy git trực tiếp trong bộ chọn.
2. **Hiển thị trên UI** → ô chọn dependency trong drawer của issue, chip trạng thái cho từng dependency, badge "Chờ #n" ở danh sách, mục "Đang chờ dependency" trong panel tác vụ định kỳ (xem D4).
3. **Dependency bị hủy / bị xoá** → chặn, không tự cho qua; lý do ghi rõ để người gỡ hoặc thay dependency (xem Quyết định 3).

### Câu hỏi còn mở (không chặn D1–D4)
- Có cần cảnh báo khi xoá một issue đang được issue khác phụ thuộc không (hiện plan: cho xoá, issue phụ thuộc sẽ hiện `missing`)? Nếu chủ sản phẩm muốn: chặn/cảnh báo ở API (D2) và hộp xác nhận ở UI (D4).

## Quyết định (2026-12-08, Planner đề xuất theo phương án anh đã chọn; chờ anh duyệt qua PR plan)

1. **Chọn phương án B** — `dependsOnIssueIds []string` trên `domain.Issue`, lưu trong payload JSON (không migration).
   - Loại A (quy ước trong mô tả): máy không đọc tin cậy được, không kiểm được vòng lặp.
   - Loại C (bảng cạnh `issue_dependencies`): cần migration + đồng bộ hai nơi; chưa có nhu cầu nhiều loại quan hệ. Đường nâng cấp: nếu sau này cần `kind` (blocks/relates) hoặc truy vấn ngược lớn, tách ra bảng cạnh và giữ JSON field làm view tương thích (xem Architecture note — Evolution).
2. **Điều kiện "dependency đã thỏa"** (một hàm domain duy nhất, dùng chung cho bộ chọn, API và UI):
   - Issue dependency **không tồn tại** → `missing` (chặn).
   - `Status = cancelled` → `cancelled` (chặn).
   - `DeliveryState = reopened` → `pending` (chặn; đang làm tiếp sau khi mở lại).
   - Có delivery MR (`DeliveryMRList()` không rỗng) → thỏa **chỉ khi** `AggregateDeliveryMRState == "merged"` (mọi MR còn sống đã vào default branch). `integrated` (mới vào baseline) → chặn với state `integrated`.
   - Không có delivery MR nào → thỏa khi `Completed()` (done/closed, không phải cancelled) — tín hiệu phụ cho việc không qua MR (phân tích thuần, sửa tay). Ghi `satisfiedBy = status` để người xem biết đây là tín hiệu yếu hơn.
   - Còn lại → `pending`.
   - Lý do không chạy git khi dispatch: trạng thái MR đã được host xác nhận theo target/default branch (và kiểm commit-refs với Gongfeng) bởi vòng sync 5 phút; chạy git trong bộ chọn sẽ cần workspace/credential và làm chậm vòng dispatch đang giữ `dispatchMu`. Độ trễ tối đa ~5 phút chỉ làm chậm việc mở chặn, không gây dispatch sai.
3. **Dependency bị hủy hoặc bị xoá**: chặn, không tự cho qua. Hủy một deliverable nền thường nghĩa là kế hoạch đổi, người phải quyết định gỡ cạnh hoặc thay bằng issue khác. Lý do hiển thị: "Dependency #n đã bị hủy — gỡ hoặc thay dependency".
4. **Kiểm tra khi ghi** (trong `IssuesRepo` dưới `r.mu`, để hai lần lưu đồng thời không tạo được vòng lặp): chuẩn hoá (trim, bỏ rỗng, bỏ trùng, giữ thứ tự); từ chối tự phụ thuộc, issue không tồn tại, khác project, vòng lặp (DFS trên đồ thị cùng project). Lỗi trả HTTP 400 với thông điệp nêu rõ id vi phạm (với vòng lặp: chuỗi `#a → #b → #a`). Giới hạn cứng tối đa 50 dependency mỗi issue (chống payload rác); vượt quá → `ErrDependencyTooMany`, HTTP 400.
5. **Ngữ nghĩa ghi**: trường bỏ trống (`null`/không gửi) = giữ nguyên; `[]` = xoá hết (giống `sopBindings`). Đồng bộ tracker luôn giữ giá trị local.
6. **Hành vi tác vụ định kỳ**:
   - Kiểm dependency **sau** `eligibleIssues`, **trước** `BaselineGuard` (issue đang chờ dependency không kích hoạt kiểm tra baseline vô ích).
   - Issue bị chặn: không dispatch, không tính vào `DispatchLimit`, slot chuyển cho issue kế tiếp.
   - Ghi blocker loại `dependency` vào `job.Blockers` và vào `ScheduleJobExecution.Blockers` (mới) của lần chạy: issue bị chặn + từng dependency chưa thỏa + state + lý do.
   - **Trạng thái job**: chờ dependency là chuyện bình thường, không phải sự cố. Nếu chỉ có blocker dependency → `LastStatus = "success"` (vẫn kèm danh sách blocker để xem); `waiting` vẫn dành cho blocker baseline như cũ. `LastError` không chứa lý do dependency.
   - Phòng thủ: dữ liệu cũ/sửa tay có vòng lặp → state `cycle`, chặn tất cả issue trong vòng, không panic.
7. **Không đổi thứ tự dispatch** ở bản này (vẫn theo thứ tự `matchingIssues`). Sắp xếp topo là việc sau nếu cần.

## Architecture note

### Target shape
```
web/app (UI-only, gọi API)                     ── issue drawer / list / schedule panel
   │  REST JSON (contract: docs/api/openapi.yaml)
internal/httpapi  (thin: decode, quyền, map lỗi 400, gắn view tính toán)
   │
internal/repo/IssuesRepo (lưu, chuẩn hoá + validate dưới r.mu, giữ field khi sync)
   │
internal/domain/issue_dependency.go  (THUẦN: Normalize, ValidateGraph, Evaluate → DependencyStatus)
   ▲
internal/schedule/service.go  (dùng Evaluate; không tự suy luận merged)
```
- **Một nguồn logic duy nhất**: `domain` chứa toàn bộ quy tắc (validate đồ thị + điều kiện thỏa). Repo, HTTP, scheduler, UI view đều gọi hàm này; UI không tự tính "đã merge".
- Hàm domain nhận **lookup** (`func(id string) (Issue, bool)`) thay vì `*repo.Store` → test thuần, không DB.
- Bộ chọn dùng một seam `DependencyGate` (interface/func: `Evaluate(issue) []DependencyStatus`) mặc định dựa trên dữ liệu đã lưu; sau này có thể thay bằng bản kiểm git trực tiếp mà không đổi `executeJob`.
- Backend là service Go hiện có; frontend là `web/app` thuần JS gọi API. Không thêm logic nghiệp vụ vào UI.

### API contract (ổn định)
- `domain.Issue.dependsOnIssueIds: string[]` (omitempty) — đọc/ghi qua `GET/PUT/POST /api/issues`, `GET /api/issues/{id}`, MCP `issues_save`/`issues_get`/`issues_list`.
- View (chỉ đọc, list + detail): `dependencyStatus: [{issueId, number, title, state, satisfiedBy?, reason}]` và `dependencyBlocked: bool`.
- Lỗi ghi: HTTP 400 `{"error": "..."}` với các mã thông điệp: self, not_found, cross_project, cycle, too_many.
- `ScheduleJobBlocker` thêm: `kind` (`baseline` mặc định khi rỗng | `dependency`), `issueId`, `issueNumber`, `issueTitle`, `dependencies: [DependencyStatus]`. Bản ghi cũ không có `kind` = baseline → tương thích ngược.
- `ScheduleJobExecution.blockers: []ScheduleJobBlocker` (mới, omitempty).

### Evolution
- Ổn định: tên trường `dependsOnIssueIds`, tập state, hình dạng `DependencyStatus`, `kind` của blocker.
- Có thể đổi ở v2: lưu cạnh trong bảng riêng (giữ JSON field làm view), thêm `kind` quan hệ, sắp xếp topo khi dispatch, kiểm git trực tiếp qua `DependencyGate`, cho phép dependency khác project (cần quyền đọc chéo).
- Không được tự đóng đường: không mã hoá dependency vào mô tả/tiêu đề; không để UI hoặc skill LOOP tự quyết "đã merge".

### Reuse
- Dùng lại `DeliveryMRList`, `AggregateDeliveryMRState`, `Completed()`, `DeliveryState` thay vì logic mới.
- Dùng lại mẫu `nil=giữ / []=xoá` của `sopBindings`, mẫu view tính toán của `issueDeletionView`.
- Dùng lại khối blocker + panel "waiting" của tác vụ định kỳ, mở rộng bằng `kind`.
- UI dùng lại `hui-select` (multi) và chip trạng thái hiện có.

### Clean-code bar
- Hàm domain thuần, không I/O, có table test cho mọi state.
- Validate ở **một chỗ** (repo, dưới lock); handler chỉ map lỗi. Không chép quy tắc sang JS.
- `executeJob` chỉ thêm một bước gọi gate + ghi blocker; tách helper `dependencyBlockers(...)` riêng, không nhồi vào vòng dispatch.
- Không đổi hành vi khi `dependsOnIssueIds` rỗng (test hồi quy bắt buộc).

### Debt policy
- Cho phép: truy vấn ngược "ai chờ tôi" bằng quét issue cùng project (O(n), n nhỏ). Trả nợ khi một project > ~5k issue hoặc trang list chậm rõ → bảng cạnh có index.
- Cho phép: độ trễ ≤ 5 phút của vòng MR sync. Trả nợ khi có lại một ca "báo merged sai" → bật `DependencyGate` kiểm git (`merge-base --is-ancestor`) cho dependency có MR.
- Không cho phép: logic thỏa dependency nằm rải ở UI/skill; field bị mất khi sync.

### Rủi ro chính
| Rủi ro | Giảm thiểu |
|---|---|
| Sync tracker xoá dependency | Giữ field trong `prepareIssueForSave` khi `fromSync`; test riêng (D2). |
| Hai lần lưu đồng thời tạo vòng | Validate dưới `IssuesRepo.mu`; scheduler phòng thủ state `cycle` (D1, D3). |
| Issue bị chặn vĩnh viễn vì dependency hủy/xoá | Lý do rõ trong blocker + UI chỉ cách gỡ (D3, D4). |
| Đổi `mergeBlockers` làm hỏng hiển thị blocker baseline | Key mới `kind+repo/issue`, giữ `Since` theo key; test baseline cũ không đổi (D3). |
| MR "merged" sai | Đã có phân loại theo default branch + kiểm commit-refs; seam `DependencyGate` để siết thêm. |

## Hạng mục

Thứ tự: D1 → (D2 ∥ D3, không chung file) → (D4 ∥ D5, không chung file). Không hai hạng mục cùng đợt sửa chung file.

### D1 — Domain: trường dependency + quy tắc validate/đánh giá
- **Goal**: Thêm `DependsOnIssueIDs` vào `domain.Issue` và một module domain thuần chứa toàn bộ quy tắc, làm nền cho mọi hạng mục sau.
- **Acceptance Criteria**:
  - `Issue.DependsOnIssueIDs []string` json `dependsOnIssueIds,omitempty`; issue cũ unmarshal ra `nil`.
  - `NormalizeDependencyIDs(ids) []string`: trim, bỏ rỗng, bỏ trùng, giữ thứ tự.
  - `ValidateIssueDependencies(issue, lookup, projectIssues)` trả lỗi có kiểu (`ErrDependencySelf`, `ErrDependencyNotFound`, `ErrDependencyCrossProject`, `ErrDependencyCycle` kèm đường đi, `ErrDependencyTooMany` > 50).
  - `EvaluateIssueDependencies(issue, lookup) []DependencyStatus` đúng bảng ở Quyết định 2 (missing, cancelled, reopened→pending, merged MR→satisfied/merged_mr, integrated, không MR + done/closed→satisfied/status, còn lại pending) và phát hiện `cycle` khi dữ liệu lưu có vòng.
  - Helper `DependenciesSatisfied([]DependencyStatus) bool`.
  - Table test bao phủ mọi state, multi-MR (một merged + một integrated ⇒ integrated), vòng 2 và 3 đỉnh, tự trỏ, khác project.
- **Files**: `internal/domain/issue.go` (chỉ thêm field), `internal/domain/issue_dependency.go` (mới), `internal/domain/issue_dependency_test.go` (mới).
- **Deps**: —
- **Size**: S
- **Lane**: shared-foundation / contract
- **Architecture fit**: lõi domain thuần, không I/O; mọi lớp trên gọi vào đây. Dùng lại `DeliveryMRList`, `AggregateDeliveryMRState`, `Completed`.
- **Ngoài phạm vi**: lưu trữ, HTTP, scheduler, UI.

### D2 — Lưu trữ + API/MCP: ghi, kiểm tra, giữ khi sync, view trạng thái
- **Goal**: Cho tạo/sửa dependency qua `PUT/POST /api/issues` và MCP `issues_save`, từ chối dữ liệu sai, không mất khi sync tracker, trả trạng thái dependency trong list/detail.
- **Acceptance Criteria**:
  - `prepareIssueForSave` (dưới `r.mu`) chuẩn hoá + gọi `ValidateIssueDependencies`; lỗi validate → handler trả 400 với thông điệp nêu id/chuỗi vòng.
  - Ghi `nil` giữ giá trị cũ, `[]` xoá (`mergeIssueEdit`); `PutSyncedIssue` luôn giữ dependency local.
  - Đổi dependency ghi một `IssueOperation` (vd "Dependency: +#3 −#5") qua `issueChangeDetail`.
  - `issueDeletionView` (list + detail) có `dependencyStatus` và `dependencyBlocked` tính bằng `EvaluateIssueDependencies`.
  - Mô tả MCP `issues_save` nêu `dependsOnIssueIds` và luật (cùng project, không vòng lặp).
  - Test HTTP: tạo với dep hợp lệ; từ chối tự phụ thuộc, không tồn tại, khác project, vòng lặp (A→B rồi sửa B→A); PATCH/sửa một phần issue cũng chạy validate (vd patch B thêm A khi A→B đã có ⇒ 400); `null` giữ, `[]` xoá; sync tracker không mất; issue không dep có response như cũ (không thêm key thừa ngoài `dependencyStatus` rỗng/omit).
- **Files**: `internal/repo/issues.go`, `internal/repo/issues_test.go` (hoặc file test mới `internal/repo/issues_dependency_test.go`), `internal/httpapi/issues.go`, `internal/httpapi/issue_deletion_view.go`, `internal/httpapi/issues_dependency_test.go` (mới), `internal/application/operations.go`.
- **Deps**: D1
- **Size**: M
- **Lane**: backend / contract
- **Architecture fit**: validate một chỗ trong repo (atomic dưới lock); handler mỏng; view tính toán theo mẫu `issueDeletionView`. Không migration (payload JSON).
- **Ngoài phạm vi**: scheduler, UI, xoá issue có người phụ thuộc (giữ hành vi hiện tại).

### D3 — Tác vụ định kỳ: bỏ qua issue chưa thỏa dependency và ghi blocker
- **Goal**: Bộ chọn không dispatch issue có dependency chưa thỏa, ghi rõ dependency nào đang chặn vào blocker của job và của lần chạy.
- **Acceptance Criteria**:
  - Bước mới sau `eligibleIssues`, trước `BaselineGuard`, qua seam `DependencyGate` (mặc định dùng `EvaluateIssueDependencies` + `repo.Issue`); issue bị chặn không vào `guard`, không tính `DispatchLimit`.
  - `ScheduleJobBlocker` thêm `kind`, `issueId`, `issueNumber`, `issueTitle`, `dependencies`; `mergeBlockers` khoá theo `kind` + repo/issue, giữ `Since`; blocker baseline cũ (kind rỗng) hiển thị/merge như trước.
  - `ScheduleJobExecution.Blockers` lưu blocker của lần chạy.
  - Chỉ blocker dependency ⇒ `LastStatus = success`, `LastError` rỗng; có blocker baseline ⇒ `waiting` như cũ; `joinBlockReasons` chỉ gộp lý do baseline.
  - Test: (a) B phụ thuộc A chưa merge ⇒ B không dispatch, blocker nêu A; (b) A có MR `merged` ⇒ lần chạy sau dispatch B; (c) A `integrated` ⇒ vẫn chặn; (d) A cancelled / bị xoá ⇒ chặn với lý do đúng; (e) issue không dependency ⇒ hành vi và trạng thái job như trước (test hồi quy với `DispatchLimit`); (f) vòng lặp dữ liệu cũ ⇒ chặn, không panic; (g) limit=1, issue đầu bị chặn ⇒ issue thứ hai được dispatch.
- **Files**: `internal/schedule/service.go`, `internal/schedule/dependency_gate.go` (mới), `internal/schedule/dependency_gate_test.go` (mới), `internal/domain/sync.go` (`ScheduleJobBlocker`), `internal/domain/schedule_execution.go`.
- **Deps**: D1 (không cần D2: test ghi issue thẳng qua repo; không chung file với D2)
- **Size**: M
- **Lane**: backend
- **Architecture fit**: scheduler chỉ tiêu thụ quy tắc domain qua seam, không tự suy "merged"; mở rộng blocker bằng `kind` thay vì cấu trúc song song.
- **Ngoài phạm vi**: sắp xếp topo; kiểm git trực tiếp; UI.

### D4 — UI: sửa/xem dependency và lý do chờ
- **Goal**: Người dùng chọn dependency cho issue, thấy trạng thái từng dependency, và thấy trong panel tác vụ định kỳ issue nào đang chờ dependency nào.
- **Acceptance Criteria**:
  - Drawer issue: trường "Phụ thuộc" (multi-select issue cùng project, loại chính nó), gửi `dependsOnIssueIds`; lỗi 400 từ server hiện nguyên văn.
  - Mỗi dependency hiện chip theo `dependencyStatus.state` (satisfied/pending/integrated/cancelled/missing/cycle) + link mở issue đó; `satisfiedBy=status` có tooltip "xác nhận theo trạng thái, không có MR".
  - Danh sách issue: badge "Chờ #n" khi `dependencyBlocked`.
  - Panel tác vụ định kỳ: mục "Đang chờ dependency" liệt kê blocker `kind=dependency` (issue → các dependency + lý do), hiện cả khi `lastStatus = success`; blocker baseline giữ nguyên giao diện; lịch sử lần chạy hiện blocker của lần đó.
  - UI không tự tính trạng thái (chỉ render `dependencyStatus`/blocker từ API).
  - Chuỗi i18n zh/en/vi; test JS cho render chip, badge, mục blocker dependency, và giữ nguyên render blocker baseline.
- **Files**: `web/app/issue-drawer.js`, `web/app/issues.js`, `web/app/issue-model.js`, `web/app/sync-schedule.js`, `web/i18n.js`, `web/i18n-en.js`, `web/i18n-vi.js`, `web/app/issues-list.css`, test mới `web/issue_dependencies_test.js` + `web/issue_dependencies_test.go` (harness).
- **Deps**: D2, D3
- **Size**: M
- **Lane**: ui
- **Architecture fit**: UI-only, dùng lại `hui-select` và chip hiện có; contract từ D2/D3.
- **Ngoài phạm vi**: đồ thị trực quan toàn project.

### D5 — Tài liệu contract + hướng dẫn LOOP tạo issue
- **Goal**: Ghi hợp đồng để LOOP analysis-plan / plan-issue-creator ghi dependency vào trường dữ liệu thay vì chỉ ghi chữ.
- **Acceptance Criteria**:
  - `docs/api/openapi.yaml` + `docs/api/README.md`: `dependsOnIssueIds`, `dependencyStatus`, `dependencyBlocked`, mã lỗi 400, `ScheduleJobBlocker.kind/dependencies`, `ScheduleJobExecution.blockers`.
  - `docs/ai-scheduled-task-capabilities.md`: tác vụ định kỳ bỏ qua issue chờ dependency, điều kiện thỏa, ý nghĩa `success` + blocker dependency.
  - Đoạn hướng dẫn (đặt trong docs, để người cấu hình dán vào skill create-issues trên nền tảng): tạo issue theo thứ tự dependency trước, rồi gọi `issues_save` với `dependsOnIssueIds` là **id LoopForge** của issue đã tạo; vẫn giữ dòng "Deps:" trong mô tả cho người đọc; không tự đánh dấu dependency là xong.
- **Files**: `docs/api/openapi.yaml`, `docs/api/README.md`, `docs/ai-scheduled-task-capabilities.md`, `docs/issue-dependencies.md` (mới).
- **Deps**: D2, D3 (contract đã chốt trong code)
- **Size**: S
- **Lane**: content / contract
- **Architecture fit**: hợp đồng ổn định cho client ngoài (MCP/skill); cập nhật skill trên nền tảng là việc cấu hình ngoài repo, do người vận hành làm sau khi D2 merge.
- **Ngoài phạm vi**: sửa skill trên nền tảng (không nằm trong repo).

## Rủi ro & nợ kỹ thuật
- Độ trễ ≤ 5 phút giữa merge thật và mở chặn (vòng MR sync). Chấp nhận; trả nợ bằng `DependencyGate` kiểm git nếu cần nhanh/chặt hơn.
- Dependency không qua MR dựa vào trạng thái done/closed (tín hiệu yếu) — hiển thị rõ `satisfiedBy=status`.
- Quét ngược trong project là O(n) — trả nợ bằng bảng cạnh khi project rất lớn.
- Dependency hủy/xoá làm issue chờ vĩnh viễn nếu không ai gỡ — giảm bằng lý do rõ ràng trên UI và blocker. Cân nhắc cảnh báo khi xoá (câu hỏi mở).
- Đổi khoá `mergeBlockers` có thể ảnh hưởng `Since` của blocker baseline hiện có — có test hồi quy trong D3.

## Liên quan (plan/proposal/PR trước)
- `docs/plans/2026-12-08-runner-agent-done-finish.md` (requirement #1, runner treo): không liên quan, không phụ thuộc.
- Không có plan/proposal trước về dependency giữa issue (`docs/proposals/*` đã đọc: cli-execution-diagnostics, enterprise-im, frontend-preview-delivery-lifecycle, github-sign-in, runner-login-writeback-verification).
- Dùng lại cơ chế delivery MR hiện có: `internal/domain/delivery_mr.go`, `internal/domain/mr.go` (`ClassifyMRDeliveryState`), `internal/tracker/mr_delivery_sync.go` (`workCommitOnBranch`, `ApplyDefaultBranchLanding`).
