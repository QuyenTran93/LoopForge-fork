---
id: 2026-12-19-urgent-issue-priority
title: Ưu tiên issue gấp (priority=urgent) — xếp hàng theo hạng và nhường chỗ ở ranh giới node
status: active
parent_issue:
plan_run:
supersedes:
---
# Ưu tiên issue gấp (priority=urgent)

## Bối cảnh & phân tích

**Yêu cầu (owner, 2026-12-19).** Issue cần xử lý gấp phải được ưu tiên thay vì phải đợi và chạy song song với các issue khác. Owner chọn mức mạnh nhất: xếp hàng ưu tiên **và** tạm dừng run không gấp để nhường chỗ, với điều kiện **run không gấp được chạy xong node đang chạy rồi mới dừng** (không cắt ngang node). Đánh dấu gấp dùng `Issue.Priority = "urgent"` sẵn có (không thêm field/nút). Đổi priority lên urgent và lưu thì ưu tiên có hiệu lực ngay.

**Hiện trạng: priority không ảnh hưởng gì.** `Issue.Priority` (`urgent|high|medium|low`, đồng bộ từ TAPD/Gongfeng) chỉ để hiển thị. Ba chỗ khiến issue gấp phải đợi:

1. **Schedule job** (`internal/schedule/service.go` `executeJob`, `promote_prerequisites.go` `planDispatchOrder`): `matchingIssues` đọc `Issues()` không `ORDER BY`; dispatch tối đa `DispatchLimit()` (≤10) mỗi lượt, phần còn lại đợi lượt cron sau.
2. **Admission run** (`internal/repo/run_admission.go`, `run_auto_admission.go`): mỗi bucket (`platform`, `runner:<id>`, `project-auto:<project>`) có giới hạn slot; hàng đợi FIFO theo `queue_entered_at, created_at, id`; `hasQueued` cấm run mới vượt run đang queued. Run `waiting` (chờ duyệt / đã pause) **vẫn giữ slot**.
3. **Runner task** (`RunnersRepo.ClaimRunnerTask`): FIFO theo `created_at`.

`Engine.Pause` hiện cắt ngang node đang chạy, nên không dùng được cho yêu cầu "đợi node xong".

## Kiểm chứng (2026-12-19)

Bốn test thử tạm trong `internal/engine` (đã xóa), dùng harness của `sop_idle_reclaim_test.go` / `run_admission_test.go`:

| # | Kịch bản | Kết quả |
|---|---|---|
| 1 | Local: `a → gate → b`; sau `a`, run về `queued`; bucket đầy; giải phóng 1 slot; `ResumeInterruptedRuns` | PASS. Đầy thì không promote; có slot thì promote; recovery chạy tiếp `b`; `a` không chạy lại (attempt=1). |
| 2 | Hủy run đang `queued` (đã từng chạy) | Không rò workspace (cleanup local vẫn dọn), nhưng `CancelQueuedRun` ghi `admission_state=unstarted` — sai ngữ nghĩa với run đã chạy. |
| 3 | **Runner** (shared layout, `run_limit=1`): `work` xong, run về `queued` với workspace runner còn nguyên | PASS. Run nằm trong `QueuedRuns` (nhả slot); `liveSandboxRunIDs` vẫn bảo vệ workspace; `cleanupWorkspace` không xếp cleanup task; promote xong `finish` dispatch đúng runner cũ, đọc được file cũ. |
| 4 | Run chờ ở human gate: nhả slot tại chỗ (`admission_state=released`, **không** dọn workspace); approve khi bucket đầy | PASS. Approve → `queued`; có slot → chạy tiếp, đọc được file cũ. |

Kết luận phụ:
- Không dùng `PutRun` thường để yield: `prepareRunAdmission` giữ `admission_state=held` và `queue_entered_at` cũ. ⇒ cần thao tác repo riêng.
- Event khi chạy lại hiện là "Continuing after service recovery", gây hiểu nhầm. ⇒ cần event riêng.
- Workspace của run `queued` được bảo vệ vì `liveSandboxRuns` = `workspace_cleaned_at IS NULL`; container chỉ bị discard khi `waiting`/terminal (`runContainerIdle`); runner chỉ xóa workspace khi có cleanup task tường minh.
- LOOP con: `checkParentAdmission` từ chối child khi parent `queued`, nhưng yield chỉ xảy ra khi parent không còn node active (node `sop` là node active), nên điều kiện này tự thỏa.

