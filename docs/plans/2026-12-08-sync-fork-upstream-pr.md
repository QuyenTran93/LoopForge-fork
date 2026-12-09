---
id: 2026-12-08-sync-fork-upstream-pr
title: "Đồng bộ hai chiều QuyenTran93/LoopForge-fork ↔ puma2k/LoopForge (main) bằng PR"
status: done
parent_issue: issue-1796742623749640884
plan_run: run-1796742626587963481
supersedes:
---
# Đồng bộ hai chiều QuyenTran93/LoopForge-fork ↔ puma2k/LoopForge (main) bằng PR

> **Cập nhật 2026-12-09 — done.** D1 xong qua fork PR #11; PR #12 đóng không merge; D2 xong qua `puma2k/LoopForge#34`–`#36`. Không còn hạng mục mở.

## Bối cảnh & phân tích

**Yêu cầu:** tạo/xử lý PR giữa `puma2k/LoopForge` (upstream, repo cha của fork) và `QuyenTran93/LoopForge-fork` trên nhánh `main`, để (1) fork nhận các commit mới của upstream và (2) upstream nhận PR chứa các thay đổi của fork.

**Hiện trạng đo được ngày 2026-12-08** (`git fetch`, GitHub REST API công khai):

| Mục | Giá trị |
|---|---|
| Merge-base | `1fd2512e` (lần sync trước: fork PR #1 `puma2k:main → QuyenTran93:main`, merge 2026-12-03) |
| `upstream/main` (puma2k) | `4559ea8b`, **121 commit** fork chưa có — gồm sync Tencent/LoopForge `87e0b5cf` (puma2k #32), fix engine runner-login/hard-fail (#33), i18n VI/EN, migration SQL… ~891 file đổi |
| `origin/main` (fork) | `2f203222`, **25 commit** upstream chưa có (fork PR #2–#9), 25 file, +3037/−36 |
| PR mở hiện có | Không có PR nào từ `QuyenTran93:*` vào `puma2k/LoopForge`; không có PR sync mở trong fork |
| `.github/workflows` | Upstream không đổi workflow từ merge-base (chỉ `.github/repository-metadata.json`) → push không cần token scope `workflow` |

**Nội dung fork mang lên upstream** (25 file): runner agent-done (`ProtocolObserver.Completed()`, `eventBatcher.LastActivityTime`, `AgentDoneGracePeriod`, `/proc` descendant tracker `proctree_*`, `domain.ParseGateResult` + `agentDoneDetector` + hardening gate reader), domain dependency giữa issue (`issue_dependency.go`), `docs/plans/**`, mục "Plans & quyết định" trong `AGENTS.md`.

**Thử merge** (`git merge-tree origin/main upstream/main`): 2 file conflict, phần còn lại auto-merge:

1. `internal/engine/gate_submit.go` — fork thay thân `readGateResultFrom` bằng `domain.ParseGateResult(raw)`; upstream thêm rule mới **`route` chỉ hợp lệ với decision `pass`/`human`** vào bản inline. Nếu chỉ "lấy bên fork" sẽ **mất rule route** → phải port rule vào `domain.ParseGateResult`.
2. `internal/runner/exec.go` — ba hunk:
   - struct `eventBatcher`: fork thêm `lastActivity int64` (atomic, **chỉ stdout/stderr của CLI**, zero trước output đầu tiên); upstream thêm `lastActivity time.Time` (mutex, **mọi event** kể cả system/observation, khởi tạo `time.Now()`, dùng cho `idleFor()`/stall timeout `SOPNodeStallTimeout`). Trùng tên, khác ngữ nghĩa.
   - khối spawn host process: fork thêm `descendantTracker` + `terminate()` + stream drain trước Wait; upstream đổi comment/thứ tự `processDone` ("output writers are flushed").
   - drain deadline: upstream đổi `CodeBuddySOPDrainDeadline` → `SOPDrainDeadline`; fork có TODO + `_ = d.cfg.AgentDoneGracePeriod`.

**Người dùng / job:** maintainer fork (QuyenTran93) muốn fork chạy trên code upstream mới nhất và đóng góp lại thay đổi; maintainer upstream (puma2k) review PR.

**Phạm vi:** sync `main` hai chiều, giải conflict, giữ nguyên hành vi cả hai phía, build + test xanh, mở PR.
**Ngoài phạm vi:** wire `agentDoneDetector` vào exec loop (Item 3 của plan `2026-12-08-runner-agent-done-finish`), sync Tencent/LoopForge trực tiếp, sửa workflow CI, cherry-pick chọn lọc.

**Giả định / câu hỏi mở:**
- A1: credential của runner có quyền push branch vào fork và gọi API mở PR vào `puma2k/LoopForge` (PR cross-fork chỉ cần push vào head repo + tài khoản có quyền mở PR public). Không có `gh` trong workspace → dùng GitHub REST API với token từ `git credential fill`. Nếu không có quyền → node PR chuyển `human`.
- Q1: Có đưa `docs/plans/**` + mục tiếng Việt trong `AGENTS.md` lên upstream không? Mặc định **có** (puma2k là fork VI, cùng quy trình LOOP); puma2k có thể yêu cầu bỏ khi review.

## Quyết định (2026-12-08, Planner; chờ owner duyệt qua review plan-PR)

1. **Thứ tự: upstream → fork trước, rồi fork → upstream.** Giải conflict một lần trong fork (nơi ta có quyền push), sau khi merge thì `QuyenTran93:main` là superset của `puma2k:main` → PR lên upstream **merge được không conflict** (`mergeable = true`; không fast-forward được vì fork còn commit riêng + merge commit sync), reviewer upstream chỉ thấy 25 commit của fork.
   - Loại: mở PR fork→upstream ngay (upstream phải tự giải conflict, reviewer thấy diff lẫn lộn); rebase 25 commit fork lên upstream (viết lại lịch sử `main` đã publish, phá các PR #2–#9 đã merge).
2. **Merge commit, không squash/rebase** cho cả hai PR — giữ lịch sử và merge-base đúng cho lần sync sau (giống PR #1, puma2k #32).
3. **Conflict `gate_submit.go`:** giữ `return domain.ParseGateResult(raw)`; port rule `route` của upstream vào `domain.ParseGateResult` (single source of truth cho engine + runner). Loại: giữ bản inline upstream (tách đôi rule, agentDoneDetector chấp nhận payload engine từ chối).
4. **Conflict `eventBatcher.lastActivity`:** giữ **hai trường với tên khác nhau** vì ngữ nghĩa khác: upstream `lastActivity time.Time` (mutex, stall watchdog) giữ nguyên; fork đổi thành `lastOutput int64` (atomic, chỉ stdout/stderr CLI) phục vụ `LastActivityTime()`/agentDoneDetector. Loại: gộp một trường (đổi ngữ nghĩa stall timeout của upstream hoặc làm agentDoneDetector tính cả lease/system event là "activity" → không bao giờ idle).
5. **Conflict spawn/drain:** giữ tracker + `terminate()` + drain trước Wait của fork, dùng tên `SOPDrainDeadline` của upstream, giữ TODO Item-3 của fork. Mọi lời gọi `terminateProcessGroup` mới của upstream trong khối host phải đi qua `terminate()`.

## Architecture note

- **Hình dạng:** không thêm module mới. Repo là Go monorepo (engine/runner/runtime/domain + web UI riêng); thay đổi chỉ chạm ranh giới đã có: `internal/domain` (luật validate thuần, không I/O) ← được `internal/engine` và `internal/runner` dùng chung; `internal/runner/exec.go` (process lifecycle). Không đụng UI/API contract HTTP.
- **Contract cần giữ ổn định:** payload `submit_gate_result` (decision/reason/actionRequired/summary/findings/route) — sau sync `domain.ParseGateResult` là định nghĩa duy nhất; thêm test cho route.
- **Reuse:** `domain.ParseGateResult` thay cho mọi bản parse inline; `descendantTracker` dùng chung cho mọi đường terminate host-mode.
- **Clean code bar:** không có marker conflict; không trùng tên trường khác ngữ nghĩa; `gofmt`/`go vet` sạch; comment nói rõ trường nào dùng cho stall và trường nào cho agent-done.
- **Evolution:** quy trình sync lặp lại được: branch `sync/upstream-<yyyymmdd>` trong fork → PR vào fork `main` (merge commit) → PR `QuyenTran93:main → puma2k:main`. Lần sau merge-base sẽ là commit merge này.
- **Debt policy:** cho phép hai trường activity song song (ghi chú trong code). Trigger trả nợ: khi Item 3 (wire agentDoneDetector) làm xong, xem xét hợp nhất watchdog stall và agent-done vào một "activity clock" có phân loại nguồn. Cấm: bỏ test của bất kỳ bên nào để cho xanh.
- **Rủi ro:** xem mục cuối.

## Hạng mục

### D1 — Sync upstream `puma2k/main` vào fork qua branch + PR nội bộ fork
- **Goal:** fork `main` chứa toàn bộ 121 commit của `puma2k/main@4559ea8b` (hoặc mới hơn tại thời điểm chạy) mà không mất thay đổi nào của fork.
- **Acceptance Criteria:**
  - Branch `sync/upstream-<yyyymmdd>` (hoặc work branch của run) tạo từ `origin/main`, chứa **merge commit** của `upstream/main` (`git merge --no-ff`), message ghi SHA upstream.
  - `git merge-base --is-ancestor upstream/main HEAD` trả 0.
  - Không còn marker `<<<<<<<`/`>>>>>>>` trong repo.
  - `gate_submit.go`: `readGateResultFrom` gọi `domain.ParseGateResult`; `domain.ParseGateResult` từ chối `route` khi decision ∉ {pass, human} với cùng message upstream; test mới trong `internal/domain/gate_result_test.go` cho rework+route → lỗi, pass+route → OK, human+route → OK.
  - `exec.go`: struct có cả `lastActivity time.Time` (upstream) và `lastOutput int64` (fork); `LastActivityTime()` đọc `lastOutput`; `TestLastActivityTime_ZeroBeforeAnyOutput` và test stall/idle của upstream đều pass; dùng `SOPDrainDeadline`; descendant tracker + `terminate()` giữ nguyên.
  - `go build ./...`, `go vet ./internal/runner/... ./internal/engine/... ./internal/domain/...`, `go test ./internal/domain/... ./internal/engine/... ./internal/runner/... ./internal/runtime/...` xanh (ghi rõ test nào flaky/skip do môi trường nếu có, kèm bằng chứng trên `upstream/main` cũng fail như vậy).
  - PR mở trong `QuyenTran93/LoopForge-fork` vào `main`, mô tả liệt kê SHA upstream, 2 conflict và cách giải; merge bằng **merge commit**.
- **Files:** `internal/engine/gate_submit.go`, `internal/runner/exec.go`, `internal/domain/gate_result.go`, `internal/domain/gate_result_test.go`, (nếu test cần chỉnh theo tên trường) `internal/runner/exec_test.go`, `internal/runner/agent_done.go`; cộng toàn bộ file đến từ merge upstream (không sửa tay).
- **Deps:** không.
- **Size:** M
- **Lane:** infra (repo sync) + backend (runner/engine/domain)
- **Architecture fit:** giữ `domain` là single source of truth cho gate contract; không đổi ngữ nghĩa stall watchdog của upstream.
- **Ngoài phạm vi:** wire agentDoneDetector; refactor exec loop.

### D2 — PR đóng góp fork `main` → `puma2k/LoopForge:main`
- **Goal:** upstream nhận 25 commit của fork (runner agent-done, proctree, issue dependency, plans) qua một PR cross-fork không conflict.
- **Acceptance Criteria:**
  - Chỉ mở sau khi D1 đã merge vào fork `main`.
  - Kiểm tra trước: `git merge-base --is-ancestor upstream/main origin/main` = 0 (nếu upstream có commit mới sau D1 → làm lại D1 trước).
  - PR `head=QuyenTran93:main`, `base=main` trên `puma2k/LoopForge`, mở qua GitHub REST API (`POST /repos/puma2k/LoopForge/pulls`); không có PR trùng đang mở (kiểm `GET /pulls?head=QuyenTran93:main&state=open` trước).
  - API `mergeable` = true (không conflict); diff PR chỉ gồm thay đổi của fork + merge commit sync (không kéo lại 121 commit upstream).
  - Mô tả PR: danh sách tính năng theo nhóm (runner agent-done D1/D2/D6/D7/D3, issue dependency D1, docs/plans, AGENTS.md), link PR fork #2–#9 và PR sync D1, ghi chú Q1 (docs/plans tiếng Việt có thể bỏ nếu upstream không muốn), cách test.
  - Không tự merge vào upstream (quyền của maintainer puma2k); nếu token không có quyền mở PR → gate `human` với hướng dẫn mở PR thủ công (URL compare `https://github.com/puma2k/LoopForge/compare/main...QuyenTran93:LoopForge-fork:main`).
- **Files:** không sửa file (chỉ thao tác GitHub).
- **Deps:** D1 merged.
- **Size:** S
- **Lane:** infra
- **Architecture fit:** fork = superset upstream → upstream chỉ cần review phần mới.
- **Ngoài phạm vi:** merge PR trên upstream; xử lý review feedback của puma2k (sẽ là issue mới nếu có).

## Rủi ro & nợ kỹ thuật

| Rủi ro | Giảm thiểu |
|---|---|
| Auto-merge "sạch" nhưng sai ngữ nghĩa (vd. upstream đổi chữ ký hàm mà code fork gọi: `CodeBuddySOPDrainDeadline`, `terminateProcessGroup`, `ProtocolObserver`) | Bắt buộc `go build ./...` + test các package runner/engine/domain/runtime trước khi mở PR |
| Mất rule `route` khi chọn bên fork | AC D1 có test riêng cho route |
| Hai trường activity gây nhầm lẫn | Tên khác nhau + comment; nợ ghi ở Architecture note, trigger = Item 3 |
| Upstream tiếp tục có commit trong lúc chạy | D2 kiểm `is-ancestor` trước khi mở PR; nếu lệch → sync lại |
| Test upstream vốn fail trên môi trường runner (Docker, MySQL, mạng) | So sánh với kết quả chạy cùng test trên `upstream/main` sạch; ghi bằng chứng vào PR |
| Token thiếu quyền cross-repo PR | D2 fallback `human` + URL compare |
| Fork `main` mang theo `AGENTS.md`/plans tiếng Việt lên upstream | Q1 ghi trong mô tả PR; upstream quyết |

## Liên quan (plan/proposal/PR trước)

- Plan `2026-12-08-runner-agent-done-finish` (active): nguồn các thay đổi runner trong fork; TODO Item-3 trong `exec.go` phải giữ nguyên khi giải conflict. Plan này không thay thế nó.
- Plan `2026-12-08-issue-dependencies` (active): nguồn `internal/domain/issue_dependency.go`; auto-merge với `internal/domain/issue.go` của upstream — build/test xác nhận.
- Fork PR #1 (`puma2k:main → QuyenTran93:main`, 2026-12-03): tiền lệ sync bằng merge commit; merge-base hiện tại `1fd2512e`.
- puma2k PR #32 (`sync/upstream-20261204`): tiền lệ đặt tên branch `sync/upstream-<yyyymmdd>` và ghi SHA upstream trong message.
