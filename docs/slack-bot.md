# Slack Bot (Socket Mode)

Hướng dẫn cấu hình kênh Slack cho LoopForge. Platform dùng **Socket Mode** qua client WebSocket tự viết trên `gorilla/websocket` (có sẵn trong `go.mod`) và gọi Web API bằng `net/http`; **không** dùng `github.com/slack-go/slack`, **không** cần Request URL công khai hay Signing Secret.

## English summary

1. At [api.slack.com/apps](https://api.slack.com/apps) create an app **From scratch** in your workspace. Note the **App ID** (Basic Information).
2. **Socket Mode** → enable. Generate an **App-level token** with scope `connections:write` (starts with `xapp-`).
3. **OAuth & Permissions** → Bot Token Scopes: `connections:write` is on the app-level token; add `app_mentions:read`, `chat:write`, `commands`, `im:history`, `im:write`, `channels:read`, `groups:read`, `users:read`.
4. **Event Subscriptions** → enable; bot events `app_mention` and `message.im`. **App Home** → enable the Messages tab and allow users to send messages.
5. **Slash Commands** → create `/ask` and `/link` (no Request URL is needed in Socket Mode).
6. **Install to Workspace**; copy the **Bot User OAuth Token** (starts with `xoxb-`) and the workspace **Team ID** (starts with `T`).
7. In LoopForge → Project → Bots → New → channel **Slack**: App ID, App-level token, Bot token, Team ID; optional allowed channel IDs, default SOP, sharing.
8. Users run `/link` (or DM the bot `link`) to bind their LoopForge account, then mention the bot, DM it, or run `/ask <question>`.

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
| `chat:write` | trả lời bằng `chat.postMessage` trong thread của tin gốc |
| `commands` | nhận slash command `/ask`, `/link` |
| `im:history` | nhận tin nhắn riêng (`message.im`) |
| `im:write` | gửi tin nhắn riêng cho người dùng |
| `channels:read` | đọc thông tin kênh công khai (danh sách kênh cho phép) |
| `groups:read` | đọc thông tin kênh riêng tư mà bot được mời |
| `users:read` | `bots.info` khi Verify để đối chiếu App ID với Bot token |

## 3. Sự kiện, App Home và slash command

1. **Event Subscriptions** → **Enable Events** (Socket Mode không cần Request URL) → **Subscribe to bot events**: `app_mention`, `message.im`.
2. **App Home** → **Show Tabs** → bật **Messages Tab** và chọn **Allow users to send Slash commands and messages from the messages tab**.
3. **Slash Commands** → tạo hai lệnh (để trống Request URL):

| Lệnh | Mô tả gợi ý | Gợi ý tham số |
| --- | --- | --- |
| `/ask` | Hỏi LoopForge bot | `<câu hỏi>` |
| `/link` | Liên kết tài khoản LoopForge | `[mã xác nhận]` |

Tên lệnh phải đúng `/ask` và `/link`; lệnh khác được ack và trả về hướng dẫn, không xử lý.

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
| Default SOP | Không | Workflow ID mặc định (dùng cho tính năng `/task` sau này) |
| Chia sẻ | Không | Cho dự án khác chọn bot này khi cấu hình thông báo LOOP |
| Quyền thực thi | — | Chỉ đọc hoặc xác nhận trên web |

**Verify khi lưu** (trước khi lưu bất cứ gì):
- `auth.test` với Bot token → `team_id` phải trùng Team ID đã điền, nếu không: *“the Bot token belongs to workspace T…, not the entered Team ID T…”*;
- `bots.info` (nếu có `users:read`) → App ID phải khớp;
- `apps.connections.open` với App-level token phải thành công (Socket Mode đã bật, đúng scope).

Lỗi trả về mã lỗi của Slack (`invalid_auth`, `not_allowed_token_type`…), không bao giờ chứa token.

**Khóa workspace**: sự kiện đầu tiên có Team ID khớp sẽ tự chuyển trạng thái sang `locked` (sự kiện đó vẫn được xử lý). Sự kiện từ workspace khác chuyển sang `conflict` và ngừng xử lý; sửa Team ID ở bước 1 hoặc bấm **Phát hiện lại**.

**Người nhận thông báo**: thông báo chủ động (thẻ LOOP, nhắc việc) qua Slack thuộc bản sau; bước 3 hiện chỉ giải thích những gì đã dùng được.

## 6. Dùng trong Slack

| Thao tác | Kết quả |
| --- | --- |
| `/link` | Trả link `bot-bind.html` (chỉ người gọi thấy). Đăng nhập, xác nhận, rồi chạy `/link <mã>` |
| Nhắn riêng `link` / `link <mã>` | Tương đương `/link` |
| Nhắn riêng `unbind` | Gỡ liên kết tài khoản |
| `@bot câu hỏi` trong kênh | Trả lời trong thread của tin gốc |
| Nhắn riêng cho bot | Trả lời trong cuộc trò chuyện riêng |
| `/ask <câu hỏi>` | Trả lời riêng cho người gọi (ephemeral, qua `response_url`) |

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