## Phương án đã cân nhắc

| Phương án | Mô tả | Đánh giá |
|---|---|---|
| A. **Yield về hàng đợi** | Ở ranh giới node: `running → queued` (nhả slot, giữ workspace, giữ binding máy); promote + recovery có sẵn chạy tiếp | **Chọn.** Đã kiểm chứng local + runner; không tốn chi phí xuất/nhập checkpoint; tự chạy tiếp khi có slot, không cần người bấm. |
| B. Park + nhả slot + tự resume | Yield thành `waiting`/pause, nhả slot, rồi gọi `ResumePaused` tự động | Rốt cuộc cũng về `queued` khi bucket đầy (= A) nhưng qua nhiều bước, thêm trạng thái trung gian người dùng thấy là "paused". Loại. |
| C. Park + reclaim ngay (checkpoint) | Yield thành park, lưu checkpoint, dọn workspace, nhả slot | Tái dùng nguyên luồng idle-reclaim đã test kỹ, nhưng mỗi lần nhường chỗ phải xuất/nhập workspace (chậm, tốn I/O). Chỉ dùng làm **bước sau** cho run chờ quá lâu (xem mục 5). |
| D. Cắt ngang node (Pause hiện có) | — | Owner đã loại. |

## Thiết kế chốt

Nguyên tắc: **hạng ưu tiên tổng quát** (không hard-code "urgent" trong hàng đợi), **preemption cộng tác ở điểm an toàn** (ranh giới node), **mọi quyết định nằm trong DB** để chạy đúng khi có nhiều worker, và **tái dùng** đường promote/recovery/restore đã có.

### 1. Hạng ưu tiên (domain + repo)
- `domain.IssuePriorityRank(p string) int`: urgent=3, high=2, medium=1, khác=0. `domain.PreemptingRank = 3`: chỉ hạng này kích hoạt nhường chỗ.
- Cột mới `runs.priority_rank` (int, default 0), `runs.yield_requested_by` (run id, rỗng), `runs.yield_count` (int); `runner_tasks.priority_rank`. Migration `migrations/NNN_run_priority_rank.sql`: thêm cột, index `(quota_bucket, status, priority_rank, queue_entered_at)`, backfill `runs.priority_rank` từ issue cho run chưa kết thúc.
- Run nhận rank khi tạo (từ issue của `ExecutionContext.IssueID`); runner task nhận rank của run khi tạo.
- **Đổi priority**: `issuesHandlers` (save/patch, MCP, sync tracker) sau khi lưu issue gọi `Engine.ReprioritizeIssue(issueID, rank)` → `RunsRepo.SetIssueRunsPriority` (run chưa kết thúc) + `RunnersRepo.SetRunTasksPriority` (task `queued`) → `PromoteQueuedRunsAsync` + kiểm tra preemption. Cộng tác qua engine theo quy tắc AGENTS.md (không để `IssuesRepo` ghi bảng runs).

### 2. Thứ tự hàng đợi
- Admission (`visitQueuedAutoRuns`, `promoteBucket`, cursor phân trang): `ORDER BY priority_rank DESC, queue_entered_at, created_at, id`.
- `hasQueued(key, exclude, rank)`: chỉ chặn khi có run queued với `priority_rank >= rank`.
- `ClaimRunnerTask`: `ORDER BY priority_rank DESC, created_at`.

### 3. Schedule job
- `planDispatchOrder`: sắp `eligible` theo rank giảm dần (ổn định); prerequisite được đẩy lên thừa hưởng rank cao nhất trong số issue đang chờ nó.
- Issue rank ≥ `PreemptingRank` **không tính vào `maxDispatch`**.
- Issue được lưu với priority=urgent: `ReprioritizeIssue` kích hoạt ngay (`RunNow`, bỏ qua nếu đang chạy) các schedule job dispatch đang bật khớp issue, không đợi cron.

