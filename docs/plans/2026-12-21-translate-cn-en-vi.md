---
id: 2026-12-21-translate-cn-en-vi
title: Dịch toàn bộ nội dung tiếng Trung sang tiếng Anh / tiếng Việt (không bỏ sót)
status: superseded
parent_issue: issue-1797850372099687693 (#54)
plan_run: analysis-plan của requirement #54 (feature/requirement-54-20261221-1106; run id không lộ cho node)
supersedes:
---
# Dịch toàn bộ nội dung tiếng Trung sang tiếng Anh / tiếng Việt (không bỏ sót)

> **Superseded (2026-12-22)** bởi [2026-12-22-translate-ui-response-en-vi](2026-12-22-translate-ui-response-en-vi.md). Owner làm rõ: chỉ dịch trên UI và response, giữ nguyên bản tiếng Trung; D7–D13 bị huỷ.

## Bối cảnh & phân tích

### Yêu cầu

"Dịch từ CN sang EN/VI. Không được bỏ sót." Fork này hiển thị **tiếng Việt (mặc định) hoặc tiếng Anh**; tiếng Trung không còn là ngôn ngữ hiển thị (`web/boot.js`: "Fork UI: Vietnamese (default) or English. Chinese is not a display language"). Mục tiêu: người dùng VI/EN **không gặp chữ Hán ở bất kỳ bề mặt nào** (web console, chatbot, lỗi API, tin nhắn bot/IM, thông báo, tài liệu), và có **cổng kiểm tra tự động** để chữ Hán mới không lọt vào lại.

### Người dùng & việc cần làm

| Người dùng | Việc | Đang gặp chữ Hán ở đâu |
|---|---|---|
| Người dùng console VI | Tạo issue, chạy LOOP, duyệt gate, cấu hình | 15 chuỗi UI chưa có trong từ điển; **mọi thông điệp backend** (lỗi API, trạng thái, lý do chặn) — vì server không biết tiếng Việt (xem "Hiện trạng") |
| Người dùng console EN | như trên | 15 chuỗi UI; ~745 chuỗi backend chỉ có bản Trung và không nằm trong từ điển EN |
| Người dùng bot IM (Slack/Discord/Feishu…) | Nhận thông báo, bấm thẻ, hội thoại | chuỗi zh-only trong `botinteraction`, `notification`, `repo/notifications.go`, `httpapi/bot_*` |
| Người xem preview run / ZIP export | Chọn site frontend để xem | trang chọn site (`web/previewui`) chỉ biết zh/en, còn chữ Hán ngay cả ở EN |
| Người đọc transcript run | Xem reasoning của agent | chú thích `[此尝试未完成…]` từ `internal/runtime/dsh_reasoning.mjs` |
| Dev / operator / agent đọc repo | Đọc tài liệu, `AGENTS.md`, API docs, `CODE_OF_CONDUCT.md` | ~46 tài liệu Markdown có tiếng Trung (≈4 700 dòng) + ảnh SVG của README EN |

Thước đo thành công: (1) `node scripts/i18n-vi-coverage.mjs` (mọi check, cả VI + EN) trả 0 và **chạy trong CI**; (2) check Go mới (D2) báo 0 chuỗi người-dùng-thấy thiếu bản EN hoặc VI ngoài allowlist có lý do; (3) không còn tài liệu nằm trong phạm vi D7/D8 có dòng chứa chữ Hán (trừ danh sách giữ nguyên có lý do); (4) **cổng kiểm kê toàn repo** `node scripts/han-inventory-check.mjs` (D1) trả 0 trong CI: **mọi** file được git theo dõi có chữ Hán phải thuộc đúng một nhóm trong sổ cái (xem "Kiểm kê toàn repo") — hoặc do một cổng chi tiết canh giữ, hoặc được giữ nguyên có lý do, hoặc nằm trong danh sách `pending` của một Dn. Khi mọi Dn `todo` merge xong, chỉ còn danh sách pending của Dn `backlog` (D9, D10, D12). Thước đo (1)–(3) một mình **không đủ**: chúng chỉ quét `web/*.js|html|css`, `web/app/**`, `web/extensions/**`, `chatbot/src/**/*.{js,jsx,ts,tsx}`, `internal/**/*.go` và danh sách tài liệu — bản trước của plan đã bỏ sót các bề mặt nằm ngoài các đường dẫn đó (xem dưới).

### Hiện trạng (đo trên `origin/main` 4df871ad, 2026-12-21)

**Kiến trúc i18n đang có (giữ nguyên, không làm lại):**
- **Web console + chatbot**: mã nguồn viết copy tiếng Trung; `web/i18n.js` viết lại text node/thuộc tính khi hiển thị bằng từ điển zh→locale `web/i18n-en.js` (11 852 khoá) và `web/i18n-vi.js` (13 594 khoá). Chatbot dùng `uiText(zh,en)` / `displayCopy()` (`chatbot/src/display-copy.js`) rồi cũng qua từ điển.
- **Cổng kiểm tra đã có** (không chạy trong CI):
  - `scripts/i18n-vi-check.mjs` — chất lượng bản dịch VI/EN (Hán sót, placeholder, calque, acronym). Hiện **sạch** (`0 mixed entries`).
  - `scripts/i18n-vi-coverage.mjs` — check `strings|wiring|shadow|css|go|ast|units` × VI/EN.
  - `scripts/cjk-sweep.mjs` — quét bằng trình duyệt thật (cần server + cookie, thủ công).
- **Backend Go**: `internal/locale` chỉ có `English|Chinese`. `Language.Text(zh, en)` chọn bản; `messages.en.json` (210 khoá zh→en) cho `Message()`. `Request(r)` đọc header `X-LoopForge-Language` → cookie `loopforge_lang` → `Accept-Language`, **chỉ nhận `zh|en`**.
- **Fork gửi gì lên server**: `web/boot.js` luôn đặt cookie `loopforge_lang=en`; `web/app.js` gửi `X-LoopForge-Language: vi|en` (giá trị `vi` bị bỏ qua ⇒ rơi về cookie `en`); `chatbot/src/api.js` chỉ gửi header khi `en|zh`. ⇒ **người dùng VI nhận thông điệp backend bằng tiếng Anh** (với chuỗi có `Text`) hoặc tiếng Trung (chuỗi zh-only), từ điển VI web chỉ cứu được chuỗi zh-only trùng khoá.
- `Language` cũng là **ngôn ngữ nội dung** được lưu: `ExecutionContext.Language` của run, `Language` của schedule job/assistant task/issue analysis/bot chat, dùng để chọn ngôn ngữ prompt gửi agent và thông báo. `FromContext` coi mọi giá trị khác `en|zh` là `Default()` (= `zh` nếu không set env) ⇒ **thêm `vi` ngây thơ sẽ làm prompt rơi về tiếng Trung** — đây là rủi ro thiết kế chính.

**Kết quả chạy cổng hiện tại** (`node scripts/i18n-vi-coverage.mjs`, exit 1):

| Check | VI | EN | Ghi chú |
|---|---|---|---|
| strings | 15 | 15 | `web/app/approvals.js:97–322` (13 chuỗi hộp quyết định gate dừng rework), `web/app/runs.js:311` (`%s紧急`), `web/app/workbench.js:176` (Claude OAuth Base URL) |
| ast | 1 | 1 | `web/app/runs.js:311` `"7紧急"` (chip ưu tiên urgent ghép icon + chữ) |
| shadow | lỗi | lỗi | `Cannot find module 'jsdom'` — chưa `npm ci` trong `webtest/` (môi trường, không phải lỗi dịch) |
| wiring, css, units | 0 | 0 | sạch |
| go | 1 642 literal Hán ngoài `GO_HAN_ALLOWLIST` (129 file) | | 28 trong file test helper; 654 nằm trong `Text(zh,en)` (đã có EN, **chưa có VI**); **960 zh-only** (210 `gin.H{"error":…}`, 284 `Errorf/errors.New`, còn lại trạng thái/thông báo/prompt). Trong 960: chỉ 230 có khoá VI và 215 có khoá EN trong từ điển web |

Phân bố go theo package: `httpapi` 1 018 (catalog 84, bot_drafts 74, issues 57, evolution_jobs 48, stream 45, assistant_* ≈ 500…), `engine` 204, `evolution` 139, `repo` 85 (notifications 41), `domain` 75, `runtime` 58, `gitwork` 19, `runner` 15, `runeval` 12, `schedule` 9, `notification` 4, `preview` 4.

**Nội dung ngoài code UI/Go:**
- Tài liệu: `docs/**` + `AGENTS.md`, `design.md`, `e2e/README.md`, `CHANGELOG.md` — ≈4 700 dòng Hán (lớn nhất: `docs/proposals/enterprise-im.md` 512, `design.md` 393, `docs/proposals/frontend-preview-delivery-lifecycle.md` 391, `docs/im-channels.md` 267, `docs/api/*.md` 417, `docs/testing/*` 333).
- `web/mcp-setup.txt` (40 dòng Hán) — hướng dẫn cài MCP được nhúng và phục vụ cho người dùng.
- `local/` (runtime workflow local, edition Classic/Portable, release npm riêng): 124 file, ≈1 500 dòng Hán, test hồi quy khẳng định chuỗi Trung (`local/skills/devflow/tests/test_regressions.py` 99 dòng).
- Comment code: 103 dòng Go, ~335 dòng JS web.
- Seed SQL `migrations/seed/*` — **không có chữ Hán** (đã xử lý trước đó). `docs/assets/readme/*-zh.svg` đã có cặp `*-en.svg`.
- Bản tiếng Trung song song có chủ đích: `README.zh-CN.md`, `CONTRIBUTING.zh-CN.md`, `SECURITY.zh-CN.md`, `docs/local/usage.zh-CN.md`, `local/tools/tcmcp/README.zh-CN.md`, `*-zh.svg`.

### Kiểm kê toàn repo (sổ cái "không bỏ sót")

Cách đo: `git ls-files -z | xargs -0 rg -l '\p{Han}'` trên `origin/main` 4df871ad ⇒ **1 632 file**, trong đó **103 file nhị phân** (rg tìm cả nhị phân khi được truyền đường dẫn tường minh: 74 trong `web/vscode-web`, 17 `docs/screenshots`, ảnh PNG/ICO…) ⇒ **1 529 file văn bản** (không có byte NUL trong 8 KB đầu). Đã chạy lại một bộ phân loại theo đúng các glob dưới đây: **1 529/1 529 file rơi vào đúng một nhóm, 0 file không phân loại**. (review-analysis đếm độc lập được 1 527 file văn bản — chênh lệch do cách nhận diện nhị phân/encoding; vì vậy cổng D1 không kiểm số tuyệt đối mà kiểm "mỗi file thuộc đúng một nhóm".) Cổng `han-inventory-check.mjs` (D1) mã hoá chính bảng này, nên file mới có chữ Hán không thuộc nhóm nào ⇒ CI đỏ.

> Lưu ý kỹ thuật (đã kiểm chứng): **không** dùng `git grep -P '\p{Han}'` — git trên máy build không bật PCRE UTF nên lệnh trả **0 file** (cổng sẽ "xanh" giả); `git grep -P '[\x{4e00}-\x{9fff}]'` thì lỗi. Cổng phải tự đọc `git ls-files -z`, bỏ file nhị phân (NUL trong 8 KB đầu) và thử `/\p{Script=Han}/u` trong Node, kèm **chốt an toàn**: số file văn bản có Hán tìm được = 0 ⇒ fail (phát hiện bộ quét hỏng).

| Nhóm | Số file | Glob / file | Ai canh giữ / xử lý |
|---|---|---|---|
| UI web + chatbot (khoá nguồn zh) | 174 | `web/*.{js,html,css}` (trừ `i18n*.js`), `web/app/**`, `web/extensions/**`, `chatbot/src/**/*.{js,jsx,ts,tsx,css}`, `chatbot/index.html` | cổng `strings/ast/css` của `i18n-vi-coverage.mjs`; khoảng trống → **D1** |
| Go backend (khoá nguồn zh) | 167 | `internal/**/*.go` (không test) | cổng `go` + baseline (D2); dịch → **D3–D6** |
| **Trang chọn site preview** | 1 (+ `theme.js` không chứa Hán nhưng phải sửa) | `web/previewui/index.go` (template HTML); bảng dịch nằm ở `web/previewui/theme.js` | **bỏ sót ở bản trước** — nằm ngoài cả hai cổng (cổng `go` chỉ quét `internal/**`, cổng `strings` chỉ quét file cấp 1 của `web/` + `app/` + `extensions/`). `theme.js` chỉ biết `zh|en`, bỏ qua `vi` (VI ⇒ zh hoặc en theo trình duyệt), và cả bản EN vẫn để lại tiếng Trung ở `多仓库前端预览` và `切换明暗主题` (aria-label/title). Trang được phục vụ trong preview run (`internal/preview/picker.go`, `run_preview.go`) và trong ZIP export → **D1** |
| **Chú thích reasoning của agent** | 1 | `internal/runtime/dsh_reasoning.mjs` (nhúng bằng `//go:embed`, `agent_cli.go:584`) | **bỏ sót ở bản trước** — file `.mjs` nên cổng `go` không quét. Chèn `[此尝试未完成，以上思考未用于最终回复。]` vào luồng reasoning, hiển thị trong transcript run cho mọi người dùng → **D6** |
| Tiêu đề lệnh extension VS Code | 1 | `web/extensions/agentflow-workspace/package.json` (`"新建任务终端"`; `package.nls.json` đang rỗng) | cổng `strings` báo "đã dịch" vì từ điển web có khoá, nhưng manifest extension được VS Code đọc chứ không qua DOM rewrite của trang → sửa tại nguồn bằng `%key%` + `package.nls*.json` → **D1** |
| Hướng dẫn MCP phục vụ cho người dùng | 1 | `web/mcp-setup.txt` | **D1** |
| Tài liệu dev/agent | 11 | `docs/api/**`, `AGENTS.md`, `design.md`, `e2e/README.md` | **D7** |
| Tài liệu hướng dẫn/vận hành | 26 (22 `docs/**` + 4 khác) | `docs/**/*.md` còn lại (trừ proposals/testing/plans/`*.zh-CN.md`); **thêm** `CODE_OF_CONDUCT.md` (toàn bộ bằng tiếng Trung, không có bản EN — bỏ sót ở bản trước), `docs/assets/readme/chat-home.svg` + `chat-home-dark.svg` (ảnh của `README.md` tiếng Anh, có chữ `AI 工作台`), `chatbot/src/assets/provider-logos/README.md` (1 dòng chú thích) | **D8** |
| Proposals, biên bản test, lịch sử | 12 | `docs/proposals/**` (kể cả `settings-sidebar-demo-full.html`), `docs/testing/**`, `CHANGELOG.md`, `scripts/im-sdk-probe/README.md` | **D9** (backlog) |
| Edition local | 353 | `local/**` (trừ `*.zh-CN.md`) | **D10** (backlog) |
| Metadata dev không hiển thị | 1 | `chatbot/src/harness-icon-definitions.json` (trường `note` mô tả animation — `HarnessIcon.jsx` không render) | **D12** (backlog, cùng nhóm comment) |
| Ảnh chụp màn hình raster (nhị phân, cổng bỏ qua) | 3 (đang được tài liệu EN tham chiếu) | `docs/local/assets/agent-observability-dashboard.png`, `docs/assets/node-activity-live-{light,dark}.png` | regex không đo được chữ trong ảnh → **D13** (backlog, cần thao tác thủ công chụp lại) |
| Giữ nguyên: bản tiếng Trung song song | 12 | `*.zh-CN.md`, `docs/assets/readme/*-zh*.svg` | có chủ đích (README chọn ngôn ngữ) |
| Giữ nguyên: liên kết chọn ngôn ngữ | 2 dòng | `README.md:20`, `SECURITY.md:3` (`简体中文` là nhãn liên kết tới bản zh-CN) | allowlist theo **dòng**, không theo file |
| Giữ nguyên: test & fixture | 721 | `*_test.{go,js,mjs}`, `*.test.*`, `webtest/**`, `e2e/**` (trừ `e2e/README.md`), `chatbot/tests/**`, `**/testdata/**`, `web/hui_fake_dom.js`, `internal/repo/generic_test_helpers.go` | kiểm tra khoá nguồn zh |
| Giữ nguyên: vendor / bên thứ ba | 20 (+74 nhị phân) | `web/monaco/**`, `web/vscode-web/**`, `web/vendor/**`, `third_party/**` | mã bên thứ ba (gói ngôn ngữ zh của Monaco/VS Code, tên người đóng góp trong NOTICES) |
| Giữ nguyên: công cụ i18n | 8 | `web/i18n.js`, `web/i18n-{en,vi}.js`, `scripts/i18n-*.mjs`, `scripts/cjk-sweep.mjs`, `internal/locale/**` (catalog) | chứa khoá nguồn có chủ đích |
| Giữ nguyên: migration đã áp dụng | 11 | `migrations/0*.sql` hiện có (≤ 051) | migration đã chạy là bất biến; chứa comment và bộ so khớp giá trị legacy (`LIKE '定时 · %'`, đổi tên SOP cũ ở 043). Cổng D1 liệt kê **từng file**; migration mới có chữ Hán ⇒ đỏ |
| Giữ nguyên: plan | 7 | `docs/plans/**` | plan trích chuỗi nguồn |

Không có chữ Hán trong `cmd/**`, `skills/**`, `deploy/**`, `.github/**`, `Dockerfile`, `Makefile`, `start.sh`, `compose*.yaml`, `migrations/seed/**`, `internal/httpapi/mcp_market_catalog.json`.

### Phạm vi

**Trong phạm vi (todo):**
1. Đóng 100% khoảng trống UI web/chatbot, trang chọn site preview, manifest extension VS Code, `mcp-setup.txt`; đưa các cổng i18n vào CI; thêm cổng kiểm kê toàn repo (D1).
2. Backend nói được tiếng Việt cho thông điệp người-dùng-thấy, tách khỏi ngôn ngữ nội dung/prompt; catalog VI; cổng Go có baseline (D2).
3. Mọi chuỗi Go người-dùng-thấy có bản EN + VI, chia theo vùng (D3–D6). Chuỗi zh-only của prompt agent có bản EN. Asset runtime nhúng (`internal/runtime/dsh_reasoning.mjs`) theo ngôn ngữ nội dung (D6).
4. Tài liệu tiếng Trung trong `docs/` (trừ proposals/testing), `AGENTS.md`, `design.md`, `e2e/README.md`, `docs/api/openapi.yaml`, `CODE_OF_CONDUCT.md`, ảnh SVG của `README.md` tiếng Anh dịch sang tiếng Anh (D7, D8).

**Ngoài phạm vi / không làm:**
- Không xoá tiếng Trung khỏi mã nguồn: **tiếng Trung vẫn là ngôn ngữ nguồn (khoá dịch)** của UI và `Text(zh,en)` — đúng kiến trúc upstream, giữ khả năng sync upstream. "Dịch" = mọi chuỗi có bản EN + VI được hiển thị.
- Không đổi dữ liệu người dùng đã lưu (tên issue, nội dung chat bằng tiếng Trung).
- Không dịch test fixture / assertion tiếng Trung trong `*_test.go`, `*_test.js`, `webtest/`, `e2e/`, `chatbot/tests/` — chúng kiểm tra khoá nguồn tiếng Trung.
- Không đụng các bản `*.zh-CN.md` / `*-zh.svg` song song có chủ đích.
- Không sửa migration SQL đã áp dụng, mã vendor/bên thứ ba (nhóm "Giữ nguyên" trong sổ cái, mỗi nhóm có lý do).
- Backlog (cần quyết/giai đoạn sau/thủ công): proposals & biên bản test (D9), `local/` (D10), bản tiếng Việt của tài liệu và prompt agent (D11), comment code + metadata dev (D12), chụp lại ảnh raster (D13). Các nhóm này **vẫn nằm trong sổ cái** (danh sách pending của cổng D1) nên không bị quên.

### Domain model (dịch)

- **Khoá nguồn (zh)**: chuỗi tiếng Trung trong code. Duy nhất định danh một thông điệp (kể cả format `%s/%d`).
- **Catalog**: map khoá zh → bản dịch, theo locale.
  - Web: `web/i18n-en.js`, `web/i18n-vi.js` (frontend sở hữu, runtime DOM rewrite).
  - Backend: `messages.en.json` + **mới** `internal/locale/catalog/{en,vi}/<vùng>.json` (backend sở hữu).
  - Bản EN cũng có thể nằm inline ở tham số thứ hai của `Text(zh,en)`.
- **Ngôn ngữ nội dung (content language)** `zh|en`: lưu trong run/job/task, quyết ngôn ngữ prompt agent & thông báo bất đồng bộ.
- **Ngôn ngữ hiển thị (display language)** `zh|en|vi`: theo request, quyết ngôn ngữ thông điệp trả về trình duyệt.
- **Allowlist**: chuỗi Hán hợp lệ không cần dịch (bộ so khớp đầu vào, giá trị legacy lưu DB…), mỗi mục có lý do.
- **Baseline** (mới): danh sách chuỗi Go chưa dịch được phép tồn tại tạm, theo vùng; mỗi Dn phải xoá sạch baseline của vùng mình; mục mới ngoài baseline ⇒ CI đỏ.

### Giả định & câu hỏi mở

- A1: "en/vi" nghĩa là UI/thông điệp có **cả hai** bản; tài liệu dev/operator chỉ cần **tiếng Anh** (ngôn ngữ chuẩn của repo, như `README.md`, `docs/deployment.md`). Bản VI tài liệu → D11 (backlog, owner quyết).
- A2: Prompt gửi agent: người dùng VI nhận prompt **tiếng Anh** (VI fallback EN); agent vẫn được brief yêu cầu ngôn ngữ báo cáo riêng. Prompt VI → D11.
- A3: Dịch tài liệu tại chỗ (thay tiếng Trung bằng tiếng Anh) chấp nhận chi phí xung đột khi sync upstream (`docs/upstream-sync.md`); owner có thể phủ quyết khi review plan-PR.
- Q1 (D10): `local/` có cần dịch không, và theo chiến lược nào (thay tại chỗ hay thêm edition EN)? — ảnh hưởng hành vi skill và bản phát hành npm riêng.
- Q2 (D11): có cần bản tiếng Việt cho tài liệu và prompt agent không?

## Quyết định (2026-12-21, Planner; chờ owner duyệt qua review plan-PR)

1. **Giữ kiến trúc "zh là khoá nguồn + catalog theo locale"** cho cả web lẫn Go. Loại: viết lại sang i18n key trừu tượng (`t('issue.create.title')`) — churn toàn repo, phá sync upstream, không cần cho mục tiêu.
2. **Tách ngôn ngữ hiển thị khỏi ngôn ngữ nội dung ở backend**: thêm `locale.Vietnamese = "vi"` chỉ là **biến thể hiển thị của tiếng Anh**:
   - `Text(zh, en)` với `vi` ⇒ `catalog.vi[zh]`, thiếu thì `en` (không bao giờ rơi về `zh`).
   - `Message(text)` với `vi` ⇒ `catalog.vi[text]` ⇒ `catalog.en[text]` ⇒ `text`.
   - Thêm `func (l Language) Content() Language` (`vi→en`) và `IsEnglish()` (true cho `en|vi`); mọi chỗ **lưu** ngôn ngữ hoặc chọn prompt dùng `Content()`; mọi so sánh `== locale.English` (56 chỗ non-test) đổi sang `IsEnglish()`; `FromContext` nhận `vi`.
   - Loại (a): thêm `vi` như ngôn ngữ đầy đủ — mọi chỗ `!= English ⇒ zh` sẽ đưa prompt/thông báo về tiếng Trung, và dữ liệu lưu `vi` bị `FromContext` đọc thành `Default()`. Loại (b): server trả zh cho người dùng VI rồi để từ điển web dịch — prompt agent thành tiếng Trung, và thông điệp có tham số không khớp khoá. Loại (c): từ điển VI web thêm khoá tiếng Anh — sẽ viết lại cả nội dung người dùng gõ bằng tiếng Anh.
3. **Catalog backend chia file theo vùng** `internal/locale/catalog/{en,vi}/{core,httpapi,assistant,bots,engine}.json`, nạp bằng `//go:embed`, gộp khi khởi tạo, **trùng khoá khác bản dịch ⇒ panic trong test** (giúp các Dn chạy song song không sửa chung một file). `messages.en.json` hiện tại chuyển thành `catalog/en/core.json` (D2).
4. **Cổng Go dùng baseline theo vùng** `scripts/i18n-go-baseline/<vùng>.txt` (D2 tạo bằng script `--write-baseline`); CI fail nếu có chuỗi mới ngoài baseline/allowlist; D3–D6 phải làm rỗng file baseline của mình. Loại: sửa hết 1 642 chuỗi trong một MR (> 3 000 dòng, không review được).
5. **Prompt agent**: chuỗi zh-only trong file prompt được thêm bản EN (`Text`), không cần VI (VI fallback EN). Các file prompt thuần agent liệt kê trong `GO_PROMPT_FILES` của cổng (cần EN, miễn VI) — có lý do từng file.
6. **Tài liệu dịch sang tiếng Anh tại chỗ** (A1, A3); bản `*.zh-CN.md`/`*-zh.svg` song song giữ nguyên. Proposals/biên bản test/CHANGELOG lịch sử để giai đoạn sau (D9).
7. **CI**: thêm job i18n (node, không cần trình duyệt) chạy `i18n-vi-check.mjs` + `i18n-vi-coverage.mjs` (sau D2: kể cả `go`) + `han-inventory-check.mjs` trong `.github/workflows/platform.yml`.
8. **Cổng kiểm kê toàn repo cấp file** (`scripts/han-inventory-check.mjs`, D1) thay cho cổng tài liệu riêng của D8 ở bản trước: liệt kê mọi file văn bản git theo dõi có chữ Hán (`git ls-files` + Node `/\p{Script=Han}/u`, bỏ nhị phân; không dùng `git grep -P` vì trả 0 file khi PCRE không bật UTF), mỗi file phải khớp đúng một nhóm trong `scripts/han-inventory/groups.json` (glob + lý do + "cổng chi tiết" nếu có) hoặc nằm trong `scripts/han-inventory/pending-<Dn>.txt`. File pending không còn chữ Hán ⇒ báo `stale` và fail (buộc Dn xoá dòng của mình). Mỗi Dn chỉ sửa file pending **của mình** ⇒ không xung đột khi chạy song song. Lý do: cổng chi tiết (`strings`, `go`, tài liệu) chỉ thấy đường dẫn đã biết; bản trước của plan bỏ sót đúng những file ngoài các đường dẫn đó. Loại: chỉ dựa vào danh sách file trong plan (không chặn được file mới); quét Hán từng dòng toàn repo (trùng lặp với cổng chi tiết, false positive ở khoá nguồn).
9. **Plan được sửa theo review (2026-12-21)**: bổ sung các bề mặt bị bỏ sót — trang chọn site preview (`web/previewui/**`) và chú thích reasoning nhúng (`internal/runtime/dsh_reasoning.mjs`), kèm `CODE_OF_CONDUCT.md`, ảnh SVG của README EN, tiêu đề lệnh extension VS Code, metadata icon, ảnh raster — và cổng kiểm kê (quyết định 8) để không lặp lại.

## Architecture note

- **Hình dạng hiện có (giữ):** Go monorepo — `internal/httpapi` (handler theo domain, xem `AGENTS.md`) phục vụ API + nhúng web tĩnh (`web/embed.go`); `web/` là UI-only (vanilla JS, không business logic) gọi `/api/*`; `chatbot/` (React/Vite) build và nhúng; backend service = engine/runner/runtime/repo. i18n frontend nằm hoàn toàn ở frontend (dictionary + DOM rewrite); i18n backend nằm ở `internal/locale`. Không thêm service mới, không đưa logic dịch vào handler.
- **Contract:**
  - HTTP: header `X-LoopForge-Language: zh|en|vi` (mới chấp nhận `vi`) và cookie `loopforge_lang` (fork đặt `vi|en` thay vì luôn `en`). Thông điệp `error`/text trong JSON response được trả theo **ngôn ngữ hiển thị**. Backward compatible: client upstream gửi `zh|en` không đổi hành vi; giá trị lạ vẫn rơi về `Accept-Language`/`Default()`. Ghi vào `docs/api/README.md` (D2).
  - Dữ liệu lưu: trường `Language` của run/job/task/bot chat **chỉ nhận `zh|en`** (`Content()`), không migration.
  - Catalog: JSON phẳng `{"<zh>":"<bản dịch>"}`, placeholder `%s/%d/%q/%v` phải trùng số lượng/thứ tự với khoá (kiểm tra trong `i18n-vi-check.mjs` mở rộng + Go test).
- **Ranh giới:** `internal/locale` là nơi duy nhất biết catalog; package khác chỉ gọi `lang.Text/Message`. Handler lấy `lang := locale.Request(c.Request)`; code nền (engine/notification) lấy `locale.FromContext(ctx)` hoặc ngôn ngữ nội dung đã lưu.
- **Reuse:** từ điển web VI/EN đã có khoá cho ~230 chuỗi Go zh-only ⇒ script seed bản dịch catalog từ `web/i18n-{en,vi}.js` khi khoá trùng (giữ nhất quán thuật ngữ). Glossary/acronym/calque rules của `scripts/i18n-vi-check.mjs` áp dụng cho catalog Go.
- **Evolution:** ổn định: khoá zh, header/cookie, định dạng catalog, baseline cơ chế. Có thể đổi về sau: thêm locale mới chỉ cần thêm thư mục `catalog/<lang>/` + giá trị `Language`; có thể chuyển prompt sang VI (D11) mà không đổi API.
- **Clean-code bar & debt policy:** không hardcode chuỗi Hán mới ngoài `Text(zh,en)`/catalog/allowlist (cổng chặn); không thêm `if lang == "vi"` rải rác — mọi phân nhánh ngôn ngữ đi qua `internal/locale`. Nợ cho phép tạm: baseline theo vùng (trả hết khi D3–D6 merge; trigger: file baseline phải rỗng trước khi plan chuyển `done`); `GO_PROMPT_FILES` miễn VI (trả nếu owner chọn D11).
- **Rủi ro kiến trúc:** (1) ngôn ngữ lưu bị đổi thành `vi` ⇒ prompt rơi về zh — giảm bằng `Content()` + test "run tạo từ request vi lưu `en`, prompt tiếng Anh"; (2) xung đột sync upstream khi bọc chuỗi bằng `Text` — thay đổi cục bộ, cùng mẫu upstream đang dùng, nên merge được; (3) catalog lớn — embed JSON ~100 KB, nạp một lần lúc init.

## Hạng mục

### Checklist

| Dn | Tiêu đề | Size | Trạng thái | Lý do (bắt buộc nếu backlog/dropped) | Lý do tách (bắt buộc nếu S) | Deps |
|---|---|---|---|---|---|---|
| D1 | UI web + chatbot + trang preview + extension: đóng mọi chuỗi còn sót, `mcp-setup.txt` EN/VI, cổng i18n + cổng kiểm kê toàn repo vào CI | L | todo | — | — | — |
| D2 | Backend: ngôn ngữ hiển thị `vi`, catalog theo vùng, cổng Go có baseline | L | todo | — | — | D1 |
| D3 | Go `httpapi` lõi (catalog/project/issue/schedule/skill/platform/evolution/token/sync…) EN+VI | L | todo | — | — | D2 |
| D4 | Go `httpapi` assistant / conversation (`assistant_*`, `agent_tool_*`, `clarify_session`) EN+VI | L | todo | — | — | D2 |
| D5 | Bot, IM, stream & thông báo (`bot_*`, `stream.go`, `botinteraction`, `notification`, `repo/notifications.go`) EN+VI | L | todo | — | — | D2 |
| D6 | Engine & package nền (`engine`, `domain`, `evolution`, `runtime` kể cả `dsh_reasoning.mjs`, `runner`, `gitwork`, `schedule`, `runeval`, `preview`, `repo` còn lại, `knowledge`, `tracker`) EN+VI, prompt EN | L | todo | — | — | D2 |
| D7 | Tài liệu dev/agent sang EN: `docs/api/**`, `openapi.yaml`, `AGENTS.md`, `design.md`, `e2e/README.md` | L | todo | — | — | — |
| D8 | Tài liệu hướng dẫn/vận hành sang EN: `docs/*.md`, `docs/local/*.md`, `CODE_OF_CONDUCT.md`, SVG README EN, README provider-logos | L | todo | — | — | — |
| D9 | Proposals, biên bản test, CHANGELOG lịch sử sang EN | L | backlog | để giai đoạn sau: tài liệu lịch sử, không ai dùng khi vận hành; ≈1 900 dòng Hán | — | D1 |
| D10 | `local/` (Classic/Portable skills, tcmcp, devflow CLI) | L | backlog | cần owner quyết (Q1): đổi hành vi skill agent và bản phát hành npm riêng; chiến lược thay tại chỗ hay thêm edition EN | — | D1 |
| D11 | Bản tiếng Việt cho tài liệu và prompt agent | L | backlog | cần owner quyết (Q2): mặc định EN cho tài liệu/prompt (A1, A2) | — | D7, D8, D6 |
| D12 | Comment code tiếng Trung (≈103 dòng Go, ≈335 dòng JS) + metadata dev (`harness-icon-definitions.json` `note`) sang EN | M | backlog | tuỳ chọn / nice-to-have: không hiển thị cho người dùng, tăng xung đột sync upstream | — | D3, D4, D5, D6 |
| D13 | Chụp lại 3 ảnh raster được tài liệu EN tham chiếu nếu có UI tiếng Trung | S | backlog | cần thao tác thủ công: chạy UI thật và chụp màn hình; regex không đo được chữ trong ảnh | thao tác thủ công ngoài code, không gộp được vào MR dịch | D1 |

Thứ tự: D1 → D2 (nền tảng) → D3, D4, D5, D6 chạy song song (mỗi Dn sở hữu file catalog + baseline + pending riêng). D7, D8 độc lập, chạy song song bất kỳ lúc nào (nếu merge sau D1 thì xoá `scripts/han-inventory/pending-D7.txt`/`pending-D8.txt` của mình; nếu merge trước D1 thì D1 sinh pending từ cây hiện tại nên không có file đó).

### D1 — UI web + chatbot + trang preview + extension: đóng mọi chuỗi còn sót, `mcp-setup.txt` EN/VI, cổng i18n + cổng kiểm kê toàn repo vào CI
- Trạng thái: todo
- **Goal:** Mọi bề mặt frontend (console web, chatbot, trang chọn site preview, extension VS Code, hướng dẫn MCP) không còn chữ Hán ở VI/EN; `i18n-vi-coverage.mjs --skip=go` và cổng kiểm kê toàn repo chạy trong CI để không file nào có chữ Hán lọt ra ngoài sổ cái.
- **Acceptance Criteria:**
  - 15 chuỗi `strings` (approvals.js ×13, runs.js `%s紧急`, workbench.js Claude OAuth) có bản EN + VI; `ast` 0 leftover (chip urgent `runs.js:311` dịch được — tách chữ "紧急" thành text node riêng hoặc thêm khoá pattern).
  - Mở hộp quyết định "gate dừng auto-rework" (approvals) ở VI và EN không còn chữ Hán (test jsdom).
  - **Trang chọn site preview** (`web/previewui`): `theme.js` nhận `zh|en|vi` từ `localStorage['loopforge.lang']`, từ message `loopforge:preview-theme` của trang cha và từ `navigator.language` (`vi*` ⇒ `vi`, mặc định `en` khi không phải zh); **mọi** chuỗi hiển thị trong template `index.go` — `<title>`, eyebrow `多仓库前端预览`, nút đổi theme (`aria-label`/`title` `切换明暗主题`), tiêu đề, số site, mô tả, ô tìm (placeholder + `aria-label`), nút "打开预览", thông báo rỗng — có bản EN và VI; `<html lang>` theo ngôn ngữ. Test: render `WriteIndex` với 1 và 3 site, chạy `theme.js` trong jsdom với `vi`/`en` ⇒ không còn chữ Hán trong text node + thuộc tính `aria-label|title|placeholder`; với `zh` giữ nguyên tiếng Trung.
  - **Extension VS Code**: `package.json` dùng `"title": "%agentflow.newTerminal.title%"` (và mọi chuỗi contributes khác), `package.nls.json` = EN, thêm `package.nls.vi.json` (và `package.nls.zh-cn.json` giữ bản Trung cho upstream). Test Go/JS đọc manifest ⇒ không còn chữ Hán trong `package.json`, mọi `%key%` có trong `package.nls.json` và `package.nls.vi.json`.
  - `web/mcp-setup.txt` có bản EN và VI được phục vụ theo ngôn ngữ UI (vd `mcp-setup.en.txt`, `mcp-setup.vi.txt`, chọn ở nơi đang tải file); `TestMCPSetupInstructionsAreEmbedded` cập nhật cho cả hai bản (giữ yêu cầu "LoopForge", không "AgentFlow").
  - Check `shadow` chạy được: `webtest/package.json` có `jsdom` (đã có thì script hướng dẫn `npm ci`) và CI cài nó.
  - **Cổng kiểm kê toàn repo** `scripts/han-inventory-check.mjs`: lấy danh sách bằng `git ls-files -z` + đọc từng file trong Node, bỏ file nhị phân (NUL trong 8 KB đầu), khớp `/\p{Script=Han}/u` (**không** dùng `git grep -P` — xem lưu ý ở mục Kiểm kê); fail nếu tổng số file văn bản có Hán = 0 (chốt chống bộ quét hỏng); **không** khoá cứng tổng số file (số đếm lệch theo công cụ/cách nhận diện nhị phân: analyze đếm 1 529, review-analysis đếm 1 527) — điều kiện đúng là **mọi** file văn bản có Hán thuộc **đúng một** nhóm/pending và in ra tổng số + số theo nhóm để đối chiếu; mã hoá đúng các nhóm của bảng "Kiểm kê toàn repo" trong `scripts/han-inventory/groups.json` (mỗi nhóm: glob, lý do, cổng chi tiết nếu có; allowlist cấp **dòng** cho `README.md`/`SECURITY.md` liên kết `简体中文`; migration liệt kê **từng file** hiện có); file còn việc nằm trong `scripts/han-inventory/pending-{D6,D7,D8,D9,D10,D12}.txt` sinh bằng `--write-pending` từ cây hiện tại. Fail khi: file có chữ Hán không thuộc nhóm/pending nào; file thuộc hai nhóm; dòng pending trỏ tới file không còn chữ Hán (`stale`); dòng allowlist cấp dòng không còn khớp. Sau D1, `web/previewui/**`, `web/mcp-setup*.txt`, `web/extensions/**/package.json` **không** nằm trong pending.
  - CI (`.github/workflows/platform.yml`) có bước `node scripts/i18n-vi-check.mjs`, `node scripts/i18n-vi-coverage.mjs --skip=go` và `node scripts/han-inventory-check.mjs` (exit≠0 ⇒ đỏ).
  - `node scripts/i18n-vi-check.mjs` vẫn 0.
- **Files:** `web/i18n-en.js`, `web/i18n-vi.js`, `web/app/runs.js` (chỉ phần chip urgent), `web/app/approvals.js` (nếu cần tách chuỗi ghép), `web/previewui/{index.go,theme.js,index_test.go}` + test jsdom mới `web/previewui_i18n_test.js`, `web/extensions/agentflow-workspace/{package.json,package.nls.json,package.nls.vi.json,package.nls.zh-cn.json}`, `web/mcp-setup.txt` → `web/mcp-setup.{en,vi}.txt` + nơi tải nó, `web/embed.go`, `web/syntax_test.go`, `web/brand_test.go`, `webtest/package.json`(+lock), `scripts/i18n-vi-coverage.mjs` (nếu cần sửa phát hiện), `scripts/han-inventory-check.mjs` (mới), `scripts/han-inventory-check.test.mjs` (mới), `scripts/han-inventory/**` (mới), `.github/workflows/platform.yml`, test mới `web/i18n_gate_gaps_test.js`.
- **Cách làm chính:** thêm khoá vào từ điển theo đúng quy ước pattern `%s` của `web/i18n.js`; với chuỗi ghép icon+chữ, đưa chữ vào `<span>` riêng để DOM rewrite khớp. Trang preview **không** tải `web/i18n.js` (chạy cả trong ZIP export tĩnh) ⇒ giữ bảng dịch inline trong `theme.js` dạng `{en:{…}, vi:{…}}` theo `data-i18n-key` (thêm key cho mọi phần tử còn thiếu: `eyebrow`, `theme-toggle`, `search`, `empty`, `count`), thay nhánh `if (lang !== 'en') return` bằng tra bảng; không thêm phụ thuộc. Manifest extension dùng cơ chế NLS chuẩn của VS Code. Cổng kiểm kê là script node thuần (không cần trình duyệt), có `--write-pending` và `--json`. Thêm job node trong `platform.yml` (setup-node, `npm ci` ở `webtest/`, chạy 3 script).
- **Test cần có:** test jsdom cho approvals rework-limit dialog & chip urgent ở VI/EN (mở rộng `web/approval_rework_limit_test.js`, `web/run_queue_test.js`); test trang preview ở `zh|en|vi` (Go render + jsdom); test manifest/NLS extension; test Go nhúng `mcp-setup.{en,vi}.txt`; `scripts/han-inventory-check.test.mjs` (file lạ ⇒ fail, pending stale ⇒ fail, nhị phân bỏ qua, allowlist dòng, bộ quét trả 0 file ⇒ fail); chính các cổng trong CI.
- **Deps:** — · **Size:** L (≈700–900 dòng, phần lớn là từ điển + script cổng + test) · **Lane:** ui + infra
- **Architecture fit:** dùng cơ chế dictionary + DOM rewrite có sẵn cho console/chatbot; trang preview giữ cơ chế inline `data-i18n-key` sẵn có, chỉ mở rộng sang `vi`; không đổi API.
- **Ngoài phạm vi:** chuỗi đến từ backend Go (D2–D6); bật check `go` trong CI (D2); `dsh_reasoning.mjs` (D6); tài liệu (D7, D8).

### D2 — Backend: ngôn ngữ hiển thị `vi`, catalog theo vùng, cổng Go có baseline
- Trạng thái: todo
- **Goal:** Server trả thông điệp người-dùng-thấy bằng tiếng Việt cho người dùng VI (và EN cho EN) mà không đổi ngôn ngữ nội dung/prompt đã lưu; có cổng Go chặn chuỗi Hán mới.
- **Acceptance Criteria:**
  - `locale.Vietnamese = "vi"`; `Request(r)` nhận `vi` từ `X-LoopForge-Language` và cookie `loopforge_lang`; `Accept-Language: vi…` ⇒ `vi`.
  - `Text(zh,en)` với `vi` trả `catalog.vi[zh]` hoặc `en`; không bao giờ trả `zh`. `Message()` với `vi` theo thứ tự vi → en → text.
  - `Content()`/`IsEnglish()` có; mọi chỗ lưu `Language` (run `ExecutionContext.Language`, schedule job, assistant task, issue analysis, bot chat) lưu `Content()`; mọi `== locale.English` non-test đổi sang `IsEnglish()`. Test: tạo run/schedule job từ request `vi` ⇒ lưu `en`, prompt tiếng Anh.
  - `web/boot.js` đặt `loopforge_lang` = ngôn ngữ UI (`vi|en`); `chatbot/src/api.js` gửi header cả khi `vi`.
  - `internal/locale/catalog/{en,vi}/*.json` nạp bằng embed; `messages.en.json` chuyển thành `catalog/en/core.json` và có `catalog/vi/core.json` cho đủ 210 khoá; trùng khoá khác giá trị giữa các file ⇒ test fail; placeholder parity được kiểm.
  - Script seed (`scripts/i18n-go-seed.mjs`) điền bản dịch catalog từ `web/i18n-{en,vi}.js` khi khoá trùng.
  - `scripts/i18n-vi-coverage.mjs` check `go` mới: chuỗi Hán OK nếu (a) trong allowlist, (b) là arg zh của `Text()` và có khoá trong `catalog/vi` (hoặc file thuộc `GO_PROMPT_FILES`), (c) đi qua `Message()` và có khoá en+vi. Còn lại phải nằm trong `scripts/i18n-go-baseline/{httpapi,assistant,bots,engine}.txt` (tạo bằng `--write-baseline`); chuỗi mới ngoài baseline ⇒ fail; mục baseline đã được sửa nhưng chưa xoá ⇒ cảnh báo "stale". Bỏ qua `*_test.go` và `generic_test_helpers.go`.
  - `i18n-vi-check.mjs` kiểm cả `internal/locale/catalog/**/*.json`.
  - CI bỏ `--skip=go` (bước của D1); nhóm "Go backend" trong `scripts/han-inventory/groups.json` ghi cổng chi tiết là `go` (thay cho ghi chú "chờ D2").
  - `docs/api/README.md` ghi contract header/cookie `vi`.
- **Files:** `internal/locale/{locale.go,messages.go,locale_test.go}`, `internal/locale/catalog/**` (mới; xoá `messages.en.json`), các chỗ `locale.English`/lưu `Language` trong `internal/httpapi`, `internal/engine`, `internal/repo`, `internal/domain` (chỉ dòng so sánh/gán ngôn ngữ), `web/boot.js`, `chatbot/src/api.js`, `scripts/i18n-vi-coverage.mjs`, `scripts/i18n-vi-coverage.test.mjs`, `scripts/i18n-vi-check.mjs`, `scripts/i18n-go-seed.mjs` (mới), `scripts/i18n-go-baseline/*.txt` (mới), `scripts/han-inventory/groups.json` (chỉ nhóm Go), `.github/workflows/platform.yml`, `docs/api/README.md` (chỉ mục ngôn ngữ).
- **Cách làm chính:** `type catalog map[Language]map[string]string`; `loadCatalog(fs embed.FS)`; `func (l Language) Text(zh,en string) string { switch l.resolved() { case English: return en; case Vietnamese: if v,ok:=vi[zh];ok{return v}; return en }; return zh }`. Đổi so sánh bằng `gofmt -r`/sửa tay có review.
- **Test cần có:** `locale_test.go` (header/cookie/Accept-Language vi, Text/Message fallback, Content, catalog trùng khoá, placeholder parity); test httpapi một endpoint lỗi trả VI; test engine/repo lưu `en` khi request `vi`; `scripts/i18n-vi-coverage.test.mjs` cho baseline/stale/prompt-file; Go test hiện có xanh.
- **Deps:** D1 (cùng sửa `platform.yml`, `i18n-vi-coverage.mjs`) · **Size:** L · **Lane:** backend + contract + infra
- **Architecture fit:** giữ `internal/locale` là điểm duy nhất; contract header mở rộng tương thích ngược.
- **Ngoài phạm vi:** dịch các chuỗi zh-only/thiếu VI của từng vùng (D3–D6).

### D3 — Go `httpapi` lõi: EN + VI
- Trạng thái: todo
- **Goal:** Mọi thông điệp người-dùng-thấy trong handler không thuộc assistant/bot/stream có bản EN và VI.
- **Acceptance Criteria:** `scripts/i18n-go-baseline/httpapi.txt` rỗng; check `go` không báo mục nào trong các file thuộc vùng; mọi `gin.H{"error": "<zh>"}` và `Errorf("<zh>")` trả về client đổi thành `lang.Text(zh,en)` (hoặc `Message`) với khoá VI trong `catalog/vi/httpapi.json`; một request mẫu mỗi handler chính (catalog, issues, projects, schedule) với `X-LoopForge-Language: vi` nhận lỗi tiếng Việt, `en` nhận tiếng Anh, `zh` giữ nguyên tiếng Trung.
- **Files:** `internal/httpapi/` các file **không** khớp `assistant_*`, `agent_tool_*`, `bot_*`, `stream*.go`, `clarify_session*.go` — chủ yếu `catalog.go`, `issues.go`, `projects.go`, `evolution_jobs.go`, `evolution_trial.go`, `skill_files.go`, `schedule.go`, `platform_settings.go`, `notifications.go`, `issue_attachments.go`, `runs*.go`, `previews*.go`, `runners*.go`, `tokens*.go`, `sync*.go`, `mcp*.go`; `internal/locale/catalog/{en,vi}/httpapi.json`; `scripts/i18n-go-baseline/httpapi.txt`; test Go cập nhật nếu assert chuỗi.
- **Cách làm chính:** trong mỗi handler lấy `lang := locale.Request(c.Request)` một lần; chuỗi trong script shell (vd `schedule.go:696` merge-check) là output cho agent ⇒ bản EN (thuộc prompt, liệt kê `GO_PROMPT_FILES` nếu cả file là prompt) hoặc allowlist có lý do.
- **Test cần có:** table test `*_i18n_test.go` cho các handler chính ở `zh|en|vi`; cổng `go` + `i18n-vi-check` xanh.
- **Deps:** D2 · **Size:** L · **Lane:** backend
- **Architecture fit:** chỉ đổi lớp trình bày thông điệp; không đổi status code/shape JSON.
- **Ngoài phạm vi:** `assistant_*` (D4), bot/stream (D5), package ngoài httpapi (D6).

### D4 — Go `httpapi` assistant / conversation: EN + VI
- Trạng thái: todo
- **Goal:** Trợ lý, hội thoại, phê duyệt tự động, cài CLI, SOP designer, workspace… trả thông điệp EN/VI.
- **Acceptance Criteria:** `scripts/i18n-go-baseline/assistant.txt` rỗng; khoá VI trong `catalog/vi/assistant.json`; chuỗi prompt gửi model (vd `assistant_conversation_attachments.go` đường dẫn đính kèm, `assistant_sop_designer*.go` hướng dẫn) có bản EN, file thuần prompt ghi vào `GO_PROMPT_FILES` có lý do; luồng "Help me approve" (`assistant_approval_review.go`) và cài CLI (`assistant_cli_install.go`) hiển thị VI trong chatbot khi UI VI (test).
- **Files:** `internal/httpapi/assistant_*.go`, `internal/httpapi/agent_tool_*.go`, `internal/httpapi/clarify_session*.go`, `internal/domain/assistant_diagnostic_analysis.go`, `internal/locale/catalog/{en,vi}/assistant.json`, `scripts/i18n-go-baseline/assistant.txt`, test liên quan.
- **Cách làm chính:** như D3; thông điệp SSE/stream sinh trong assistant dùng `lang` từ request gốc lưu trong session (`Content()` cho prompt, display lang cho text trả về).
- **Test cần có:** test i18n cho approval review, cli install, attachments ở `zh|en|vi`; cổng xanh.
- **Deps:** D2 · **Size:** L · **Lane:** backend
- **Architecture fit:** như D3.
- **Ngoài phạm vi:** `stream.go`, bot (D5).

### D5 — Bot, IM, stream & thông báo: EN + VI
- Trạng thái: todo
- **Goal:** Tin nhắn/thẻ bot IM, thông báo và luồng SSE không còn chữ Hán cho người dùng EN/VI.
- **Acceptance Criteria:** `scripts/i18n-go-baseline/bots.txt` rỗng; `locale.ForMessage(text)` nhận diện tiếng Việt (có dấu tiếng Việt ⇒ `vi`) bên cạnh Hán ⇒ `zh`, còn lại ⇒ `en`; thẻ duyệt và thông báo run gửi tới người dùng VI hiển thị tiếng Việt; thông báo bất đồng bộ (schedule/run notification) dùng ngôn ngữ nội dung đã lưu (`zh|en`) nên người dùng VI nhận EN — hành vi này được ghi trong test và mô tả MR; tài liệu ngôn ngữ bot do D8 viết (D5 không sửa `docs/**`).
- **Files:** `internal/httpapi/bot_*.go`, `internal/httpapi/stream*.go`, `internal/httpapi/discord_*.go`/`slack_*.go` (nếu có), `internal/botinteraction/**`, `internal/notification/**`, `internal/repo/notifications.go`, `internal/domain/notification_*.go`, `internal/domain/bot_*.go`, `internal/locale/locale.go` (chỉ `ForMessage`), `internal/locale/catalog/{en,vi}/bots.json`, `scripts/i18n-go-baseline/bots.txt`, test liên quan.
- **Cách làm chính:** như D3; `ForMessage` thêm regex dấu tiếng Việt; nơi dựng thẻ dùng `lang.Text`.
- **Test cần có:** test `ForMessage` (zh/en/vi); test dựng thẻ Discord/Feishu/Slack ở `vi`; test thông báo theo ngôn ngữ đã lưu; cổng xanh.
- **Deps:** D2 · **Size:** L · **Lane:** backend
- **Architecture fit:** giữ adapter kênh trong `botinteraction`; không đổi payload webhook ngoài text.
- **Ngoài phạm vi:** tài liệu `docs/im-channels.md` (D8); đồng bộ thẻ gate (plan `2026-12-21-slack-bot-gate-card-sync`).

### D6 — Engine & package nền: EN + VI, prompt EN
- Trạng thái: todo
- **Goal:** Trạng thái run, lý do chặn, lỗi engine/runtime/runner/gitwork/evolution hiển thị EN/VI; mọi prompt agent zh-only có bản EN.
- **Acceptance Criteria:** `scripts/i18n-go-baseline/engine.txt` rỗng; khoá VI trong `catalog/vi/engine.json` cho chuỗi người-dùng-thấy (sự kiện run, `UnmetIssuePrerequisites`/`IssuePrerequisitesBlockedReason`, lỗi preflight/materialize/workbranch, evolution scorer/improver/replay/trial message hiển thị trên UI); `engine/prompt.go`, `engine/node_execute.go`, `engine/sop_node.go` không còn chuỗi zh-only (đều `Text`) và nằm trong `GO_PROMPT_FILES`; run tạo với ngôn ngữ nội dung `en` có prompt không chứa chữ Hán (test quét prompt dựng được); **`internal/runtime/dsh_reasoning.mjs`** không còn chữ Hán: chú thích "lần thử chưa hoàn tất" được chèn theo ngôn ngữ nội dung của run (`zh` ⇒ bản Trung giữ trong Go qua `Text`, `en` — kể cả người dùng VI qua `Content()` — ⇒ `[This attempt did not finish; the reasoning above was not used in the final reply.]`); `scripts/han-inventory/pending-D6.txt` bị xoá.
- **Files:** `internal/engine/**`, `internal/domain/**` (trừ `notification_*`, `bot_*`, `assistant_diagnostic_analysis.go`), `internal/evolution/**`, `internal/runtime/**`, `internal/runner/**`, `internal/gitwork/**`, `internal/schedule/**`, `internal/runeval/**`, `internal/preview/**`, `internal/repo/**` (trừ `notifications.go`; không sửa `generic_test_helpers.go`), `internal/knowledge/**`, `internal/tracker/**` (`internal/runtime/**` ở trên gồm cả `dsh_reasoning.mjs` và `agent_cli.go`), `internal/locale/catalog/{en,vi}/engine.json`, `scripts/i18n-go-baseline/engine.txt`, `scripts/han-inventory/pending-D6.txt` (xoá).
- **Cách làm chính:** như D3; chuỗi Hán là **bộ so khớp đầu vào/legacy lưu DB** giữ nguyên + thêm vào `GO_HAN_ALLOWLIST` có lý do (theo mẫu hiện có). `dsh_reasoning.mjs`: thay literal bằng placeholder (vd `__LF_ABANDONED_NOTE__`); `agent_cli.go` dựng data URL theo ngôn ngữ nội dung (`dshReasoningModuleURL(lang)` thay biến package-level, cache 2 bản `zh|en`), chuỗi nằm trong Go ⇒ được cổng `go` canh giữ.
- **Test cần có:** test quét prompt EN không Hán (node_execute/prompt); test `dshReasoningModuleURL` giải mã base64 ⇒ `en` không chứa chữ Hán, `zh` chứa bản Trung, không còn placeholder; test `IssuePrerequisitesBlockedReason` ở `vi`; cập nhật test đang assert chuỗi Trung khi ngôn ngữ `en`; cổng xanh.
- **Deps:** D2 · **Size:** L (nếu > ~1 000 dòng, tách `evolution/**` thành MR thứ hai cùng Dn) · **Lane:** backend
- **Architecture fit:** engine vẫn chọn prompt theo ngôn ngữ nội dung (`Content()`), không biết `vi`.
- **Ngoài phạm vi:** prompt tiếng Việt (D11); `repo/notifications.go` (D5).

### D7 — Tài liệu dev/agent sang EN
- Trạng thái: todo
- **Goal:** Tài liệu API và hướng dẫn cho agent/dev không còn tiếng Trung.
- **Acceptance Criteria:** `rg '\p{Han}'` trên các file trong Files chỉ còn ví dụ cố ý là chuỗi nguồn (vd khoá zh minh hoạ, có chú thích EN bên cạnh); `docs/api/openapi.yaml` vẫn parse được (test/validator hiện có xanh); `AGENTS.md` giữ nguyên quy tắc (dịch nghĩa, không đổi nội dung quy tắc; repo/handler table giữ tên định danh); link nội bộ không gãy.
- **Files:** `docs/api/*.md`, `docs/api/openapi.yaml`, `AGENTS.md`, `design.md`, `e2e/README.md`, `scripts/han-inventory/pending-D7.txt` (xoá nếu tồn tại).
- **Cách làm chính:** dịch tại chỗ, giữ cấu trúc heading/anchor; thuật ngữ theo glossary (`LOOP`, `SOP`, `run`, `gate`…) như `scripts/i18n-vi-check.mjs`/`cjk-sweep.mjs`.
- **Test cần có:** test/validator openapi hiện có; `node scripts/han-inventory-check.mjs` xanh sau khi xoá pending-D7 (nếu D1 đã merge).
- **Deps:** — · **Size:** L (≈890 dòng Hán) · **Lane:** docs
- **Architecture fit:** tài liệu; không đổi code.
- **Ngoài phạm vi:** `docs/*.md` khác (D8), proposals/testing (D9), `docs/api/README.md` mục ngôn ngữ do D2 thêm (D7 dịch phần còn lại; nếu D2 merge trước, D7 rebase).

### D8 — Tài liệu hướng dẫn/vận hành sang EN
- Trạng thái: todo
- **Goal:** Hướng dẫn người dùng/operator trong `docs/`, quy tắc cộng đồng và ảnh của README tiếng Anh không còn tiếng Trung.
- **Acceptance Criteria:**
  - `rg '\p{Han}'` sạch trên Files (trừ khoá nguồn minh hoạ có chú thích EN).
  - `CODE_OF_CONDUCT.md` bằng tiếng Anh; bản Trung hiện tại chuyển thành `CODE_OF_CONDUCT.zh-CN.md` và hai bản có dòng chọn ngôn ngữ như `SECURITY.md`.
  - `docs/assets/readme/chat-home.svg` + `chat-home-dark.svg`: chữ `AI 工作台` thay bằng `AI Workbench` (SVG vẫn hợp lệ; README hiển thị đúng).
  - `chatbot/src/assets/provider-logos/README.md` không còn chữ Hán.
  - Mục ngôn ngữ bot (EN/VI, `ForMessage`) có trong `docs/im-channels.md`.
  - `scripts/han-inventory/pending-D8.txt` bị xoá (nếu D1 đã merge) và `node scripts/han-inventory-check.mjs` xanh.
- **Files:** `docs/im-channels.md`, `docs/rsi-workbench.md`, `docs/conversation-workspaces.md`, `docs/conversation-native-cli.md`, `docs/runner-login-refresh.md`, `docs/external-workflow-usage.md`, `docs/KNOWLEDGE_*.md`, `docs/token-pricing.md`, `docs/ai-scheduled-task-capabilities.md`, `docs/weknora-knowledge-guide.md`, `docs/bot-sop-controls.md`, `docs/deployment.md`, `docs/discord-bot.md`, `docs/sop-conditional-routing.md`, `docs/issue-dependencies*.md`, `docs/local/{architecture,compatibility,editions,usage}.md`, `CODE_OF_CONDUCT.md`, `CODE_OF_CONDUCT.zh-CN.md` (mới), `docs/assets/readme/chat-home.svg`, `docs/assets/readme/chat-home-dark.svg`, `chatbot/src/assets/provider-logos/README.md`, `scripts/han-inventory/pending-D8.txt` (xoá).
- **Cách làm chính:** như D7. Không cần script CI riêng: cổng kiểm kê toàn repo (D1) đã chặn tài liệu mới có chữ Hán ngoài nhóm giữ nguyên.
- **Test cần có:** `node scripts/han-inventory-check.mjs`; kiểm tra XML hợp lệ của 2 SVG (`xmllint --noout` hoặc test node nhỏ nếu repo có sẵn).
- **Deps:** — · **Size:** L (≈970 dòng Hán) · **Lane:** docs
- **Architecture fit:** tài liệu; không đổi code.
- **Ngoài phạm vi:** D7 files, D9; ảnh raster (D13).

### D9 — Proposals, biên bản test, CHANGELOG lịch sử sang EN
- Trạng thái: backlog — để giai đoạn sau: tài liệu lịch sử, không dùng khi vận hành; ≈1 900 dòng Hán (`docs/proposals/*` 1 533, `docs/testing/*` 333, `CHANGELOG.md` 33, `scripts/im-sdk-probe/README.md` 32).
- Goal/AC: các file trên (kể cả `docs/proposals/settings-sidebar-demo-full.html`, 395 dòng) không còn Hán; `scripts/han-inventory/pending-D9.txt` bị xoá. Files: như liệt kê + `pending-D9.txt`. Test: `han-inventory-check.mjs`. Deps: D1. Size: L (có thể 2 MR). Lane: docs.

### D10 — `local/`
- Trạng thái: backlog — cần owner quyết (Q1): skill/agent prompt của edition Classic/Portable, `tcmcp` web, `devflow_cli`; test hồi quy khẳng định chuỗi Trung; phát hành npm riêng. Cần chọn thay tại chỗ hay thêm edition/locale EN.
- Goal/AC (dự kiến): sau khi owner chọn chiến lược, `local/**` (353 file văn bản; trừ `README.zh-CN.md`) không còn Hán ở bề mặt người dùng/agent; `python3 scripts/build-classic-hosts.py --check`, `scripts/validate.sh`, `smoke-install.sh` xanh; `pending-D10.txt` rỗng/xoá (hoặc chuyển nhóm giữ nguyên có lý do nếu owner chọn edition EN song song). Files: `local/**`, `scripts/han-inventory/pending-D10.txt`. Size: L (≈1 500 dòng, có thể 2 Dn). Lane: content + local. Deps: D1.

### D11 — Bản tiếng Việt cho tài liệu và prompt agent
- Trạng thái: backlog — cần owner quyết (Q2); mặc định A1/A2 là EN.
- Goal/AC (dự kiến): `docs/*.vi.md` cho hướng dẫn người dùng chính; prompt `vi` qua `catalog/vi/engine.json` + bỏ miễn `GO_PROMPT_FILES`; ngôn ngữ nội dung cho phép `vi`. Deps: D6, D7, D8. Size: L. Lane: docs + backend.

### D12 — Comment code tiếng Trung sang EN
- Trạng thái: backlog — tuỳ chọn / nice-to-have: không hiển thị cho người dùng; tăng xung đột khi sync upstream.
- Goal/AC: comment `//` có Hán trong `internal/**`, `web/**` (trừ vendor), `chatbot/src/**` dịch EN; trường `note` trong `chatbot/src/harness-icon-definitions.json` dịch EN; `pending-D12.txt` xoá; không đổi code. Size: M. Lane: docs. Deps: D3–D6 (tránh sửa chung file).

### D13 — Chụp lại ảnh raster của tài liệu EN
- Trạng thái: backlog — cần thao tác thủ công: chạy UI thật (sau D1–D6) ở EN và chụp lại; regex không đo được chữ trong ảnh.
- Goal/AC: kiểm tra bằng mắt `docs/local/assets/agent-observability-dashboard.png`, `docs/assets/node-activity-live-{light,dark}.png` (được `docs/local/usage.md`, `docs/node-activity-validation.md` tham chiếu); ảnh nào có chữ Hán thì chụp lại ở UI EN. Ảnh trong `docs/screenshots/**` chỉ được tài liệu lịch sử dùng ⇒ theo D9. Files: 3 PNG trên. Test: review thủ công trong MR. Size: S (lý do tách: thao tác thủ công, không gộp được vào MR dịch). Lane: docs. Deps: D1.

## Rủi ro & nợ kỹ thuật

| Rủi ro | Ảnh hưởng | Giảm thiểu |
|---|---|---|
| Thêm `vi` làm ngôn ngữ lưu/so sánh rơi về `zh` | prompt/thông báo tiếng Trung | `Content()`/`IsEnglish()`, test lưu `en` khi request `vi`, cổng prompt không Hán (D6) |
| Xung đột sync upstream (bọc `Text`, dịch tài liệu tại chỗ) | công sync tăng | thay đổi cục bộ theo mẫu upstream; tài liệu lịch sử để D9; comment để D12; owner có thể phủ quyết A3 |
| D3–D6 song song sửa chung file | conflict merge | catalog + baseline chia file theo vùng; Files mỗi Dn không giao nhau (glob loại trừ ghi rõ) |
| Chất lượng dịch VI (calque, trộn Anh–Việt) | UX kém | `i18n-vi-check.mjs` áp cho catalog Go; seed từ từ điển web để nhất quán thuật ngữ |
| Test hiện có assert chuỗi Trung với ngôn ngữ `en` | đỏ CI | cập nhật test trong cùng Dn; test `zh` giữ nguyên |
| Cổng `go` bằng regex bắt nhầm | false positive | allowlist có lý do; test cho `i18n-vi-coverage.mjs` |
| Chuỗi Hán từ dữ liệu ngoài (provider CLI, upstream API) | vẫn hiện Hán | ngoài phạm vi (không phải copy của platform); `Message()` dịch nếu khớp catalog |
| Bề mặt nằm ngoài đường dẫn mà cổng chi tiết quét (như `web/previewui`, asset `.mjs` nhúng — đã bị bỏ sót ở bản trước của plan) | Hán lọt ra dù các thước đo khác "xanh" | cổng kiểm kê cấp file (D1) với sổ cái nhóm; file lạ ⇒ CI đỏ; pending stale ⇒ CI đỏ |
| Nhóm "giữ nguyên" bị lạm dụng làm chỗ trốn | Hán người-dùng-thấy bị allowlist | mỗi nhóm có glob hẹp + lý do; migration liệt kê từng file; allowlist README/SECURITY theo dòng; thay đổi `groups.json` hiện trong diff để review |
| Chữ trong ảnh raster | không đo tự động | D13 kiểm thủ công; SVG được cổng kiểm kê quét như text |

Nợ cho phép: baseline theo vùng (trả khi D3–D6 merge; plan chỉ chuyển `done` khi 4 file baseline rỗng); `GO_PROMPT_FILES` miễn VI (trả nếu D11 được chọn); `scripts/han-inventory/pending-*.txt` (pending D6/D7/D8 phải xoá trước khi plan `done`; pending D9/D10/D12 trả khi các Dn backlog đó được chạy).

## Liên quan (plan/proposal/PR trước)

- Không có plan i18n trước trong `docs/plans/`. Công việc i18n VI/EN trước đó đến từ upstream `puma2k/LoopForge` (sync ở plan `2026-12-08-sync-fork-upstream-pr`, "i18n VI/EN" trong 121 commit upstream) — dùng lại toàn bộ cơ chế dictionary, `scripts/i18n-vi-check.mjs`, `scripts/i18n-vi-coverage.mjs`, `scripts/i18n-vi-leftover-ast.mjs`, `scripts/cjk-sweep.mjs`, `GO_HAN_ALLOWLIST`.
- `2026-12-21-slack-bot-gate-card-sync` — thẻ bot; D5 dịch chuỗi thẻ, không đổi cơ chế sync; nếu plan đó thêm chuỗi Slack mới thì phải đi qua `Text` + catalog `bots.json` (cổng chặn).
- `2026-12-19-urgent-issue-priority` — chip "紧急" trong `runs.js` (D1).
- `docs/upstream-sync.md` — chính sách sync, liên quan rủi ro xung đột.
