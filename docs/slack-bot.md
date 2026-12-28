# Slack Bot (Socket Mode)

Hướng dẫn cấu hình kênh Slack cho LoopForge. Platform dùng **Socket Mode** qua client WebSocket tự viết trên `gorilla/websocket` (có sẵn trong `go.mod`) và gọi Web API bằng `net/http`; **không** dùng `github.com/slack-go/slack`, **không** cần Request URL công khai hay Signing Secret.

## English summary

1. At [api.slack.com/apps](https://api.slack.com/apps) create an app **From scratch** in your workspace. Note the **App ID** (Basic Information).
2. **Socket Mode** → enable. Generate an **App-level token** with scope `connections:write` (starts with `xapp-`).
3. **OAuth & Permissions** → Bot Token Scopes: `connections:write` is on the app-level token; add `app_mentions:read`, `chat:write`, `commands`, `im:history`, `im:write`, `channels:read`, `groups:read`, `users:read`.
4. **Event Subscriptions** → enable; bot events `app_mention` and `message.im`. **App Home** → enable the Messages tab and allow users to send messages. **Interactivity & Shortcuts** → enable (no Request URL in Socket Mode) so approval buttons and the retry modal reach the bot.
5. **Slash Commands** → create `/ask`, `/task` and `/link` (no Request URL is needed in Socket Mode).
6. **Install to Workspace**; copy the **Bot User OAuth Token** (starts with `xoxb-`) and the workspace **Team ID** (starts with `T`).
7. In LoopForge → Project → Bots → New → channel **Slack**: App ID, App-level token, Bot token, Team ID; optional allowed channel IDs, default SOP, sharing.
8. Users run `/link` (or DM the bot `link`) to bind their LoopForge account, then mention the bot, DM it, run `/ask <question>`, or `/task <description>` to create a requirement and start its SOP.
9. Notifications: in step 3 pick a bound member (DM via `conversations.open`) as the recipient; a channel (`C…`/`G…`, the bot must be invited) is set by saving the bot with `targetId` = the channel ID through the Bots API. A trial message is sent first in both cases. Waiting/failed gates arrive as Block Kit cards with buttons; reminders and progress go into the thread of the run's first message. When the gate is decided anywhere (web, API, Slack), the card is edited with `chat.update` (§9).

Tokens are never returned by the API; responses carry `secretConfigured` and a masked `secretHint` (`App ••••abcd · Bot ••••wxyz`). **Disable or delete Slack bots before downgrading** to a release without Slack (see §7).

## 1. Tạo Slack app

1. Mở [api.slack.com/apps](https://api.slack.com/apps) → **Create New App** → **From scratch**, chọn workspace.
2. **Basic Information** → ghi lại **App ID** (bắt đầu bằng `A`).
3. **Socket Mode** → bật **Enable Socket Mode**. Slack yêu cầu tạo **App-level token**: đặt tên tùy ý, scope `connections:write`. Token này bắt đầu bằng `xapp-` (xem lại ở Basic Information → App-Level Tokens).

## 2. Quyền (OAuth scopes)

**OAuth & Permissions → Scopes → Bot Token Scopes**:

| Scope | Dùng để |
| --- | --- |
| `connections:write` | (trên App-level token) mở kết nối Socket Mode qua `apps.connections.open` |
| `app_mentions:read` | nhận sự kiện `app_mention` khi có người @Bot trong kênh |
| `chat:write` | trả lời bằng `chat.postMessage` trong thread của tin gốc; gửi thông báo, thẻ duyệt; sửa thẻ bằng `chat.update` |
| `commands` | nhận slash command `/ask`, `/task`, `/link` |
| `im:history` | nhận tin nhắn riêng (`message.im`) |
| `im:write` | mở DM với thành viên đã liên kết (`conversations.open`) để gửi thông báo |
| `channels:read` | đọc thông tin kênh công khai (danh sách kênh cho phép) |
| `groups:read` | đọc thông tin kênh riêng tư mà bot được mời |
| `users:read` | `bots.info` khi Verify để đối chiếu App ID với Bot token |

## 3. Sự kiện, App Home và slash command

1. **Event Subscriptions** → **Enable Events** (Socket Mode không cần Request URL) → **Subscribe to bot events**: `app_mention`, `message.im`.
2. **App Home** → **Show Tabs** → bật **Messages Tab** và chọn **Allow users to send Slash commands and messages from the messages tab**.
3. **Slash Commands** → tạo ba lệnh (để trống Request URL):

| Lệnh | Mô tả gợi ý | Gợi ý tham số |
| --- | --- | --- |
| `/ask` | Hỏi LoopForge bot | `<câu hỏi>` |
| `/task` | Tạo requirement và chạy SOP | `<mô tả>` |
| `/link` | Liên kết tài khoản LoopForge | `[mã xác nhận]` |

Tên lệnh phải đúng `/ask`, `/task` và `/link`; lệnh khác được ack và trả về hướng dẫn, không xử lý.
4. **Interactivity & Shortcuts** → bật **Interactivity** (Socket Mode không cần Request URL). Thiếu bước này thì bấm nút trên thẻ duyệt sẽ báo lỗi phía Slack và không đến được bot.

## 4. Cài vào workspace

1. **OAuth & Permissions** → **Install to Workspace** → Allow.
2. Sao chép **Bot User OAuth Token** (bắt đầu bằng `xoxb-`).
3. **Team ID** của workspace (bắt đầu bằng `T`): xem trong đường dẫn `app.slack.com/client/T…/…` hoặc kết quả `auth.test`.
4. Mời bot vào các kênh cần dùng: `/invite @tên-bot`.

## 5. Cấu hình trên LoopForge

Dự án → **Bots** → **Thêm** → kênh **Slack**. Ba bước: **Thông tin xác thực → Xác nhận không gian làm việc → Người nhận thông báo (tùy chọn)**.

| Trường | Bắt buộc | Ghi chú |
| --- | --- | --- |
| App ID | Có | `A…`; không đổi được sau khi tạo. Mọi sự kiện phải mang `api_app_id` này |
| App-level token | Có khi tạo | `xapp-…`, scope `connections:write` |
| Bot token | Có khi tạo | `xoxb-…`. Hai token được ghép thành một secret JSON `{"appToken","botToken"}` và lưu mã hóa (`lf1:`); để trống cả hai khi sửa để giữ nguyên, thay thì phải điền cả hai |
| Team ID | Có khi tạo | `T…`; khóa workspace như Guild ID của Discord |
| Kênh cho phép | Không | ID kênh `C…`/`G…`, tối đa 50; trống = mọi kênh. Tin nhắn riêng luôn được phép |
| Default SOP | Không | Workflow ID mặc định cho `/task` (sau map kênh → SOP nếu có; trống thì dùng SOP mặc định của dự án) |
| Map kênh → SOP | Không | Chỉ qua API (`channelWorkflowIds`, ví dụ `{"C0123ABC": "<workflowId>"}`), tối đa 50; ID kênh dạng `C…`/`G…`. `/task` trong kênh có map dùng SOP đó trước Default SOP |
| Chia sẻ | Không | Cho dự án khác chọn bot này khi cấu hình thông báo LOOP |
| Quyền thực thi | — | Chỉ đọc hoặc xác nhận trên web. `/task` cần “xác nhận trên web” (tạo bản nháp, người gọi xác nhận trên trang rồi requirement mới được tạo/chạy); chỉ đọc thì `/task` bị từ chối |

**Verify khi lưu** (trước khi lưu bất cứ gì):
- `auth.test` với Bot token → `team_id` phải trùng Team ID đã điền, nếu không: *“the Bot token belongs to workspace T…, not the entered Team ID T…”*;
- `bots.info` (nếu có `users:read`) → App ID phải khớp;
- `apps.connections.open` với App-level token phải thành công (Socket Mode đã bật, đúng scope).

Lỗi trả về mã lỗi của Slack (`invalid_auth`, `not_allowed_token_type`…), không bao giờ chứa token.

**Khóa workspace**: sự kiện đầu tiên có Team ID khớp sẽ tự chuyển trạng thái sang `locked` (sự kiện đó vẫn được xử lý). Sự kiện từ workspace khác chuyển sang `conflict` và ngừng xử lý; sửa Team ID ở bước 1 hoặc bấm **Phát hiện lại**.

**Người nhận thông báo** (bước 3): chọn một thành viên đã liên kết trong danh sách (thông báo đi vào DM với bot, mở bằng `conversations.open`). Muốn gửi vào một kênh, lưu bot qua Bots API với `targetId` = ID kênh `C…`/`G…` (bot phải được mời vào kênh); kênh đã xác minh hiện trong danh sách ở bước 3. Platform gửi một tin thử trước khi lưu; gửi thử thất bại thì không lưu. Platform không đọc danh sách kênh, nên không cần thêm scope cho bước này. Chi tiết ở §9.

## 6. Dùng trong Slack

| Thao tác | Kết quả |
| --- | --- |
| `/link` | Trả link `bot-bind.html` (chỉ người gọi thấy). Đăng nhập, xác nhận, rồi chạy `/link <mã>` |
| Nhắn riêng `link` / `link <mã>` | Tương đương `/link` |
| Nhắn riêng `unbind` | Gỡ liên kết tài khoản |
| `@bot câu hỏi` trong kênh | Trả lời trong thread của tin gốc |
| Nhắn riêng cho bot | Trả lời trong cuộc trò chuyện riêng |
| `/ask <câu hỏi>` | Trả lời riêng cho người gọi (ephemeral, qua `response_url`) |
| `/task <mô tả>` | Tạo requirement trong dự án của bot và chạy SOP (§9.3); tiến độ đi vào một thread mới trong kênh |
| Bấm nút trên thẻ duyệt | Duyệt / Retry (mở modal nhập ghi chú) / Rework / Cancel… bằng tài khoản đã liên kết (§9.2) |

Mọi câu hỏi chạy bằng **tài khoản LoopForge đã liên kết** của người gửi (thông tin xác thực mô hình và quyền dự án của chính họ). Người chưa liên kết nhận hướng dẫn `/link`. Câu trả lời dài được chia khối 4000 ký tự. Giới hạn 10 lệnh/phút mỗi người.

## 7. Vận hành, bảo mật và rollback

- **Kết nối**: mỗi cấu hình chỉ một replica giữ kết nối (lease `bot_connections`). Mọi envelope được ack ngay khi đọc (< 3 s). Khi Slack gửi `disconnect` (`refresh_requested`/`warning`), bot mở kết nối mới, chờ `hello` rồi mới đóng kết nối cũ; `link_disabled` (tắt Socket Mode) hoặc mất kết nối → kết nối lại với backoff 1 s → 30 s.
- **Bí mật**: token chỉ nằm trong bảng credential (mã hóa bằng `AGENTFLOW_CREDENTIAL_KEYS`); API chỉ trả `secretConfigured` và `secretHint` đã che. Log không ghi token hay URL Socket Mode. `response_url` của slash command được lưu mã hóa theo interaction và chỉ chấp nhận host `*.slack.com`.
- **Thu hồi**: Slack app → **Basic Information → App-Level Tokens** (revoke) hoặc **OAuth & Permissions → Revoke tokens**, rồi nhập token mới trên LoopForge.
- **Rollback (hạ phiên bản)**: bản cũ không biết kênh `slack` và đọc nó thành WeCom (`ChannelKind()` mặc định). **Trước khi hạ phiên bản, tắt hoặc xóa mọi bot Slack** (Bots → tắt *Bật Bot* / xóa). Nếu đã lỡ hạ phiên bản: nâng lại bản có Slack rồi tắt/xóa bot. Không có migration cơ sở dữ liệu cho kênh này (cấu hình nằm trong payload JSON của `notification_bots`).

## 8. Troubleshooting

| Triệu chứng | Nguyên nhân thường gặp |
| --- | --- |
| Lưu báo `Slack rejected the App-level token (not_allowed_token_type)` | Dán nhầm Bot token vào ô App-level token, hoặc chưa bật Socket Mode |
| Lưu báo `Slack rejected the Bot token (invalid_auth)` | Token đã bị thu hồi hoặc app chưa cài vào workspace |
| `/ask` báo *dispatch_failed* | App chưa kết nối (bot tắt, chưa bật *Bật trò chuyện*, hoặc replica đang kết nối lại) |
| @Bot trong kênh không trả lời | Bot chưa được mời vào kênh, kênh không nằm trong danh sách cho phép, hoặc thiếu sự kiện `app_mention` |
| Nhắn riêng không trả lời | Chưa bật Messages Tab hoặc thiếu sự kiện `message.im` / scope `im:history` |
| Trạng thái `conflict` | Sự kiện đến từ workspace khác Team ID đã điền |
| Bấm nút trên thẻ báo lỗi ở Slack, bot không phản hồi | Chưa bật **Interactivity**, hoặc app đang không kết nối |
| Gửi thử tới kênh báo `not_in_channel` / `channel_not_found` | Bot chưa được mời vào kênh (`/invite @bot`), hoặc ID kênh sai |
| Thẻ ở trạng thái `sync_failed` (`message_not_found`) | Tin nhắn chứa thẻ đã bị xóa; quyết định trên platform vẫn có hiệu lực |

## 9. Thông báo, thẻ duyệt và `/task`

### 9.1 Thông báo LOOP

- **Nơi nhận**: Target của bot (kênh hoặc DM của thành viên đã liên kết), và với run khởi động từ Slack (`/task`, hoặc xác nhận trong chat) thì về đúng hội thoại gốc — với `/task` là thread tiến độ của lệnh đó.
- **Gửi**: `chat.postMessage`. Platform lưu `PlatformMessageID = "<channel>:<ts>"` của tin đã gửi (để sửa thẻ về sau).
- **Thread**: tin đầu tiên của mỗi run tới một nơi nhận là tin gốc; nhắc nhở (`waiting_reminder`) và các cập nhật tiến độ sau đó (hoàn thành, thất bại…) gửi vào thread của tin gốc (`thread_ts`). Thẻ duyệt luôn gửi ở cấp trên cùng để dễ thấy.
- **Lỗi**: `ratelimited`/HTTP 429 → thử lại sau; lỗi khác của Slack (`channel_not_found`, `not_in_channel`, `invalid_auth`…) → thất bại, mã lỗi hiện ở nhật ký gửi.

### 9.2 Thẻ duyệt (Block Kit)

Khi bot **bật trò chuyện**, thông báo node *chờ xác nhận* và *thất bại* là thẻ Block Kit: header, lý do / việc cần làm, link “View details”, và một khối `actions` với các nút theo trạng thái node (`ActionsForDelivery`): Approve, Retry, Rework, Cancel, Pass, Do not retry, Continue. Mỗi nút mang `action_id` = `value` = `lf1:<action>:<deliveryID>` (cùng mã hóa với `custom_id` của Discord).

- Bấm nút: bot ack ngay (< 3 s). **Retry** mở modal (`views.open`) để nhập ghi chú (không bắt buộc); bấm *Submit* mới gửi retry kèm ghi chú. Câu hỏi của node (*Submit answer*) cũng mở modal, ô trả lời bắt buộc.
- Kiểm tra: người bấm phải đã liên kết tài khoản, có quyền execute dự án (không phải viewer) và là người duyệt hợp lệ của node; node phải còn đúng trạng thái/lượt khi gửi thẻ (`NodeExpectation`). Thiếu điều kiện → tin nhắn **ephemeral** (chỉ người bấm thấy), thẻ giữ nguyên. Thẻ đã hết hiệu lực → ephemeral “This card is no longer valid; check the run status on the platform.”
- Phản hồi tức thời: thẻ được thay bằng trạng thái “X submitted …” (qua `response_url`), kết quả gửi riêng cho người bấm. Nội dung cuối cùng của thẻ do tác vụ đồng bộ ghi (§9.4).
- Kênh không nằm trong danh sách cho phép và giới hạn 10 lệnh/phút áp dụng cho cả nút bấm.

### 9.3 `/task`

`/task <mô tả>` dùng chung lõi với Discord:

1. SOP: map kênh → SOP (nếu có) → *Default SOP* của bot → SOP mặc định của dự án.
2. Quyền thực thi của bot: *chỉ đọc* → từ chối; *xác nhận trên web* → tạo bản nháp, người gọi xác nhận trên trang (có thể chọn “xác nhận và chạy LOOP”). Lõi dùng chung với Discord cũng có nhánh *tự động* (tạo requirement giao cho người gọi và chạy SOP ngay), nhưng bot Slack hiện chỉ cho chọn chỉ đọc hoặc xác nhận trên web.
3. Khi `/task` chạy SOP ngay (nhánh tự động), bot đăng một tin khởi đầu trong kênh và mọi tiến độ / thẻ duyệt của run đi vào thread của tin đó (`"<channel>:<thread_ts>"`). Không đăng được (ví dụ bot chưa ở trong kênh) thì tiến độ đi thẳng vào kênh. Run khởi động sau khi xác nhận trên web gửi tiến độ về hội thoại gốc.
4. Trả lời cho người gọi là ephemeral (requirement, run, link).

### 9.4 Đồng bộ thẻ (`chat.update`)

Khi gate được quyết ở bất kỳ đâu (web, API, MCP, Slack, tự động hóa…), tác vụ đồng bộ thẻ sửa thẻ đã gửi bằng `chat.update`: bỏ khối `actions`, thêm dòng `context` nêu kết quả và người thao tác, ví dụ “Handled: approved; the flow continues by Alice (Web)”. Trạng thái thẻ trong nhật ký gửi: `synced` khi thành công; `sync_failed` khi Slack trả `message_not_found`, `cant_update_message`, `channel_not_found`, `invalid_auth`…; `ratelimited` (Tier 3 ≈ 50 lần/phút), 5xx, lỗi mạng → thử lại theo backoff của tác vụ đồng bộ, `Retry-After` được ghi ở cột lỗi.
