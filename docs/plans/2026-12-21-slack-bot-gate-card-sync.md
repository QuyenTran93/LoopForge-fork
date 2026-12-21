---
id: 2026-12-21-slack-bot-gate-card-sync
title: Kênh bot Slack + đồng bộ trạng thái thẻ human gate trên mọi kênh
status: active
parent_issue: issue-1797827355147780011 (#47)
plan_run: analysis-plan của requirement #47 (feature/requirement-47-20261221-0429; run id không lộ cho node)
supersedes:
---
# Kênh bot Slack + đồng bộ trạng thái thẻ human gate trên mọi kênh

## Bối cảnh & phân tích

### Mục tiêu & người dùng

- **Người duyệt gate** (thành viên project có quyền execute) nhận thẻ human gate trong IM và bấm nút. Họ cần thẻ **luôn phản ánh trạng thái thật**: gate đã được quyết ở chỗ khác thì nút biến mất và thẻ ghi *ai / cái gì* đã quyết. Hiện tại trên Feishu/DingTalk/WeCom họ chỉ biết khi bấm vào ("thẻ này không còn hiệu lực").
- **Owner project dùng schedule job tự duyệt** (aiSchedules + assistant gọi MCP `runs_approve`): job duyệt liên tục nên thẻ cũ phải tự đóng, nếu không kênh IM đầy thẻ "sống" giả.
- **Team dùng Slack**: hiện không có kênh. Cần ngang Discord: thông báo run, thẻ duyệt có nút, hội thoại, `/task`.

Thước đo thành công: (1) 100% thẻ action đã gửi (Discord/Feishu/DingTalk/Slack) chuyển sang trạng thái "đã xử lý" trong ≤ ~10 s sau khi gate đóng bằng bất kỳ đường nào (web, API/MCP, IM khác, job, engine); (2) Slack đi hết luồng R: bind → nhận thẻ → duyệt/retry/rework/cancel → thẻ cập nhật, không cần public endpoint.

### Hiện trạng (đã đọc code trên `origin/main`, 2026-12-21)

| Chủ đề | Vị trí | Hành vi |
|---|---|---|
| Kênh | `internal/domain/notification.go:103` | `wecom|feishu|dingtalk|discord`; `ChannelKind()` mặc định WeCom |
| Adapter | `internal/botinteraction/channel.go` | `Channel` (Verify/Connect), `Conn` (Reply), tùy chọn `PushSender`, `cardConn`, `progressConn`, `liveBotConfig` |
| Card | `push_card.go` (`PushCard`, `feishuCardJSON`, `dingtalkCardParams`, `deliverCard` qua `/v1.0/card/instances/createAndDeliver`), `discord_card.go`, `wecom_card.go` | Thẻ dựng từ `PushCardFor(delivery)` theo `ActionsForDelivery` |
| Enqueue thông báo | `repo/runs.go persistRun` → `NotificationsRepo.enqueueRunNotifications` **trong cùng transaction ghi run** (outbox theo `RunEvent`) | Mỗi event mới → `notification_deliveries` |
| Gửi | `notification/service.go ProcessOne` (ticker 2 s, `ClaimNotification` có lease → an toàn nhiều replica); `waitingNodeStale(run, item)` quyết thẻ còn hiệu lực (node `waiting_approval`, cùng `Attempt`/`ReworkCount`, run chưa terminal) | Nhắc chưa gửi thì `expired` |
| Sync thẻ | `httpapi/discord_approval_sync.go` | Chỉ Discord; gọi tay từ `runs.go` (approve/reject/retry/decline/cancel/resume/pass) và `bot_interactions.go:335`; dùng `RunNodeActionDeliveries` |
| Click thẻ | DingTalk `handleCardCallback` cập nhật thẻ trong callback (`updateCardDataByKey`); WeCom `aibot_respond_update_msg` cần `req_id` của callback; Feishu trả card trong response callback | Chỉ cập nhật thẻ được bấm |
| Actor | `domain.RunEvent{ID,RunID,NodeID,Type,Message,Timestamp}` | **Không có trường người quyết**; engine `Approve(runID,nodeID,humanContext,expected...)` chỉ nhận chuỗi ghi chú |
| Đường đóng gate không qua handler | `run_ops.go` RefreshSOP rewind (`run.rewound_for_refresh`), `Pause`, `run_preemption.go`/`run_priority.go` (`YieldRunAdmission`, `ReleaseParkedRunSlot` — **UPDATE trực tiếp**, không qua `persistRun`), `run_recovery.go`, hủy khi issue đóng | Không sync |

### Phạm vi

**Trong phạm vi**
1. Tầng sync thẻ gate chung (trigger ở tầng trạng thái run, không ở handler), interface `CardUpdater` cho từng kênh, ghi actor vào event, Discord chuyển sang tầng chung.
2. Feishu (PATCH message card), DingTalk (`PUT /v1.0/card/instances` + `updateCardDataByKey`) cài sửa thẻ; WeCom: ghi rõ giới hạn.
3. Kênh Slack: Socket Mode, bind `/link`, hội thoại (mention/DM, `/ask`), `/task`, push + nhắc + thread tiến độ, Block Kit card + modal + `chat.update`, trang cấu hình web, tài liệu.

**Ngoài phạm vi / non-goals**
- Slack Enterprise Grid, cài app đa workspace (OAuth distribution), Slack Connect; chỉ 1 workspace / 1 cấu hình như Discord 1 guild.
- Slack Events API qua HTTP (public endpoint) — chỉ Socket Mode.
- Đổi ngữ nghĩa duyệt/engine (`ActionsForDelivery`, `checkNodeExpectation` giữ nguyên).
- WeCom: không có API sửa thẻ chủ động (xem Quyết định Q4); tin nhắn bổ sung khi gate đóng ở chỗ khác là D5 (backlog).

### Domain model (phác)

- `NotificationDelivery` (đã có, bảng `notification_deliveries`): thêm **trạng thái thẻ**: `card_state` (`''` không phải thẻ action | `open` | `sync_pending` | `syncing` | `synced` | `sync_failed` | `unsupported`), `card_resolution` (JSON `GateCardResolution`), `card_attempts`, `card_lease_token`, `card_lease_until`, `card_synced_at`. Chủ sở hữu: `NotificationsRepo`.
- `GateCardResolution` (domain, mới): `Outcome` (`approved|reworked|retried|declined|passed|resumed|cancelled|rewound|superseded|finished`), `Actor RunActor`, `At`, `Summary` (đã bản địa hóa theo `run.ExecutionContext.Language`).
- `RunActor` (domain, mới, gắn vào `RunEvent.Actor` — JSON trong payload `run_events`, không cần cột): `Kind` (`user|automation|bot|engine`), `UserID`, `Name`, `Channel` (`web|api|mcp|wecom|feishu|dingtalk|discord|slack`), `SourceID` (schedule job / assistant task).
- `NotificationBot` (đã có): `Channel="slack"`; `TenantKey/TenantExpected` = Slack **Team ID** (khóa workspace như Guild ID Discord); `AllowedChannelIDs`, `DefaultWorkflowID`, `Shared` dùng lại trường Discord; secret = JSON `{"appToken":"xapp-…","botToken":"xoxb-…"}` mã hóa bằng keyring (`lf1:`).
- Liên kết người dùng Slack ↔ LoopForge: `bot_identities` hiện có (nonce, 15 phút, theo config), external id = Slack `user_id`.

### Giả định (cần implementer kiểm lại, không phải quyết định owner)

- A1. MCP `runs_approve` của schedule job đi qua `LocalInvoker` → HTTP router với user của token/cookie; phân biệt "job tự duyệt" bằng ngữ cảnh assistant (scheduled prompt / schedule job) đã có trong request context của lượt assistant. Nếu không có marker, D1 thêm marker vào context tại điểm gọi `LocalInvoker` trong `assistant_mcp.go` (không đổi API công khai). Không xác định được → actor `user` + `Channel=mcp`. **Kiểm sớm**: bước đầu tiên của D1 (xem D1 › Thứ tự làm).
- A2. Feishu: chỉ cập nhật được thẻ gửi kèm `config.update_multi=true` (thẻ chia sẻ) và trong hạn API cho phép (~14 ngày). Thẻ đã gửi trước D2 thiếu cờ → sync ghi `sync_failed` kèm lý do, không ảnh hưởng gì khác.
- A3. DingTalk: template thẻ hiện có đã có tham số trạng thái/ẩn nút mà `handleCardCallback` đang dùng → dùng lại cùng `cardParamMap` cho `PUT /v1.0/card/instances` với `outTrackId = dingtalkCardTrack(...)`.
- A4. Slack Socket Mode: `apps.connections.open` (app token `xapp-`, scope `connections:write`) → WSS; mỗi envelope phải ack `envelope_id`; server gửi `disconnect` để xoay kết nối. Interactivity (block_actions, view_submission) và slash command cũng đi qua Socket Mode. Không cần signing secret.

### Câu hỏi mở

Không có câu hỏi chặn. Các lựa chọn dưới đây là planner chốt mặc định (owner có thể đổi lúc duyệt plan): Q1–Q6 ở mục Quyết định.

## Quyết định (2026-12-21, planner chốt mặc định — chờ owner duyệt qua PR plan)

- **Q1. Trigger sync = outbox trong transaction ghi run + quét đối soát.** Trong `persistRun` (đã là chỗ enqueue thông báo), sau khi upsert node: lấy thẻ `card_state='open'` của run (index `(run_id, card_state)`, thường 0 dòng), đánh giá `domain.ActionCardStale(run, card)` (chuyển từ `notification.waitingNodeStale`, dùng chung); thẻ stale → `sync_pending` + `card_resolution` suy từ event mới nhất của node/run trong lần ghi này (có `Actor`), không có → `superseded`/`engine`. Thêm **quét đối soát** trong worker (mỗi ~60 s, giới hạn lô) cho các đường đổi trạng thái bằng UPDATE trực tiếp (`YieldRunAdmission`, `ReleaseParkedRunSlot`, recovery…) và mọi đường mới sau này. *Loại:* (a) gọi trong từng handler (đang có, dễ sót — chính là lỗ hổng 3); (b) hook `e.publish(runID)` in-memory (không bền, mất khi replica chết, không thấy thay đổi của replica khác); (c) chỉ quét định kỳ (trễ 60 s cho đường phổ biến).
- **Q2. Thực thi sync = worker trong `notification.Service`** (cùng tiến trình gửi thông báo, tôn trọng `AGENTFLOW_BOT_WORKERS_ENABLED`), claim bằng UPDATE có điều kiện + lease (`card_lease_token/until`) như `ClaimNotification` → an toàn nhiều replica; tối đa 3 lần thử, lỗi vĩnh viễn (4xx/hết hạn/thiếu quyền) → `sync_failed` ngay; best-effort, không bao giờ chặn hay rollback quyết định engine (lỗi chỉ log + ghi trạng thái thẻ).
- **Q3. Actor vào `RunEvent.Actor`**, truyền qua context: `engine.WithActor(ctx, domain.RunActor)`; các thao tác quyết định có biến thể `…Context` (đã có `RetryContext`, `ResumePausedContext`; thêm cho Approve/Reject/Pass/DeclineRetry/Cancel/RefreshSOP). Biến thể cũ giữ nguyên chữ ký, gọi `context.Background()` → actor `engine`. Handler HTTP lấy user từ `requestUserContextKey` (+ marker automation A1); IM lấy user đã bind + kênh; engine tự đóng (preempt/recovery/issue đóng) để `engine`. *Loại:* thêm tham số actor vào mọi chữ ký (phá nhiều call site/test); ghi actor sau khi quyết (race).
- **Q4. WeCom: không sửa thẻ chủ động.** API smart bot chỉ cho `aibot_respond_update_msg` gắn `req_id` của callback click (xem `wecom_card.go`), không có message id để sửa sau. Thẻ WeCom giữ `card_state='unsupported'`; click vào thẻ cũ vẫn bị từ chối như hiện tại. Ghi giới hạn trong `docs/im-channels.md`. Gửi tin nhắn văn bản bổ sung khi gate đóng nơi khác: D5 backlog (nice-to-have, có thể gây ồn).
- **Q5. Slack tự viết client Socket Mode tối thiểu trên `gorilla/websocket`** (đã có trong `go.mod`, cùng cách Discord Gateway viết tay ở `discord_protocol.go`) + gọi Web API bằng `net/http` (base URL cấu hình được để test bằng `httptest`). *Loại:* `github.com/slack-go/slack` (thêm phụ thuộc lớn, khó tiêm base URL vào socketmode để test, lệch mẫu Discord).
- **Q6. Slack credential = một secret JSON** `{appToken, botToken}` trong bảng credential hiện có (mã hóa keyring), UI hiển thị 2 ô mật khẩu ghép thành JSON; Verify gọi `auth.test` (bot token → `team_id`, `user_id` bot) và `apps.connections.open` (app token). Team ID khóa tự động khi khớp `tenantExpected` (như Guild ID). *Loại:* thêm bảng/cột credential thứ hai (migration + đổi `UsersRepo` không cần thiết).
- **Q7. Click trong IM không còn tự sửa thẻ ở handler** (`disableDiscordApprovalCards` bị xóa); quyết định từ IM cũng đi qua outbox → sync. Phản hồi tức thời cho người bấm giữ nguyên cơ chế từng kênh (Discord interaction response, DingTalk callback, Feishu callback response, Slack ack + `chat.update` trong D4) — nội dung thẻ cuối cùng do sync ghi (idempotent, cùng nội dung).

## Architecture note

**Hình dạng repo (đọc code, không giả định).** LoopForge là monolith Go: `internal/httpapi` (handler theo domain, gin) → `internal/engine` (quyết định run, ghi qua `RunsRepo`) → `internal/repo` (gorm/MySQL, Repo theo domain) ; `internal/notification` (worker gửi) + `internal/botinteraction` (adapter IM, kết nối dài, card) ; UI là SPA tĩnh `web/app/*.js` gọi REST `/api/*` (đã là **UI-only frontend + backend service riêng qua API contract**; không có Next.js, không đưa business vào frontend). Contract REST mô tả ở `docs/api/openapi.yaml`.

**Vị trí từng phần**
- *Domain* (`internal/domain`): `RunActor`, `GateCardResolution`, hằng `card_state`, `ActionCardStale(run, delivery)` (thuần, test được), `BotChannelSlack`.
- *Repo* (`NotificationsRepo` sở hữu cột thẻ; `RunsRepo.persistRun` chỉ gọi `r.notifications.markStaleActionCards(tx, run, newEvents)` qua con trỏ đã tiêm — đúng quy tắc AGENTS.md, không thêm method lên `Store`). Cột mới qua struct gorm (AutoMigrate) + `migrations/061_gate_card_state.sql` backfill `card_state='open'` cho thẻ action `sent` có `platform_message_id` trong 7 ngày gần nhất (idempotent). Không `ensureXxx`.
- *Worker* (`internal/notification/card_sync.go`): `SyncOne(ctx)` + `ReconcileOpenCards(ctx)`; tra bot → channel → `CardUpdater`.
- *Adapter* (`internal/botinteraction`): interface mới
  ```go
  // CardUpdater edits an already-sent action card to its resolved state.
  type CardUpdater interface {
      UpdateCard(ctx context.Context, bot domain.NotificationBot, cred Credential,
          delivery domain.NotificationDelivery, card *PushCard, res domain.GateCardResolution) CardUpdateResult
  }
  ```
  `CardUpdateResult{Outcome: updated|retryable|permanent|unsupported, SafeDetail}`. Mỗi kênh tự quyết payload (Discord PATCH tắt components; Feishu PATCH card không nút + dòng trạng thái; DingTalk `updateCardDataByKey`; Slack `chat.update` blocks không actions). `PushCard.Resolve(res)` dựng phiên bản "đã xử lý" dùng chung (thay `PushCard.Done`).
- *Handler*: `runsHandlers` bỏ mọi `syncDiscordApprovalAfterWeb`, chỉ gắn actor vào context; `/api/runs/:id/refresh-sop`, `/pause` không cần code sync riêng. Slack cấu hình dùng lại endpoint bot hiện có (`/api/projects/:id/notification-bots…`) với `channel=slack` — **không thêm endpoint mới**; OpenAPI chỉ mở rộng enum `channel` và mô tả secret JSON.
- *UI* (`web/app/bots.js`, `web/i18n-*.js`, `web/bot-bind.js`): thêm Slack vào `BOT_CHANNELS`, bước như Discord (Credentials → Workspace confirm → Target tùy chọn); trạng thái sync thẻ hiển thị ở bảng "发送记录"/delivery (cột trạng thái thẻ). Theo `design.md` (icon Harness UI, badge, form hiện có).

**Contract & tương thích**
- `RunEvent.Actor` là trường JSON `omitempty` → event cũ đọc được, client cũ bỏ qua.
- `NotificationDelivery` JSON thêm `cardState`, `cardResolution` (omitempty) — UI cũ bỏ qua.
- `channel` enum thêm `slack`; config Slack chỉ dùng được khi binary mới — bản cũ đọc `slack` thành WeCom qua `ChannelKind()` mặc định → **rủi ro rollback**: tài liệu yêu cầu tắt/xóa bot Slack trước khi hạ phiên bản (giống ghi chú rollback 036/037).
- Engine API: chỉ thêm biến thể `…Context`; chữ ký cũ giữ nguyên.

**Evolution path.** Ổn định: `CardUpdater`, `GateCardResolution`, `card_state`. Có thể đổi v2: hiển thị actor chi tiết hơn, sync thẻ "draft" (`bot_pending_drafts`) cùng cơ chế, kênh thứ 6 chỉ cần cài `Channel`+`PushSender`+`CardUpdater`.

**Reuse.** `PushCard`/`ActionsForDelivery`, `ClaimNotification` pattern lease, keyring `credcrypt`, `bot_identities` bind, `discord_task.go` semantics cho `/task` (D4 tách phần lõi channel-agnostic thay vì sao chép), `DiscordAllowed`/rate limiter → helper chung khi Slack cần (không nhân bản).

**Clean-code bar & nợ.** Không sao chép code Discord sang Slack: phần trùng (allowlist kênh, rate limit, chunk text, mask token, `/task` dispatch) được rút thành helper chung trong cùng Dn dùng nó. Nợ cho phép: quét đối soát dùng polling 60 s (trả nợ khi có bus sự kiện run bền); WeCom không sync (trả khi WeCom có API). Không nợ cấu trúc (không gọi sync trong handler nữa).

**Rủi ro kiến trúc**

| Rủi ro | Giảm thiểu |
|---|---|
| Thêm truy vấn vào `persistRun` (hot path, ghi telemetry thường xuyên) | Một SELECT theo index `(run_id, card_state)`; chỉ chạy khi lần ghi có event mới **hoặc** đổi status node/run; benchmark/test đếm truy vấn |
| Sync gọi API ngoài khi đang giữ transaction | Không: tx chỉ đổi `card_state`; gọi API ở worker ngoài tx |
| Nhiều replica cùng sửa một thẻ | Claim có điều kiện + lease; nội dung idempotent |
| Rate limit (Slack tier 3 `chat.update` ~50/phút, Discord 429) | Worker tôn trọng `Retry-After` → `retryable`, lô nhỏ, backoff |
| Lộ token trong log | Dùng `RedactDiscordSecrets`-kiểu helper chung cho `xoxb-/xapp-`; test log |
| Rollback binary sau khi có bot Slack | Tài liệu: tắt bot Slack trước khi hạ phiên bản |

## Hạng mục

### Checklist
| Dn | Tiêu đề | Size | Trạng thái | Lý do (bắt buộc nếu backlog/dropped) | Lý do tách (bắt buộc nếu S) | Deps |
|---|---|---|---|---|---|---|
| D1 | Tầng sync thẻ gate chung (outbox + worker + actor) và chuyển Discord sang dùng | L | todo | — | — | — |
| D2 | Feishu & DingTalk cài sửa thẻ; ghi giới hạn WeCom | M | todo | — | — | D1 |
| D3 | Kênh Slack nền: Socket Mode, credential, khóa workspace, bind, hội thoại, trang cấu hình, tài liệu | L | todo | — | — | D1 |
| D4 | Slack thông báo & thẻ duyệt: push/nhắc/thread, `/task`, Block Kit + modal, `chat.update` | L | todo | — | — | D1, D2, D3 |
| D5 | WeCom: tin nhắn bổ sung khi gate đóng ở nơi khác | S | backlog | tùy chọn / nice-to-have (có thể gây ồn kênh; owner quyết có muốn không) | Khác kênh, cần owner quyết trước | D1 |

Lý do tách D1/D2: thứ tự triển khai/migration bắt buộc — D2 cần cột `card_state` (migration 061), interface `CardUpdater` và worker của D1; gộp lại ước ~1500 dòng / ~35 file, quá rộng cho một lần review. D1 tự giao được (Discord + mọi trigger chạy end-to-end), D2 chỉ cài adapter theo kênh.

Lý do tách D3/D4: Slack ước ~2000 dòng (Discord tương đương: `channel_discord.go` 1112 + protocol 336 + card 178 + task 215 + test >1000), quá rộng cho một lần review; D3 tự giao được (bot chat/bind chạy độc lập), D4 tiêu thụ tầng sync D1. D4 phụ thuộc D2 chỉ để tuần tự hóa sửa chung `docs/im-channels.md`, `internal/botinteraction/push_card.go`.

### D1 — Tầng sync thẻ gate chung (outbox + worker + actor) và chuyển Discord sang dùng
- Trạng thái: todo
- **Goal**: Mọi thẻ action đã gửi tự chuyển trạng thái "đã xử lý" khi gate đóng ở bất kỳ đâu; trigger nằm ở tầng ghi run, không ở handler; thẻ ghi ai/cái gì đã quyết. Discord là kênh đầu tiên dùng tầng mới.
- **Acceptance Criteria**
  1. Khi thẻ Discord `waiting` đã gửi và gate được quyết qua: web approve/reject/retry/pass/decline/cancel/resume, MCP `runs_approve` (LocalInvoker), click IM, `refresh-sop` (rewind), `pause`, yield do priority urgent, recovery/hủy do issue đóng → delivery chuyển `card_state` `open → sync_pending → synced` và có đúng 1 lần gọi PATCH Discord với components tắt + dòng trạng thái.
  2. Dòng trạng thái thẻ chứa outcome và actor: user (tên hiển thị + kênh), "automation" (schedule job/assistant task, kèm tên job nếu có), hoặc "LoopForge" (engine). Ngôn ngữ theo `run.ExecutionContext.Language`.
  3. Lỗi Discord (5xx/timeout) → retry tối đa 3 lần với backoff; 4xx/`Unknown Message` → `sync_failed` ngay; quyết định engine không bị ảnh hưởng (API trả 200 dù sync lỗi).
  4. Hai worker đồng thời (mô phỏng 2 replica) chỉ gọi PATCH một lần cho cùng một thẻ; lease hết hạn thì worker khác nhận lại.
  5. Đường đổi trạng thái bằng UPDATE trực tiếp (không qua `persistRun`) được quét đối soát bắt trong ≤ 1 chu kỳ (mặc định 60 s, cấu hình được trong test).
  6. `grep syncDiscordApprovalAfterWeb|disableDiscordApprovalCards` không còn kết quả; `internal/httpapi/discord_approval_sync.go` bị xóa.
  7. Thẻ của kênh chưa có `CardUpdater` (Feishu/DingTalk trước D2, WeCom) → `card_state='unsupported'` khi gửi, không vào hàng đợi sync.
  8. Ghi run không có event mới và không đổi status node/run không phát sinh truy vấn thẻ (test đếm truy vấn hoặc stub).
- **Files**
  - `internal/domain/run.go` (`RunActor`, `RunEvent.Actor`), `internal/domain/notification.go` (cột thẻ trên `NotificationDelivery`, `GateCardResolution`, hằng `CardState*`), `internal/domain/notification_card.go` (mới: `ActionCardStale`, map event→outcome)
  - `internal/engine/run_events.go`, `internal/engine/run_ops.go`, `internal/engine/bot_control.go`, `internal/engine/actor.go` (mới: `WithActor`/`actorFrom`)
  - `internal/repo/runs.go` (`persistRun` gọi hook), `internal/repo/notifications.go` (`markStaleActionCards`, `ClaimCardSync`, `FinishCardSync`, `OpenActionCardsForReconcile`, set `open/unsupported` khi `FinishNotification` sent; bỏ `RunNodeActionDeliveries` nếu hết dùng), `migrations/061_gate_card_state.sql`
  - `internal/notification/service.go` (dùng `domain.ActionCardStale`, khởi động loop sync), `internal/notification/card_sync.go` (mới), `internal/notification/card_sync_test.go`
  - `internal/botinteraction/channel.go` (`CardUpdater`, `CardUpdateResult`), `internal/botinteraction/push_card.go` (`PushCard.Resolve`), `internal/botinteraction/card_status.go` (mới: text trạng thái i18n), `internal/botinteraction/discord_card.go` (Discord `UpdateCard`), `internal/botinteraction/channel_discord.go` (đăng ký capability)
  - `internal/httpapi/discord_approval_sync.go` (xóa), `internal/httpapi/runs.go` (bỏ sync, gắn actor), `internal/httpapi/run_refresh_sop.go` (actor), `internal/httpapi/bot_interactions.go` (bỏ `disableDiscordApprovalCards`, actor bot), `internal/httpapi/assistant_mcp.go` (marker automation, A1)
  - `docs/api/openapi.yaml` (`RunEvent.actor`, `NotificationDelivery.cardState/cardResolution`)
  - Test: `internal/domain/notification_card_test.go`, `internal/repo/notifications_card_test.go`, `internal/engine/actor_test.go`, `internal/httpapi/gate_card_sync_test.go`, cập nhật `internal/botinteraction/discord_card_test.go`
- **Cách làm chính**
  - `domain.ActionCardStale(run, d)` = logic `waitingNodeStale` hiện tại, áp cho `event_type in (waiting, failed)` (failed: stale khi node không còn `failed` hoặc attempt đổi). `notification.waitingNodeStale` gọi hàm này.
  - `NotificationsRepo.markStaleActionCards(tx, run, newEvents []RunEvent, statusChanged bool)`: chỉ chạy khi `len(newEvents)>0 || statusChanged`; `SELECT … WHERE run_id=? AND card_state='open'`; với thẻ stale: `UPDATE … SET card_state='sync_pending', card_resolution=? WHERE id=? AND card_state='open'`. Resolution: event mới nhất (trong `newEvents`, cùng node hoặc run-level) map qua bảng `gate.approved→approved`, `gate.rejected→reworked`, `node.retry_requested→retried`, `node.passed→passed`, `agent.turns.declined→declined`, `run.cancelled→cancelled`, `run.rewound_for_refresh→rewound`, `run.succeeded/failed→finished`, khác → `superseded`; actor lấy `event.Actor`, rỗng → `engine`.
  - `statusChanged` tính trong `persistRun` từ `current.Status != run.Status` và so status/attempt node với `run_nodes` đã đọc (đọc thêm 1 SELECT `node_id,status,attempt` chỉ khi run có thẻ open — hoặc dùng cột đã có; implementer chọn cách rẻ nhất, AC8 kiểm).
  - Worker: `card_sync.go` `SyncOne` claim `sync_pending` (hoặc `syncing` hết lease) → tải run/bot/cred → `PushCardFor(delivery)` → `card.Resolve(res)` → `CardUpdater.UpdateCard` → `FinishCardSync`. `ReconcileOpenCards` mỗi 60 s: lô 100 thẻ `open` cũ nhất trong 7 ngày, `RunState` + `ActionCardStale` → `sync_pending` (resolution `superseded`/`engine` nếu không suy được từ event cuối).
  - Actor: `engine.WithActor(ctx, a)`; `e.event` không đổi chữ ký — các op `…Context` đặt actor vào biến cục bộ và gắn vào event quyết định. HTTP: middleware/handler lấy `requestUserContextKey` → `RunActor{Kind:user, Channel: web|api|mcp}`; assistant MCP hop có scheduled marker → `Kind: automation, SourceID`.
- **Test cần có**: unit `ActionCardStale` (bảng trường hợp); unit map event→resolution; repo test (MySQL test harness `OpenTest`) `markStaleActionCards` + claim/lease 2 worker; httpapi test end-to-end với Discord API giả (`httptest`, base URL tiêm): web approve, MCP `runs_approve` qua `LocalInvoker`, click IM, `refresh-sop`, `pause`, `cancel`, yield (`YieldRunAdmission` → đối soát), recovery; test lỗi 5xx/404 Discord; test đếm truy vấn hot path; không gọi mạng thật.
- **Deps**: — | **Size**: L (~900 dòng) | **Lane**: backend + contract
- **Ngưỡng tách khi implement**: nếu diff D1 vượt ~1000 dòng, tách MR tại ranh giới tự nhiên: (D1a) migration 061 + domain/repo outbox + worker + Discord `UpdateCard` + bỏ sync trong handler; (D1b) actor (`RunEvent.Actor`, `WithActor`, marker automation) + đối soát 60 s + test yield/recovery. Ghi lại vào plan khi tách.
- **Thứ tự làm**: kiểm A1 (marker job tự duyệt trong context `LocalInvoker`) đầu tiên, trước khi viết card text; kết quả (có marker sẵn / thêm marker / fallback `user`+`(MCP)`) ghi vào mô tả MR.
- **Architecture fit**: outbox trong tx `persistRun` cùng chỗ enqueue thông báo; worker trong `notification.Service`; Repo theo domain (`NotificationsRepo` sở hữu cột thẻ, `RunsRepo` gọi qua con trỏ đã tiêm).
- **Ngoài phạm vi**: Feishu/DingTalk `UpdateCard` (D2); Slack (D3/D4); WeCom (Q4/D5); UI hiển thị `cardState` (D2 thêm cột vào bảng delivery web).

### D2 — Feishu & DingTalk cài sửa thẻ; ghi giới hạn WeCom
- Trạng thái: todo
- **Goal**: Thẻ action Feishu và DingTalk đã gửi được tầng sync D1 sửa tại chỗ (ẩn nút, hiện kết quả + actor); WeCom được ghi rõ là không hỗ trợ; quản trị thấy trạng thái sync trên trang bot.
- **Acceptance Criteria**
  1. Thẻ Feishu gửi mới có `config.update_multi=true`; khi sync, gọi `PATCH /open-apis/im/v1/messages/{message_id}` với card đã resolve (không còn `action` element, có dòng trạng thái) → `synced`. Mã lỗi "không cho phép cập nhật"/quá hạn → `sync_failed` kèm `SafeDetail`, không retry.
  2. Thẻ DingTalk khi sync gọi `PUT /v1.0/card/instances` với `outTrackId` của delivery, `cardParamMap` ẩn nút + trạng thái, `cardUpdateOptions.updateCardDataByKey=true` → `synced`; token hết hạn được làm mới một lần rồi thử lại.
  3. Callback click hiện có (Feishu/DingTalk) vẫn cập nhật ngay thẻ được bấm; sau đó sync không tạo trạng thái mâu thuẫn (nội dung trùng khớp, idempotent).
  4. Thẻ WeCom ghi `card_state='unsupported'`; `docs/im-channels.md` có mục "Đồng bộ thẻ gate" nêu bảng khả năng từng kênh và giới hạn WeCom (Q4), Feishu (thẻ cũ trước bản này, hạn cập nhật).
  5. Trang bot (`web/app/bots.js`, danh sách gửi) hiển thị badge trạng thái thẻ (`open/synced/sync_failed/unsupported`) cho delivery action, đúng `design.md` (badge/token hiện có), có i18n en/vi.
- **Files**: `internal/botinteraction/push_card.go` (`update_multi`, `feishuCardObject` bản resolve, `dingtalkCardParams` bản resolve), `internal/botinteraction/card_update_feishu.go` (mới), `internal/botinteraction/card_update_dingtalk.go` (mới), `internal/botinteraction/channel_feishu.go`, `internal/botinteraction/channel_dingtalk.go` (đăng ký `CardUpdater`, dùng chung builder tham số với `handleCardCallback`), test `internal/botinteraction/card_update_feishu_test.go`, `card_update_dingtalk_test.go`, cập nhật `push_card_test.go`; `web/app/bots.js`, `web/i18n-en.js`, `web/i18n-vi.js`, `webtest/tests/bots-card-state.test.mjs` (mới); `docs/im-channels.md`.
- **Cách làm chính**: Feishu dùng SDK `larksuite/oapi-sdk-go` `Im.Message.Patch` (đã có client trong `channel_feishu.go`/`push.go`); DingTalk dùng HTTP như `deliverCard` (base URL tiêm). Phân loại lỗi → `CardUpdateResult` theo mẫu `classifyDingTalkCard`.
- **Test cần có**: httptest server giả Feishu/DingTalk: thành công, lỗi vĩnh viễn, lỗi tạm thời, token refresh; snapshot JSON card resolve; webtest badge.
- **Deps**: D1 | **Size**: M (~600 dòng) | **Lane**: backend + ui + docs
- **Architecture fit**: chỉ thêm adapter cài `CardUpdater`; không đổi tầng sync.
- **Ngoài phạm vi**: Slack (D4); tin bổ sung WeCom (D5).

### D3 — Kênh Slack nền: Socket Mode, credential, khóa workspace, bind, hội thoại, trang cấu hình, tài liệu
- Trạng thái: todo
- **Goal**: Admin cấu hình được bot Slack trên web; bot kết nối Socket Mode, khóa workspace, người dùng `/link` để bind tài khoản LoopForge và hỏi đáp (mention/DM/`/ask`) với quyền của chính họ.
- **Acceptance Criteria**
  1. `domain.BotChannelSlack="slack"`; `ChannelKind()` trả `slack`; validate bot (`httpapi/notifications.go`) chấp nhận Slack với secret JSON `{appToken, botToken}` (prefix `xapp-`/`xoxb-`), Team ID bắt buộc khi tạo; secret lưu mã hóa (`lf1:`), API trả `secretConfigured` + hint đã mask, không bao giờ trả token.
  2. Verify: `auth.test` (bot token) trả `team_id` khớp Team ID → ok; sai token / sai team → lỗi rõ ràng (không lộ token); `apps.connections.open` (app token) thành công.
  3. Kết nối: mở WSS từ `apps.connections.open`, ack mọi envelope trong < 3 s, xử lý `hello`/`disconnect` (mở kết nối mới trước khi đóng cũ), reconnect có backoff; tuân thủ lease/epoch nhận kết nối hiện có (chỉ một replica giữ kết nối mỗi config).
  4. Event đầu tiên từ Team ID khớp → `tenantState=locked`; khác → `conflict`, ngừng xử lý.
  5. `/link` (slash command) và DM "link" → trả link bind `bot-bind.html`; xác nhận trên web + `/link <code>` → bind `bot_identities` (external id = Slack user id); người chưa bind nhận hướng dẫn; `AllowedChannelIDs` giới hạn kênh.
  6. Mention `@bot` trong kênh, DM, `/ask <câu hỏi>` → trả lời bằng assistant với credential/quyền của user đã bind (cùng đường `generateBotReply`/`botExecutionUser`), trả lời trong thread của tin gốc; text dài được chia khối theo giới hạn Slack.
  7. Trang cấu hình web: Slack trong `BOT_CHANNELS` (App-level token, Bot token, Team ID, kênh cho phép, default SOP, shared), các bước Credentials → Workspace → Target tùy chọn; i18n en/vi; theo `design.md`.
  8. `docs/slack-bot.md` (tạo Slack app, bật Socket Mode, scopes: `connections:write`, `app_mentions:read`, `chat:write`, `commands`, `im:history`, `im:write`, `channels:read`, `groups:read`, `users:read`; slash commands; cài vào workspace; bảo mật & rollback).
  9. Log không chứa `xoxb-`/`xapp-` (test).
- **Files**: `internal/domain/notification.go`, `internal/botinteraction/channel_slack.go` (mới), `internal/botinteraction/slack_protocol.go` (mới: envelope, event/command parse, chunk, mask), `internal/botinteraction/slack_api.go` (mới: client Web API, base URL tiêm), `internal/botinteraction/im_common.go` (mới: rút allowlist/rate limit/chunk/mask dùng chung Discord+Slack), `internal/botinteraction/discord_protocol.go` (dùng helper chung), `internal/botinteraction/service.go` (đăng ký channel), `internal/httpapi/notifications.go` (validate Slack), `internal/httpapi/bot_identities.go` (metadata Slack), `internal/httpapi/bot_interactions.go` (tên kênh/sender Slack), `internal/repo/bot_identities.go` (nếu cần nhánh channel), `web/app/bots.js`, `web/bot-bind.js`, `web/i18n-en.js`, `web/i18n-vi.js`, `webtest/tests/bots-slack.test.mjs` (mới), `docs/slack-bot.md` (mới), `docs/api/openapi.yaml` (enum `slack`); test `internal/botinteraction/channel_slack_test.go`, `slack_protocol_test.go`.
- **Cách làm chính**: mẫu `channel_discord.go` (Gateway) → `slackChannel{api, wsDialer}` cài `Channel`/`Conn`/`liveBotConfig`; inbound chuyển thành `InboundEvent` hiện có (`MsgType` text / command). Test bằng `httptest` + websocket server giả.
- **Test cần có**: Socket Mode giả (hello, events_api app_mention, slash_commands, disconnect, ack timing), verify ok/sai team/sai token, bind, allowlist, chunk, redaction, webtest form Slack.
- **Deps**: D1 (sửa chung `domain/notification.go`, `notification/service.go`) | **Size**: L (~1000 dòng) | **Lane**: backend + ui + docs
- **Architecture fit**: adapter mới sau interface `Channel`; dùng lại bind/credential/assistant; không endpoint mới.
- **Ngoài phạm vi**: push/nhắc/thread tiến độ, `/task`, thẻ duyệt Block Kit, `CardUpdater` Slack, mục Slack trong `docs/im-channels.md` (D4).

### D4 — Slack thông báo & thẻ duyệt: push/nhắc/thread, `/task`, Block Kit + modal, `chat.update`
- Trạng thái: todo
- **Goal**: Slack nhận thông báo run và thẻ human gate có nút như Discord; quyết định từ Slack đi qua engine với quyền execute của user đã bind; thẻ Slack được tầng sync D1 cập nhật.
- **Acceptance Criteria**
  1. `PushSender` Slack: `chat.postMessage` tới Target (kênh hoặc DM `conversations.open` của user đã bind) và tới ChatOrigin (`/task` thread); `PlatformMessageID` lưu `"<channel>:<ts>"`; nhắc nhở (`waiting_reminder`) và cập nhật tiến độ gửi vào thread (`thread_ts`) của tin gốc run.
  2. Thẻ action Block Kit theo `ActionsForDelivery`: Approve / Retry (mở modal `views.open` nhập ghi chú, submit → retry kèm note) / Rework / Cancel (+ Pass/Decline/Resume khi delivery có); `action_id`/`value` mã hóa `action + deliveryID` như `EncodeDiscordCardCustomID`.
  3. Click: ack trong 3 s; kiểm tra bind + quyền execute project (`requireRunNodeApprover`-tương đương trong `botExecutionUser`) + `NodeExpectation`; người không có quyền nhận ephemeral message, thẻ không đổi; thẻ hết hiệu lực → ephemeral "không còn hiệu lực".
  4. Slack cài `CardUpdater`: `chat.update` (channel, ts) với blocks không actions + context trạng thái/actor → `synced`; `message_not_found`/`cant_update_message` → `sync_failed`; `ratelimited` tôn trọng `Retry-After`.
  5. `/task <mô tả>` tạo issue/dispatch LOOP theo cùng ngữ nghĩa Discord (kênh → SOP map / `DefaultWorkflowID` / SOP mặc định project), mở thread tiến độ; phần lõi `/task` được rút khỏi `discord_task.go` thành helper channel-agnostic dùng chung.
  6. `docs/im-channels.md` thêm Slack vào danh sách kênh và bảng khả năng sync thẻ; `docs/slack-bot.md` thêm mục thông báo/duyệt/`/task`.
  7. E2E giả lập: gate waiting → thẻ Slack → duyệt trên web → `chat.update` được gọi đúng một lần với trạng thái "Approved by <user> (web)".
- **Files**: `internal/botinteraction/slack_card.go` (mới), `internal/botinteraction/slack_push.go` (mới), `internal/botinteraction/channel_slack.go` (interactivity, modal), `internal/botinteraction/push_card.go` (nếu cần hook chung), `internal/notification/service.go` (`pushChannel` gồm Slack), `internal/notification/push.go`, `internal/httpapi/discord_task.go` → `internal/httpapi/im_task.go` (lõi chung) + gọi từ Slack, `internal/httpapi/bot_interactions.go` (action Slack), `docs/im-channels.md`, `docs/slack-bot.md`; test `internal/botinteraction/slack_card_test.go`, `slack_push_test.go`, `internal/httpapi/im_task_test.go`, `internal/notification/card_sync_slack_test.go`.
- **Cách làm chính**: khuôn `discord_card.go` → `slackCardBlocks(card *PushCard)`; interactivity `block_actions`/`view_submission` qua Socket Mode biến thành `InboundEvent{MsgType: card_action}` như Discord/DingTalk để dùng chung `bot_interactions` action switch.
- **Test cần có**: snapshot Block Kit cho từng tổ hợp action; modal submit; quyền/không bind/thẻ cũ; push + thread; `chat.update` thành công/lỗi/ratelimit; `/task` dùng chung với Discord (test Discord cũ vẫn xanh); không gọi Slack thật.
- **Deps**: D1, D2 (tuần tự hóa sửa chung `push_card.go`, `docs/im-channels.md`), D3 | **Size**: L (~1000 dòng) | **Lane**: backend + docs
- **Architecture fit**: chỉ thêm `PushSender` + `CardUpdater` + inbound card action cho adapter Slack; tầng sync/engine không đổi.
- **Ngoài phạm vi**: WeCom (D5); Slack Enterprise Grid/OAuth distribution (non-goal).

### D5 — WeCom: tin nhắn bổ sung khi gate đóng ở nơi khác
- Trạng thái: backlog — tùy chọn / nice-to-have; WeCom không sửa được thẻ chủ động (Q4), gửi thêm tin văn bản có thể gây ồn kênh → cần owner quyết có muốn không.
- **Goal**: Với thẻ WeCom `unsupported`, khi gate đóng ở nơi khác gửi một tin ngắn `aibot_send_msg` vào cùng chat ("Gate X đã được <actor> <outcome>").
- **Acceptance Criteria**: bật/tắt theo bot (mặc định tắt); chỉ gửi một lần mỗi thẻ; không gửi khi chính thẻ đó được bấm trên WeCom.
- **Files**: `internal/botinteraction/channel_wecom.go`, `internal/botinteraction/wecom_card.go`, `internal/notification/card_sync.go`, `internal/domain/notification.go`, `web/app/bots.js`, `docs/im-channels.md`.
- **Cách làm chính**: WeCom cài `CardUpdater` trả `updated` bằng cách gửi tin bổ sung khi cờ bật.
- **Test cần có**: unit gửi một lần / cờ tắt / thẻ tự bấm.
- **Deps**: D1 | **Size**: S | **Lane**: backend | **Architecture fit**: chỉ adapter WeCom.
- **Ngoài phạm vi**: các kênh khác.

## Rủi ro & nợ kỹ thuật

- **Hot path `persistRun`**: thêm truy vấn khi có event mới — giới hạn bằng điều kiện + index; AC8 của D1 kiểm.
- **Đối soát polling 60 s** cho đường UPDATE trực tiếp: nợ có chủ đích; trả khi có bus sự kiện run bền.
- **Feishu thẻ cũ / hạn cập nhật**: thẻ gửi trước D2 không cập nhật được → `sync_failed` có lý do; chấp nhận.
- **Rollback binary với bot Slack**: bản cũ hiểu `slack` thành WeCom → tài liệu bắt buộc tắt bot Slack trước khi hạ phiên bản.
- **Rate limit Slack/Discord** khi job duyệt hàng loạt: lô nhỏ, tôn trọng `Retry-After`.
- **Actor automation (A1)**: nếu không có marker đáng tin trong context, hiển thị user của token + "(MCP)" — vẫn đúng, kém chi tiết hơn.
- **Trùng code Discord/Slack**: bắt buộc rút helper chung trong D3/D4 (review chặn sao chép).

## Liên quan (plan/proposal/PR trước)

- `docs/proposals/enterprise-im.md` — kiến trúc IM (channel adapter, lease/epoch nhận kết nối, credential keyring, bind 2 bước); plan này tái dùng nguyên các quyết định đó.
- `docs/discord-bot.md`, `docs/im-channels.md` — khuôn Discord (Gateway, không Interactions endpoint) là lý do Slack dùng Socket Mode.
- `2026-12-15-refresh-sop-rewind` — event `run.rewound_for_refresh` là một đường đóng gate D1 phải bắt.
- `2026-12-19-urgent-issue-priority` — yield/`ReleaseParkedRunSlot` cập nhật run bằng UPDATE trực tiếp → lý do cần quét đối soát.
- `2026-12-10-schedule-prerequisite-promotion-rerun` — schedule job tự duyệt gate qua MCP là ngữ cảnh actor "automation".
