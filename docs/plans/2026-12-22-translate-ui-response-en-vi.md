---
id: 2026-12-22-translate-ui-response-en-vi
title: Hiển thị UI và response bằng EN/VI từ nguồn tiếng Trung (không ghi đè bản CN)
status: active
parent_issue: issue-1797850372099687693 (#54)
supersedes: 2026-12-21-translate-cn-en-vi
---
# Hiển thị UI và response bằng EN/VI từ nguồn tiếng Trung (không ghi đè bản CN)

## Vì sao có plan này

Plan `2026-12-21-translate-cn-en-vi` hiểu "dịch từ CN sang EN/VI, không bỏ sót" thành **xoá chữ Hán khỏi toàn repo**: dịch tại chỗ tài liệu, comment, `local/`, ảnh, đổi tên `web/mcp-setup.txt`, và thêm cổng CI fail khi file còn chữ Hán. Owner làm rõ (2026-12-22): yêu cầu là **dịch trên UI và trong response**; **bản tiếng Trung trong mã nguồn giữ nguyên, không bị ghi đè**; EN/VI được **sinh ra từ CN** lúc hiển thị/trả về.

## Yêu cầu

- Người dùng chọn VI hoặc EN thấy UI (web console, chatbot, trang preview, extension VS Code) và **mọi thông điệp server trả về** (lỗi API, trạng thái, lý do chặn, sự kiện stream, tin nhắn bot/IM, thông báo) bằng đúng ngôn ngữ đó, không lẫn chữ Hán.
- Chuỗi tiếng Trung trong code là **khoá nguồn**: không xoá, không thay bằng EN, không bắt buộc viết bản EN inline tại chỗ gọi.
- "Không bỏ sót" được đảm bảo bằng **cổng độ phủ**: mọi chuỗi nguồn zh người dùng thấy phải có bản EN và VI trong catalog (hoặc nằm trong allowlist có lý do).

## Hiện trạng (origin/main 6690e5f2)

- **Web/chatbot** đã đúng mô hình: source zh, `web/i18n.js` viết lại DOM bằng `web/i18n-{en,vi}.js`. Còn 15 chuỗi thiếu (`web/app/approvals.js`, `web/app/runs.js:311`, `web/app/workbench.js:176`). Trang chọn site preview (`web/previewui/index.go` + `theme.js`) chỉ biết zh/en và còn sót chữ Hán ở EN. `web/extensions/agentflow-workspace/package.json` có tiêu đề lệnh zh. `web/mcp-setup.txt` (phục vụ cho người dùng) chỉ có bản zh.
- **Backend đã có mẫu "dịch ở lớp ra"**: `internal/httpapi/language.go` `englishErrorWriter` dịch trường `error` của JSON lỗi sang EN qua `locale.EnglishMessage` (+ regex + câu chung theo status) mà không sửa handler; `stream.go` dịch detail/thinking khi EN; `localizeAssistantFailure`. `Text(zh,en)` đã dùng ~1 084 chỗ (EN có sẵn inline). `Message()` + `messages.en.json` (210 khoá).
- **Thiếu**: `internal/locale` chỉ có `zh|en`. `Request()` bỏ qua `vi`; fork luôn đặt cookie `loopforge_lang=en` ⇒ người dùng VI nhận EN hoặc zh. Khoảng 960 chuỗi zh-only (lỗi `gin.H{"error":…}`, `Errorf`, trạng thái) không có bản EN/VI nên rơi về câu chung chung hoặc lộ chữ Hán.
- `Language` còn là **ngôn ngữ nội dung** được lưu (run, schedule job, assistant task, bot chat) và chọn prompt agent; `FromContext` coi giá trị lạ là `Default()` (zh) ⇒ thêm `vi` ngây thơ sẽ làm prompt rơi về tiếng Trung.

## Quyết định

1. **Không ghi đè CN.** Không sửa/xoá chuỗi tiếng Trung trong mã nguồn, tài liệu, comment, test, `local/`, migration. Không đổi tên/xoá file zh. Không thêm cổng "xoá chữ Hán toàn repo".
2. **Dịch tại điểm ra (edge), không tại chỗ gọi.** Bản EN/VI nằm trong catalog keyed theo chuỗi zh nguồn. Dịch được áp ở các điểm ra chung:
   - HTTP: tổng quát hoá `englishErrorWriter` thành `localizedErrorWriter` cho `en|vi` (trường `error` của JSON lỗi; tra khớp chính xác ⇒ khớp mẫu `%s/%d/%v/%q` ⇒ câu chung theo status của đúng ngôn ngữ).
   - `Language.Text(zh,en)` với `vi` ⇒ `catalog.vi[zh]`, thiếu thì `en` (không bao giờ trả zh). `Message(text)` với `vi` ⇒ vi ⇒ en ⇒ text; cũng khớp mẫu.
   - Stream (`stream.go`), lỗi assistant (`localizeAssistantFailure`), bot/IM card & tin nhắn, notification: mở rộng nhánh EN hiện có thành tra catalog theo ngôn ngữ hiển thị — chỉ sửa **hàm điểm ra**, không sửa từng chuỗi.
   - Trường text của response thành công có chứa copy của platform (lý do chặn, nhãn trạng thái…): dịch tại hàm dựng DTO/serializer của handler bằng `lang.Message(...)`; chỉ bọc tại điểm ra, giữ chuỗi zh nguồn.
   - Ngoại lệ hiếm (chuỗi được ghép từ nhiều mảnh, không tra catalog được): được phép bọc `lang.Message(...)` tại chỗ, **không** viết bản EN inline và không xoá zh.
3. **Catalog sinh từ nguồn CN.** `internal/locale/catalog/{en,vi}/<vùng>.json` (vùng: `core`, `httpapi`, `assistant`, `bots`, `engine`), JSON phẳng `{"<zh hoặc mẫu zh>": "<bản dịch>"}`, nạp bằng `//go:embed`; trùng khoá khác giá trị ⇒ test fail; placeholder phải trùng số lượng/thứ tự. Script `scripts/i18n-catalog-sync.mjs`:
   - trích literal zh người-dùng-thấy từ Go (`gin.H{"error":…}`, `Errorf`/`errors.New`, arg zh của `Text`, `Message`, hằng trạng thái…), chuẩn hoá format thành mẫu;
   - gieo sẵn bản dịch: EN từ arg thứ hai của `Text(zh,en)` và `messages.en.json`; EN/VI từ `web/i18n-{en,vi}.js` khi khoá trùng;
   - ghi khoá còn thiếu vào baseline theo vùng (`scripts/i18n-go-baseline/<vùng>.txt`), `--check` cho CI.
   `messages.en.json` chuyển thành `catalog/en/core.json`.
4. **Tách ngôn ngữ hiển thị khỏi ngôn ngữ nội dung.** `locale.Vietnamese = "vi"` là ngôn ngữ **hiển thị**. `Language.Content()` (`vi→en`), `IsEnglish()` (true cho `en|vi`); mọi chỗ lưu `Language` hoặc chọn prompt dùng `Content()`; so sánh `== locale.English` non-test (≈60 chỗ) chuyển `IsEnglish()` khi là quyết định hiển thị; `Request()` nhận `vi` từ header/cookie/`Accept-Language`; `FromContext` nhận `vi`. `web/boot.js` đặt cookie theo ngôn ngữ UI; `chatbot/src/api.js` gửi header cả khi `vi`.
5. **Prompt agent ngoài phạm vi.** Prompt gửi agent không phải UI/response; giữ hành vi hiện tại (theo ngôn ngữ nội dung `zh|en`). Người dùng VI ⇒ nội dung `en`.
6. **Cổng độ phủ thay cho cổng xoá Hán.** CI (`.github/workflows/platform.yml`, job node) chạy `i18n-vi-check.mjs`, `i18n-vi-coverage.mjs` (web), và `i18n-catalog-sync.mjs --check` (Go): khoá zh mới không có EN+VI và không nằm trong baseline/allowlist ⇒ đỏ. Mỗi Dn D3–D6 làm rỗng baseline vùng của mình.
7. Không thêm phụ thuộc; không đổi status code/shape JSON; header `X-LoopForge-Language: zh|en|vi` tương thích ngược (ghi `docs/api/README.md`, chỉ mục ngôn ngữ).

## Ngoài phạm vi

Tài liệu (`docs/**`, `AGENTS.md`, `design.md`, `CODE_OF_CONDUCT.md`, ảnh/SVG), comment code, metadata dev, `local/**`, test fixture, migration, vendor, dữ liệu người dùng đã lưu, prompt agent. Các hạng mục D7–D13 của plan cũ bị huỷ.

## Hạng mục

| Dn | Tên | Trạng thái | Deps | Issue |
|---|---|---|---|---|
| D1 | UI web/chatbot/preview/extension + `mcp-setup` EN/VI + CI cổng web | todo | — | #55 |
| D2 | Backend: hiển thị `vi`, catalog sinh từ CN, `localizedErrorWriter`, cổng Go có baseline | todo | D1 | #56 |
| D3 | Catalog + điểm ra `httpapi` lõi | todo | D2 | #57 |
| D4 | Catalog + điểm ra assistant/conversation | todo | D2 | #58 |
| D5 | Catalog + điểm ra bot/IM, stream, notification | todo | D2, D3 | #60 |
| D6 | Catalog + điểm ra engine & package nền (sự kiện run, lý do chặn, transcript) | todo | D2 | #59 |

### D1 — UI web/chatbot/preview/extension + `mcp-setup` EN/VI + CI cổng web
- **AC:** `node scripts/i18n-vi-coverage.mjs --skip=go` = 0 cho VI+EN (15 chuỗi thiếu được thêm vào `web/i18n-{en,vi}.js`; chip urgent tách chữ vào `<span>` riêng để DOM rewrite khớp); trang chọn site preview hiển thị đúng `vi|en|zh` bằng bảng inline `{en,vi}` trong `web/previewui/theme.js` theo `data-i18n-key` (giữ nguyên chữ zh trong `index.go`); tiêu đề lệnh extension dùng NLS chuẩn VS Code (`%key%`, chuỗi zh **chuyển nguyên văn** sang `package.nls.zh-cn.json`, thêm bản en/vi); `web/mcp-setup.txt` **giữ nguyên**, thêm `web/mcp-setup.en.txt` + `web/mcp-setup.vi.txt`, nơi phục vụ chọn file theo ngôn ngữ (fallback zh); job CI node chạy `i18n-vi-check.mjs` + `i18n-vi-coverage.mjs --skip=go`.
- **Không làm:** cổng kiểm kê Hán toàn repo; sửa/xoá chữ zh trong source.
- **Files:** `web/i18n-{en,vi}.js`, `web/app/runs.js` (chip urgent), `web/app/approvals.js` (nếu phải tách chuỗi ghép), `web/previewui/{theme.js,index.go(chỉ thêm data-i18n-key),index_test.go}`, `web/extensions/agentflow-workspace/{package.json,package.nls*.json}`, `web/mcp-setup.{en,vi}.txt` (mới) + handler/embed phục vụ, `webtest/package.json`(+lock), `.github/workflows/platform.yml`, test mới.
- **Test:** test jsdom cho preview `vi|en`; test phục vụ `mcp-setup` theo header; cổng web xanh. **Size:** M.

### D2 — Backend: hiển thị `vi`, catalog sinh từ CN, `localizedErrorWriter`, cổng Go
- **AC:** Quyết định 2 (phần locale + error writer), 3, 4, 6 hoàn tất; `localizedErrorWriter` thay `englishErrorWriter`, tra `catalog/<lang>` khớp chính xác rồi khớp mẫu, câu chung theo status có bản VI; `Text/Message` hỗ trợ `vi`; `scripts/i18n-catalog-sync.mjs` sinh catalog + baseline theo vùng, gieo từ `Text` EN inline, `messages.en.json`, `web/i18n-{en,vi}.js`; `catalog/vi/core.json` đủ khoá của `core`; CI chạy `--check`; test: request `vi` tạo run/schedule job ⇒ lưu `en`, prompt không đổi; một endpoint lỗi trả VI/EN/zh đúng theo header; trùng khoá & placeholder parity.
- **Không làm:** sửa chuỗi zh trong handler; điền catalog từng vùng (D3–D6).
- **Files:** `internal/locale/**` (catalog mới; xoá `messages.en.json` sau khi chuyển), `internal/httpapi/language.go`, các dòng so sánh/gán `Language` trong `internal/{httpapi,engine,repo,domain}`, `web/boot.js`, `chatbot/src/api.js`, `scripts/i18n-catalog-sync.mjs` (+test), `scripts/i18n-go-baseline/*.txt`, `scripts/i18n-vi-check.mjs` (kiểm cả catalog JSON), `.github/workflows/platform.yml`, `docs/api/README.md` (mục ngôn ngữ). **Size:** L.

### D3 — Catalog + điểm ra `httpapi` lõi
- **AC:** `scripts/i18n-go-baseline/httpapi.txt` rỗng; `catalog/{en,vi}/httpapi.json` có bản dịch cho mọi chuỗi zh người-dùng-thấy của các file `internal/httpapi` không thuộc `assistant_*`, `agent_tool_*`, `clarify_session*`, `bot_*`, `stream*`, `discord_*`, `slack_*`; text platform trong response thành công (lý do chặn, nhãn…) được dịch tại hàm dựng response; request mẫu (catalog, issues, projects, schedule) với `vi` ⇒ VI, `en` ⇒ EN, `zh` ⇒ zh nguyên văn.
- **Không làm:** viết EN inline / đổi literal zh; đổi status code/shape JSON.
- **Files:** `internal/locale/catalog/{en,vi}/httpapi.json`, `scripts/i18n-go-baseline/httpapi.txt`, hàm dựng response/điểm ra trong vùng, test `*_i18n_test.go`. **Size:** L.

### D4 — Catalog + điểm ra assistant/conversation
- **AC:** baseline `assistant` rỗng; `localizeAssistantFailure` và các điểm ra assistant dùng catalog theo ngôn ngữ hiển thị (`vi` có bản VI); `catalog/{en,vi}/assistant.json` đủ khoá.
- **Files:** `internal/locale/catalog/{en,vi}/assistant.json`, `scripts/i18n-go-baseline/assistant.txt`, điểm ra trong `internal/httpapi/assistant_*.go`, `agent_tool_*.go`, `clarify_session*.go`, test. **Size:** M.

### D5 — Catalog + điểm ra bot/IM, stream, notification
- **AC:** baseline `bots` rỗng; tin nhắn/thẻ bot, sự kiện stream, notification được dịch tại hàm gửi/serialize theo ngôn ngữ hiển thị của người nhận/binding (`ForMessage`, `sess.Language`, run language) qua catalog; nhánh `== locale.English` ở các điểm ra này chuyển sang tra catalog cho `en|vi`.
- **Files:** `internal/locale/catalog/{en,vi}/bots.json`, `scripts/i18n-go-baseline/bots.txt`, điểm ra trong `internal/httpapi/{bot_*,stream*,discord_*,slack_*}.go`, `internal/botinteraction/**`, `internal/notification/**`, `internal/repo/notifications.go`, test. **Deps:** D2, D3 (chung file `discord_*`). **Size:** L.

### D6 — Catalog + điểm ra engine & package nền
- **AC:** baseline `engine` rỗng; chuỗi người-dùng-thấy từ engine/domain/evolution/runtime/runner/gitwork/schedule/runeval/preview/repo (sự kiện run, `UnmetIssuePrerequisites`/lý do chặn, lỗi preflight/workbranch, message evolution hiển thị trên UI) có EN+VI trong `catalog/{en,vi}/engine.json` và được dịch tại điểm ra HTTP/stream khi trả cho client; chú thích `[此尝试未完成…]` của `internal/runtime/dsh_reasoning.mjs` giữ nguyên trong file, được dịch khi trả transcript/stream (catalog). Chuỗi bộ so khớp đầu vào/legacy DB vào allowlist có lý do.
- **Không làm:** sửa prompt agent; xoá chữ zh trong `dsh_reasoning.mjs`.
- **Files:** `internal/locale/catalog/{en,vi}/engine.json`, `scripts/i18n-go-baseline/engine.txt`, điểm ra serialize liên quan, test. **Size:** L.

## Rủi ro

| Rủi ro | Giảm thiểu |
|---|---|
| Thông điệp có tham số không khớp khoá | catalog lưu mẫu `%s/%d`; tra khớp chính xác rồi khớp mẫu (như `web/i18n.js`); test placeholder parity |
| Dịch nhầm dữ liệu người dùng | chỉ dịch trường copy của platform tại điểm ra đã biết (trường `error`, DTO cụ thể), không quét toàn bộ body |
| Prompt rơi về zh khi thêm `vi` | `Content()` khi lưu; test request `vi` ⇒ lưu `en` |
| D3–D6 song song sửa chung file | catalog + baseline chia theo vùng; Files không giao nhau |