### 4. Nhường chỗ ở ranh giới node (preemption cộng tác)
**Bộ điều phối** `Engine.planPreemptions()` chạy trong vòng claim của worker (cùng nhịp `ResumeInterruptedRuns`) và khi được đánh thức (run urgent vào hàng, đổi priority). Toàn bộ dựa trên DB, idempotent:
1. Với mỗi bucket có run `queued` rank ≥ 3 mà bucket đầy: `need = số run urgent queued − số run đang được yêu cầu nhường cho bucket`. `need ≤ 0` thì bỏ qua.
2. Chọn nạn nhân **dưới khóa bucket** (`RunsRepo.RequestYield`, tránh hai worker chọn trùng), trong cùng bucket. Với bucket `project-auto:*`: xét các bucket máy mà evaluator coi là tương thích. Điều kiện nạn nhân: run SOP cấp cao nhất, rank < 3, không phải workspace/free-collaboration, không đang integrate/delivery (`scheduledIntegratePending`, lock MR), `yield_count < 2` (chống bị đẩy mãi).
3. Thứ tự ưu tiên chọn: (a) run `waiting` ở human gate → **nhả slot tại chỗ** (`admission_state=released`, đã kiểm chứng #4), không ghi `yield_requested_by`; (b) run `running` rank thấp nhất, vào hàng muộn nhất → ghi `yield_requested_by=<urgent run>`.

**Ở engine** (`execute` loop, `node_execute.go`, ngay trước khi phát `ready` nodes):
- Nếu `yield_requested_by != ""`: không khởi động node mới. Còn node đang chạy (kể cả nhánh song song) thì đợi như nhánh "sibling still running" hiện có. Khi không còn node active → `RunsRepo.YieldRunAdmission(runID, revision)`: khóa row, kiểm revision, ghi `status=queued, admission_state=queued`, giữ nguyên `queue_entered_at` gốc (hoặc `created_at`) để đứng đầu nhóm cùng rank, xóa owner/lease, `yield_count++`, event `run.yielded` ("Nhường chỗ cho issue gấp #N, sẽ tự chạy tiếp từ node kế tiếp"). Rồi thoát loop (defer nhả lease).
- Cờ yield **không** hủy runner task và **không** cắt node (khác `Pause`); `runControlRequested` không xét cờ này.
- Gỡ cờ (`ClearYieldRequest`) khi run urgent tương ứng đã được promote vào bucket khác, bị hủy, hoặc rank hạ xuống — kiểm trong `planPreemptions`.

**Khi chạy lại**: promote + `ResumeInterruptedRuns` hiện có (đã kiểm chứng #1, #3); thêm nhận biết run vừa yield để ghi event `run.resumed_after_yield` thay cho "service recovery".

**Sửa ngữ nghĩa hủy**: `CancelQueuedRun` ghi `admission_state=released` (thay vì `unstarted`) khi run đã có node chạy (`yield_count > 0` hoặc có node không `pending`).

### 5. Run chờ lâu sau khi nhường chỗ (giai đoạn sau, cùng plan)
Mở rộng idle-reclaim (`cleanupWorkspace`/`claimIdleConversationWorkspace`) cho run `queued` có `yield_count > 0` và chờ quá `ConversationWorkspaceIdleTTL`: lưu checkpoint, dọn workspace, giữ `queued`. Khi promote, luồng khôi phục trước khi dispatch đã có (`TestSOPIdleReclaimPromotedRunnerRestoresBeforeDispatch`) đảm nhận. Mục đích: giải phóng đĩa runner, không để run nhường chỗ giữ workspace vô thời hạn.

### 6. UI (web/) & quan sát
- Badge "Gấp" trên issue/run khi rank=3 (theo `design.md`); trạng thái run: "Sẽ nhường chỗ sau node hiện tại" (khi có `yield_requested_by`), "Đang xếp hàng — đã nhường chỗ cho #N". i18n zh/en/vi.
- Telemetry `orchestration`: `run.yield_requested`, `run.yielded`, `run.resumed_after_yield`, kèm `waitMs`.

## Phạm vi
- In: mục 1–6, test repo/engine/schedule/httpapi/webtest, MySQL test cho thứ tự và khóa (`run_admission_mysql_test.go`).
- Out: cắt ngang node; vượt `MaxConcurrency`/`run_limit` của máy; preemption giữa các hạng dưới urgent; chuyển run đã nhường chỗ sang máy khác (workspace ở máy cũ; giai đoạn 5 + restore có thể mở đường sau).

## Rủi ro
1. **Node dài** (implement 1–2 giờ): issue gấp vẫn phải đợi node đó. Đây là đánh đổi owner đã chọn. Giảm thiểu: ưu tiên nạn nhân là run ở gate (nhả slot ngay), rồi run có node sắp xong (theo `StartedAt`/thời lượng trung bình của node nếu có metric).
2. **Runner offline khi run đang nhường chỗ**: run ở `runner:<id>` chờ máy đó (giống mọi run gắn máy hiện nay).
3. **Lạm dụng urgent**: nhiều issue urgent thì chúng xếp FIFO với nhau, không preempt nhau; `yield_count < 2` chặn một run bị đẩy mãi.
4. **Nhiều worker**: chọn nạn nhân dưới khóa bucket; yield ghi theo revision; nhả slot không lấy khóa bucket (đúng quy tắc khóa ở đầu `run_admission.go`).

## Hạng mục triển khai
1. Domain rank + migration + repo: cột, thứ tự admission/runner task, `hasQueued` theo rank, `SetIssueRunsPriority`, `YieldRunAdmission`, `RequestYield`/`ClearYieldRequest`, sửa `CancelQueuedRun`; test repo + MySQL.
2. Engine: rank khi tạo run/task, `ReprioritizeIssue`, `planPreemptions`, hook ranh giới node, event/telemetry; test engine (local + runner, chuyển 4 kịch bản kiểm chứng thành test chính thức).
3. Schedule job + httpapi: sắp thứ tự, urgent vượt `maxDispatch`, chạy ngay khi lên urgent; test.
4. UI badge/trạng thái + i18n + webtest.
5. Reclaim run nhường chỗ chờ lâu (mục 5) + test.

## Cập nhật

- 2026-12-24 — **Sự cố web-forge: 6 run `queued`, 0 run chạy, không tự chạy lại** (branch `feature/urgent-issue-priority`).
  - Nguyên nhân: run `cancelled` giữ `admission_state=held` cho tới khi dọn xong workspace, nhưng với run trên Runner, bước lưu checkpoint trước khi dọn không bao giờ xong (chỉ run `failed`/`waiting` có đường thoát khi export lỗi), nên slot không bao giờ được trả. Trên ubuntu22, 5 run cancelled (22–23/12) chiếm trọn limit; run gấp #37 thấy bucket đầy nên lần lượt xin 4 run đang chạy nhường chỗ, nhường xong bucket vẫn đầy, promotion không nhận ai lại.
  - Sửa: (1) `prepareRunAdmission` ghi `released` ngay khi run chuyển `cancelled` (như `succeeded`; run chưa từng chạy node vẫn `unstarted`), dọn workspace không còn là điều kiện trả slot; migration `061_cancelled_run_admission_release.sql` trả slot cho các run cancelled cũ còn `held`. (2) `withFullVictimBucket` chỉ cho xin nhường khi bucket **đúng bằng** limit (một slot nhường ra là đủ cho run gấp vào); bucket vượt limit thì không xin, tránh đẩy cả project vào hàng đợi vô ích. (3) `GET /api/runs/{id}/control`: run `queued` có `waitingReason` (slot máy/platform, có ghi đã nhường chỗ) và `allowedActions=[runs_cancel]`. (4) `downloadConversationCheckpoint`: run `cancelled` trên Runner mà checkout đã mất cũng được ghi checkpoint rỗng rồi dọn như run `failed`/`waiting` idle, thay vì export lỗi và thử lại mỗi vòng sweep mãi (đây là lý do `workspace_cleaned_at` của các run cancelled trong sự cố không bao giờ được ghi).
  - Test: `TestCancelledRunReleasesItsSlotBeforeCleanup`, `TestYieldNotRequestedWhenBucketIsOverFull`, `TestRunControlPayloadExplainsQueuedRuns`, `TestCancelledRunOnRunnerReclaimsMissingWorkspace`; các test coi run cancelled là giữ slot (`run_admission_test.go`, `run_admission_mysql_test.go`) đổi sang chỉ dùng `failed`/`waiting`. Test MySQL chưa chạy lại (cần container).
- 2026-12-19 — **Hạng mục 1 (repo) xong trên branch `feature/urgent-issue-priority`, chưa commit.**
  - `internal/domain/priority.go`: `IssuePriorityRank`, `PreemptingPriorityRank`, `MaxRunYields`, event `run.yield_requested|run.yielded|run.slot_released|run.resumed_after_yield`; `Run.PriorityRank|YieldRequestedBy|YieldCount`.
  - Cột `runs.priority_rank|yield_requested_by|yield_count`, index `idx_runs_queue_order`, `runner_tasks.run_id`; migration `058_run_priority_rank.sql` (DDL có guard + backfill run/task còn sống).
  - Ba cột của run **không** nằm trong danh sách update của `persistRun`, nên một lần ghi cả run từ snapshot cũ không xóa được rank hoặc yêu cầu nhường chỗ. Run mới tự lấy rank từ issue (`freezeNewRunPriority`) ở mọi đường tạo run.
  - Thứ tự hàng đợi `priority_rank DESC, queue_entered_at, created_at, id` (cả cursor phân trang); `hasQueued` chỉ chặn run cùng hạng hoặc cao hơn; runner task claim theo rank đọc trực tiếp từ `runs` (không lưu trùng).
  - `internal/repo/run_priority.go` (`RunsRepo`): `SetIssueRunsPriority`, `RequestRunYield`, `ReleaseParkedRunSlot`, `YieldRunAdmission`, `ClearRunYieldRequest`; `CancelQueuedRun` ghi `released` cho run đã từng nhường chỗ; promote run đã nhường chỗ ghi `run.resumed_after_yield`.
  - Test: `internal/repo/run_priority_test.go` (11 test) PASS; toàn bộ `domain`, `repo`, `schedule` PASS. `engine` (19), `httpapi` (3), `runner` (1), `runtime` (1) có test FAIL **giống hệt trên `origin/main` sạch** (lỗi có sẵn, không do thay đổi này).
  - Chưa làm: test MySQL cho thứ tự/khóa (`run_admission_mysql_test.go`) — cần MySQL, chạy bằng `make test-mysql`.
- 2026-12-19 — **Hạng mục 2 (engine) xong.**
  - `internal/engine/run_preemption.go`: `planPreemptions` chạy mỗi nhịp claim loop (`ResumeInterruptedRuns`, sau promote): gỡ yêu cầu cũ (run không còn `running` hoặc run gấp không còn `queued`), rồi với mỗi run gấp đang chờ chưa có ai nhường, chọn ứng viên trong bucket của nó (bucket `project-auto:*` thì xét mọi bucket máy tương thích qua `autoAssignPlan`). `ReprioritizeIssue(issue)` cập nhật rank các run còn sống và đánh thức admission.
  - Mở rộng so với thiết kế: run **`failed`** đang giữ slot (chờ retry) cũng nhả slot tại chỗ như run chờ duyệt/paused; retry đi qua admission đã có test. Thứ tự ứng viên: run đang dừng (waiting/failed) trước, rồi run `running` hạng thấp nhất, vào hàng muộn nhất. Không chọn run đã xong graph và đang integrate (`scheduledIntegratePending`).
  - `node_execute.go`: khi có `YieldRequestedBy` và có node sẵn sàng thì không phát node mới; còn node đang chạy thì đợi; hết node active thì `yieldAtNodeBoundary` → `YieldRunAdmission` và thoát vòng.
  - Test `internal/engine/run_preemption_test.go`: nhường chỗ ở ranh giới node (node đang chạy không bị cắt, chạy tiếp không chạy lại node cũ), run chờ duyệt nhả slot ngay, hủy run gấp thì gỡ yêu cầu, đổi priority lên urgent kích hoạt nhường chỗ, run trên **runner** chạy tiếp đúng máy + workspace cũ. `engine` chỉ còn 19 test FAIL có sẵn (trùng danh sách trên `origin/main`).
- 2026-12-19 — **Hạng mục 3 (schedule + httpapi) xong.**
  - Thay đổi so với thiết kế: thay vì móc vào từng đường ghi issue (~18 chỗ: API, MCP, bot, webhook, đồng bộ tracker), dùng **đối chiếu**: `RunsRepo.ReconcileLiveRunPriorities` chạy mỗi nhịp claim (trước `planPreemptions`) và sửa rank các run còn sống theo priority hiện tại của issue; `schedule.dispatchUrgentIssues` chạy mỗi tick 15 s. Mọi đường ghi (kể cả đường thêm sau này) tự có hiệu lực ≤ 2 s (run) / ≤ 15 s (dispatch). `POST /api/issues` gọi thêm `applyIssuePriority` (`internal/httpapi/issue_priority.go`) để áp dụng ngay.
  - Schedule: `plannedDispatch.rank` = max(rank của issue, rank các issue chờ nó) → prerequisite của issue gấp cũng gấp; sắp ổn định theo rank (cùng rank giữ thứ tự cũ của job: số issue giảm dần). Mục gấp không tính vào `maxDispatch`. Vòng dispatch tách thành `dispatchMatched`, dùng chung cho lượt định kỳ và lượt gấp.
  - Lượt gấp (`internal/schedule/urgent_dispatch.go`, `TriggerOrigin = "urgent"`): chỉ xét issue urgent đang mở (`IssuesRepo.OpenUrgentIssues`, lọc trong SQL), job đang bật và không đang chạy; **không claim job** (không đổi `LastRunAt`/lịch cron/blockers); chỉ ghi execution khi có run được tạo; backoff 1 phút/job khi có việc mà không dispatch được (tránh gọi guard baseline mỗi 15 s).
  - Test: `internal/schedule/urgent_dispatch_test.go` (5), `internal/httpapi/issue_priority_test.go`, repo (`ReconcileLiveRunPriorities`, `OpenUrgentIssues`). Các test FAIL còn lại (engine 19, httpapi 3) trùng danh sách trên `origin/main`.
- 2026-12-19 — **Tối ưu chi phí các vòng quét định kỳ** (sau khi rà: lượt gấp 15 s và claim pass 2 s quét toàn bảng).
  - Cột `issues.priority` (bản sao đã chuẩn hóa của `payload.priority`, ghi trong `issueValues` nên mọi đường ghi issue tự cập nhật) + index `idx_issues_priority_status (priority, status)`; migration `059_issue_priority_column.sql` (DDL có guard + backfill từ payload). `OpenUrgentIssues` lọc theo cột này; `IssuePriorityRanks` (dùng cho đối chiếu mỗi 2 s) chỉ đọc `id, priority`, không đọc payload.
  - `PendingYieldRequests` và đếm yêu cầu đang chờ của run gấp chỉ xét `running|queued|waiting|failed` (`yieldRequestStatuses`), nên đi qua `idx_runs_status`. Yêu cầu còn sót trên run `succeeded`/`cancelled` không giữ slot nên không cần xét.
  - Lượt gấp kiểm tra trước bằng task của chính issue (`urgentMayStart`, truy vấn theo `issue_id`): issue đã có LOOP mà task mới nhất không phải deferred thì bỏ qua trước `scanIssues`. Nhờ vậy issue gấp đang chạy không kéo cả project vào mỗi 15 s.
  - Test: `TestIssuePriorityColumnFollowsIssueWrites`, `TestPendingYieldRequestsIgnoreSettledRuns`, `TestUrgentPassPrecheckSkipsIssuesWithALoop`; `TestMySQLPriorityPollingQueriesUseIndexes` (`internal/repo/priority_index_mysql_test.go`) chạy `EXPLAIN` trên MySQL 8 và khẳng định không quét toàn bảng. Đã chạy trên MySQL 8.0 (container tạm): migration 058/059 áp dụng được, backfill 059 chuẩn hóa đúng, plan dùng `idx_issues_priority_status` (`type=range`).
- 2026-12-19 — **Hạng mục 4 (UI) xong.**
  - Danh sách requirement đã có sẵn icon tia sét đỏ cho priority `urgent` (`issuePriorityMarkup`), nên không thêm badge ở đó.
  - Run (`web/app/runs.js`): chip đỏ「紧急」(`priority-bolt`, `runPriorityChipHTML`) ở dòng danh sách và header chi tiết; badge trạng thái「将让出名额」(running có `yieldRequestedBy`, chấm nhấp nháy xanh) và「已让出名额」(queued có `yieldCount>0`, `clock` xám); tooltip/`runDisplayStatus` mô tả đầy đủ. Không ghi mã issue gấp vào câu (câu cố định để từ điển dịch được).
  - Nhãn event trong lịch sử thao tác của requirement (`activityEventLabel`). Bản dịch en/vi trong `i18n-en.js`/`i18n-vi.js`; `design.md` bổ sung 2 dòng trạng thái và chip.
  - Test: `web/run_queue_test.js`, `web/issue_deferral_test.js`. `go test ./web` chỉ còn `TestNativeChatLazyImportsAreEmbedded` FAIL (thiếu build `web/native-chat`, FAIL giống trên code gốc). Chưa kiểm tra trên trình duyệt.
  - Telemetry `waitMs` cho `run.resumed_after_yield` (mục 6 của thiết kế) chưa làm.
- 2026-12-19 — **Hạng mục 5 (run nhường suất chờ lâu) và telemetry `waitMs` xong.**
  - Run SOP cấp cao nhất đang `queued` sau khi nhường suất (`yield_count > 0`, `admission_state = queued`) mà chờ quá `ConversationWorkspaceIdleTimeout()` (mặc định 1 giờ, tính từ `updated_at` do `YieldRunAdmission` ghi) thì được lưu checkpoint và dọn workspace như run đã dừng, nhưng **giữ chỗ trong hàng đợi** (không trả suất): `RunsRepo.IdleYieldedSOPRuns` + `NoteYieldedWorkspaceReclaimed` (`internal/repo/run_yield_workspace.go`), `ClaimCheckpointWorkspaceCleanup` chấp nhận run này (vẫn kiểm tra node/child LOOP dưới khóa row), engine `yieldedQueuedSOP` trong `cleanupWorkspace`/`claimIdleConversationWorkspace`/`sopWorkspaceTreeIdle`.
  - Khi được promote, `acquireRunEnvironment` khôi phục checkpoint trước bước kế tiếp (đường đã có). Tranh chấp promote ↔ dọn được tuần tự hóa bằng khóa row + revision, và lease checkpoint (bước chạy chờ lease rồi mới khôi phục).
  - Telemetry `orchestration` `run.resumed_after_yield` kèm `waitMs` (khoảng giữa `run.yielded`/`run.slot_released` và `run.resumed_after_yield`, `RunsRepo.ResumedAfterYieldWait`), ghi khi engine promote (`promoteQueuedRuns`).
  - Test: `TestYieldedQueuedRunWorkspaceReclaimedAndRestored` (chưa tới hạn thì không dọn; quá hạn thì dọn, vẫn `queued`; promote thì khôi phục và chạy xong), `TestQueuedRunWithoutYieldIsNotReclaimed`, mở rộng `TestYieldRunAdmissionRequeuesAtNodeBoundary` cho `ResumedAfterYieldWait`. Chưa có test riêng cho run trên runner ở kịch bản này (dùng chung đường dọn/khôi phục runner đã có test với run `waiting`/`failed`).
- 2026-12-19 — **Sửa theo review PR #45** (5 finding, đều xác nhận đúng):
  - Run của schedule job đang chạy giữa graph giờ nhường suất được: `offerSlot` chỉ bỏ qua khi graph đã xong và đang tích hợp (`scheduledIntegrateUnderway` = `scheduledIntegratePending` + `settleStatusForCompletedGraph` succeeded), như các chỗ gọi khác. Trước đây mọi run schedule có nhánh tích hợp đều bị loại.
  - Run `failed` đang giữ suất theo priority của issue (`rankedRunStatuses`/`rankedRunsScope`: `failed` chỉ tính khi `admission_state = held`, để vòng đối chiếu không quét lịch sử); `SetIssueRunsPriority` cập nhật mọi run `failed`. Run vào lại admission sau khi đã trả suất lấy hạng hiện tại của issue (`prepareRunAdmission` ghi thẳng `priority_rank`, vì upsert không ghi đè cột này). Migration `060_failed_run_priority_rank.sql` backfill run `failed` đang giữ suất.
  - Hạng của run nhường suất được kiểm tra lại: `YieldRunAdmission` gỡ yêu cầu nếu hạng run đó không còn thấp hơn run urgent; `planPreemptions` rút các yêu cầu như vậy (`YieldRequest.Rank`).
  - Mỗi run urgent có tối đa một yêu cầu đang chờ: `RequestRunYield` khóa row run urgent (sau khóa bucket) trước khi đếm, và kiểm tra lại trạng thái/hạng của nó.
  - Khi yêu cầu nhường suất còn mà `YieldRunAdmission` chưa hoàn tất được, vòng `execute` không phát node mới: xử lý như nhịp không có node sẵn sàng (cũng gom node mồ côi để lần thử sau thành công).
  - Test: `TestScheduledRunYieldsUntilItIntegrates` (FAIL trên code cũ), `TestRankFollowsFailedSlotHolders`, `TestYieldWithdrawnWhenVictimRankRises`, `TestOnePendingYieldPerWaiterAcrossBuckets` (SQLite tuần tự hóa writer nên test kiểm tra quy tắc, không kiểm tra tranh chấp). Điểm cuối chưa có test tái hiện: engine ghi đè trạng thái node từ bộ nhớ nên không chèn được node mồ côi từ ngoài.
- 2026-12-19 — **Sửa theo review PR #45, đợt 2** (7 finding, đều xác nhận đúng):
  - Khi yêu cầu nhường suất còn mà `YieldRunAdmission` chưa xong, vòng `execute` chờ rồi thử lại thay vì xử lý như nhịp không có node sẵn sàng: nhánh đó có thể kết thúc run vì một nhánh song song `failed`/`waiting`/`cancelled` trong khi node khác vẫn sẵn sàng. Gom node mồ côi tách thành `convergeOrphans`, dùng cho cả hai nhánh.
  - `ReleaseParkedRunSlot` khóa row run urgent và dùng chung kiểm tra với `RequestRunYield` (`claimWaiterForYield`). Run vừa nhả suất giữ `yield_requested_by` làm dấu tới lượt lập kế hoạch kế tiếp (sau khi promote đã có cơ hội nhận run urgent), nên worker khác không nhả suất thứ hai cho cùng run urgent.
  - Run có `admission_state` NULL/rỗng (trước migration 010) vẫn chiếm suất, nên được coi là đang giữ suất khi xét nhường suất, liệt kê ứng viên và cập nhật hạng (`heldAdmissionSQL`/`heldAdmission`); migration 060 backfill cả các run này.
  - Cleanup Runner lỗi của run đang chờ sau khi nhường suất được thử lại: `ResetSettledRunWorkspaceCleanup` nhận run `queued` đã nhường suất (`yieldedQueuedSQL`), vòng quét thêm `CleanedYieldedSOPRuns`.
  - `DispatchUrgentNow` không chạy khi scheduler đã `Stop` (`stopCh` vẫn khác nil sau khi đóng).
  - Tạo issue qua TAPD/Gongfeng cũng gọi `applyIssuePriority`, như lưu issue local.
  - Merge `origin/main`, giữ cả hai dòng `Object.assign` ở cuối `web/i18n-en.js`/`web/i18n-vi.js`.
  - Test (đều FAIL trên code cũ): `TestReleaseParkedRunSlotFreesOneSlotPerWaiter`, `TestReleaseParkedRunSlotRefusedWhileRequestPending`, `TestRunsWithoutAdmissionStateCountAsHeld`, `TestYieldedQueuedRunCleanupCanBeReset`, `TestDispatchUrgentNowSkipsStoppedScheduler`. Chưa có test tái hiện cho điểm settle (cùng lý do điểm cuối đợt 1) và cho tạo issue qua tracker (cần scheduler chạy thật mới quan sát được).
  - Kết quả chạy: `domain`, `repo`, `schedule` pass; `engine` chỉ còn 19 FAIL có sẵn trên `main`, không có FAIL mới. `httpapi` chưa chạy test được: build crash nhiều lần (compiler/linker panic không lặp lại, nghi lỗi phần cứng máy dev); thay đổi ở `httpapi` chỉ một dòng, đã qua `go build`/`go vet`. Cần chạy lại test `httpapi` trên máy ổn định.
- 2026-12-19 — **Sửa theo review PR #45, đợt 3** (1 finding High, xác nhận đúng): run còn node `waiting_approval` mà bị nhường suất sẽ về `queued`, khi đó `Approve` bị từ chối (`AcceptsApproval` chỉ nhận `running`/`waiting`) cho tới khi được cấp lại suất.
  - Engine: khi có yêu cầu nhường suất mà run còn cổng chờ duyệt, không chạy thêm node nào; node đang chạy xong thì run park ở cổng như bình thường (`ParkRunForApproval`), planner nhả suất qua `ReleaseParkedRunSlot`.
  - `YieldRunAdmission` coi `waiting_approval` là node còn hoạt động và không nhường suất.
  - `ParkRunForApproval` xóa `yield_requested_by` để suất của run vừa park được nhả ngay ở lượt lập kế hoạch kế tiếp.
  - Test: `TestOpenGateBlocksYieldAndParkingWithdrawsRequest` (FAIL trên code cũ).
