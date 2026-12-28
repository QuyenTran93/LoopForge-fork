# Dependency giữa các issue

[English](issue-dependencies.md)

Một yêu cầu (issue) có thể chờ các yêu cầu khác trong cùng project xong rồi LOOP của nó mới chạy. Trang này giải thích các trường, quy tắc "đã xong", cách để cả bộ issue tự chạy theo thứ tự dependency bằng trigger job (aiSchedules), và quy ước tạo issue từ plan.

Contract là schema `Issue` và `IssuePrerequisite` trong [`docs/api/openapi.yaml`](api/openapi.yaml) (server phục vụ file này). Chi tiết trường của `PUT /api/issues` xem [`docs/api/collaboration.md`](api/collaboration.md#需求拆解与依赖).

## Khái niệm

| Trường | Ý nghĩa |
| --- | --- |
| `parentId` | Yêu cầu cha (cùng project). Cha chờ mọi con chưa xong, hợp để gắn LOOP tích hợp/nghiệm thu. Con bị cancelled đã ra khỏi phạm vi của cha nên không chặn cha nữa. |
| `dependsOn` | Danh sách id các yêu cầu cùng project phải xong trước khi yêu cầu này được chạy LOOP. Bỏ trùng, tối đa 50 phần tử. |
| `autoDispatch` | `true` = khi yêu cầu có ít nhất một prerequisite (`dependsOn` hoặc con), nền tảng kiểm tra mỗi 30 giây và tự chạy LOOP đã gắn ngay khi mọi prerequisite xong. Task có `triggerOrigin` là `dependency`; mỗi lần chạy hay lỗi đều ghi vào nhật ký thao tác của issue (lỗi lặp lại chỉ ghi một lần). |
| `unmetPrerequisites` | Chỉ đọc, tính lại ở mọi response của issue (list, chi tiết, lưu), không lưu xuống. Liệt kê những gì yêu cầu còn chờ: các mục `dependsOn` chưa xong theo thứ tự khai báo, rồi các con chưa xong theo số. Không có trường này khi không còn gì chờ. Mỗi phần tử là `IssuePrerequisite`: `id`, `number`, `title`, `status`, `relation` (`dependency` hoặc `child`). |

Quy tắc:

- **"Đã xong" = status `done` hoặc `closed`.** Nền tảng đặt `done` khi LOOP của yêu cầu chạy thành công và ghi nhận bàn giao, hoặc khi MR được merge; người dùng cũng có thể tự đặt `done`/`closed`. Mọi trạng thái khác (`backlog`, `todo`, `in_progress`, `in_review`, `blocked`, `cancelled`) đều là chưa xong.
- **Dependency bị cancelled vẫn chặn.** Yêu cầu phía sau đã mất một đầu vào; cần người thay thế (sửa `dependsOn`) hoặc làm cho xong.
- **Dependency bị xoá thì không chặn nữa.** Id không còn tồn tại bị bỏ qua khi tính `unmetPrerequisites`.
- **Con bị cancelled không chặn cha** (xem `parentId`).
- Id là id LoopForge của issue (`issue-…`), không phải số hiển thị (`#12`) hay nhãn mục plan (`D3`).
- Kiểm tra hợp lệ (`400`): yêu cầu liên quan phải tồn tại trong cùng project; không được phụ thuộc chính mình, làm cha của chính mình, hay nằm dưới con cháu của chính mình; quan hệ không được tạo vòng chờ (ví dụ `The dependencies would wait on each other: #2 → #4 → #2`); `dependsOn` tối đa 50 phần tử.
- Khi cập nhật, bỏ trống `parentId`/`dependsOn`/`autoDispatch` (hoặc gửi `null`) thì giữ giá trị đã lưu; `""`, `[]`, `false` thì xoá. Đồng bộ tracker (Gongfeng/TAPD) giữ nguyên ba trường này.

### Ví dụ

Tạo yêu cầu phụ thuộc (prerequisite `issue-1001` = `#11` đã có và đang `in_progress`):

```bash
curl -u "$AGENTFLOW_USER:$AGENTFLOW_PASS" -X PUT \
  -H 'Content-Type: application/json' \
  -d '{
    "projectId": "platform",
    "title": "[D3] UI: hiển thị prerequisite đang chờ",
    "description": "Deps: D1 (#11, `issue-1001`)",
    "status": "todo",
    "dependsOn": ["issue-1001"],
    "syncTarget": "gongfeng"
  }' \
  "$AGENTFLOW_URL/api/issues"
```

Response `200` (rút gọn):

```json
{
  "id": "issue-1003",
  "number": 13,
  "projectId": "platform",
  "title": "[D3] UI: hiển thị prerequisite đang chờ",
  "status": "todo",
  "dependsOn": ["issue-1001"],
  "unmetPrerequisites": [
    {"id": "issue-1001", "number": 11, "title": "[D1] API: quan hệ issue", "status": "in_progress", "relation": "dependency"}
  ]
}
```

Khi `unmetPrerequisites` còn phần tử:

- `POST /api/issues/{issueId}/dispatch` (và tool `issues_dispatch`) trả `409` kèm lý do chờ, ví dụ `Prerequisites not completed: #11 [D1] API: quan hệ issue (In progress)` (thông điệp server chỉ có tiếng Trung/Anh).
- Trigger job bỏ qua yêu cầu (xem bên dưới).
- `autoDispatch` không chạy nó.

Khi `#11` thành `done`, `GET /api/issues/issue-1003` không còn trường `unmetPrerequisites` và yêu cầu được phép chạy.

## Chạy tự động theo thứ tự bằng aiSchedules

Cách nên dùng để cả bộ issue tự chạy là tạo một **trigger job** cho project (Studio → tác vụ định kỳ, hoặc `PUT /api/schedule-jobs` / tool `schedule_jobs_save`):

```json
{
  "name": "Chạy các issue sẵn sàng",
  "projectId": "platform",
  "enabled": true,
  "skipDispatch": false,
  "workflowId": "wf-dev",
  "useIssueWorkflow": true,
  "issueStatuses": ["todo"],
  "maxDispatch": 3,
  "cron": "*/10 * * * *"
}
```

- `skipDispatch: false` là trigger job (quét issue rồi chạy LOOP); bắt buộc có `workflowId`, `useIssueWorkflow: true` thì ưu tiên LOOP gắn trên issue.
- `issueStatuses` phải có `todo`. Nên gửi đúng `["todo"]` để các mục `backlog` (đang chờ người quyết) không bao giờ bị chạy. **Nếu bỏ trống, job lưu mặc định `["backlog","todo"]`** — phải bỏ `backlog` ra một cách tường minh.
- `maxDispatch` (1–10, mặc định 10) giới hạn số lần chạy thành công mỗi lần thực thi.
- Lịch chạy dùng `intervalSec` (ví dụ `600`) hoặc `cron` 5 trường (giờ Asia/Shanghai).

Thứ tự hình thành thế nào: mỗi lần thực thi, job quét các issue khớp điều kiện và **bỏ qua issue không có LOOP, đã có task (trừ issue đã hoãn và đủ điều kiện rerun, xem bên dưới), bị khoá/đóng/đã xong/bị automation bỏ qua, hoặc còn `unmetPrerequisites`**. Issue bị bỏ qua vì `unmetPrerequisites` không tốn suất `maxDispatch` và không làm job chuyển sang `waiting`, nhưng **được ghi** thành blocker `kind: "dependency"` (`ScheduleJobBlocker`: `issueId`, `issueNumber`, `prerequisites`; tối đa 50 mỗi lần thực thi, số thật ở `dependencyWaitingTotal`) để bảng job cho thấy cái gì chờ cái gì. Issue bị bỏ qua vì lý do khác thì không ghi. Khi prerequisite của nó thành `done`/`closed`, lần chạy sau sẽ nhận nó. Kết quả là issue không có dependency chạy trước, issue phụ thuộc chạy ở các lần sau, lần lượt theo từng đợt, không cần ai dispatch tay.

So sánh:

| | Trigger job (aiSchedules) | `autoDispatch` | Dispatch tay |
| --- | --- | --- | --- |
| Phạm vi | Mọi issue khớp điều kiện của project | Từng issue (bật bằng trường) | Một issue |
| Khi nào kiểm tra | Theo lịch của job | Mỗi 30 giây | Khi người bấm / gọi `issues_dispatch` |
| Issue còn prerequisite chưa xong | Bỏ qua và ghi blocker dependency; lần chạy sau nhận; có `promotePrerequisites` thì job chạy prerequisite trước | Chờ, chạy khi tất cả xong | Bị từ chối `409` kèm lý do chờ |
| Issue không có prerequisite | Được chạy | `autoDispatch` không chạy (cần ít nhất một prerequisite) | Được chạy |
| Issue đã hoãn (`defer`) | Rerun trong ≤ 1 chu kỳ sau khi prerequisite xong (cần `todo` trong `issueStatuses`) | Rerun trong ≤ 30 giây | Rerun tay như task thường |
| Prerequisite đang `backlog` | Chỉ chạy khi `promotePrerequisites: true` | Không bao giờ | Được chạy |
| Giới hạn | `issueStatuses`, `maxDispatch`, cổng baseline | chỉ luật prerequisite | — |

Dùng trigger job cho một bộ issue theo plan. `autoDispatch` hợp với một yêu cầu cần chạy ngay khi prerequisite xong (không đợi lịch kế tiếp). Không nên dựa vào cả hai cho cùng một issue trừ khi chấp nhận bên nào kiểm tra trước thì chạy trước (cơ chế giữ chỗ task ngăn chạy hai lần).

## Hoãn và tự chạy lại

Agent phát hiện, trước khi sửa gì, rằng prerequisite chưa có trên base branch thì không được hỏi người. Agent kết thúc bước bằng decision **`defer`** của `submit_gate_result`: `decision: "defer"`, `reason`, và `waitFor` (1–10 id LoopForge `issue-…` hoặc số `#n` cùng project). Engine chỉ đưa `defer` cho runner có gate server hỗ trợ (xem [runner-agent-done.md](runner-agent-done.md#gate-decisions)).

Nền tảng chỉ nhận khi đủ mọi điều kiện, nếu không sẽ hạ thành `human` và nêu lý do ở `actionRequired`:

- run gắn với một issue và mọi `waitFor` resolve được về issue cùng project;
- ít nhất một phần tử `waitFor` chưa xong;
- thêm vào `dependsOn` không tạo vòng hay quan hệ sai;
- issue đã hoãn liên tiếp ít hơn **3** lần (`MaxIssueDeferrals`).

Khi nhận, nền tảng thêm `waitFor` vào `dependsOn` của issue, ghi operation, dừng các node đang chạy và kết thúc run `cancelled` kèm `Run.deferral` (`nodeId`, `reason`, `at`, `waitFor`, `workBranches`). Task thành `deferred`, issue về **`todo`** (không phải `cancelled`, nên issue phụ thuộc nó vẫn chờ đúng). Huỷ tay không đổi. Khi task mới nhất là `deferred`, `Issue.deferral` (chỉ đọc) có `taskId`, `runId`, `count` và trạng thái hiện tại của từng `waitFor`.

Rerun đúng một lần cho mỗi lần hoãn, khi task mới nhất là `deferred`, `unmetPrerequisites` rỗng và chưa hoãn liên tiếp 3 lần:

- **trigger job** rerun trong ≤ 1 chu kỳ (issue phải khớp bộ lọc của job, nên `issueStatuses` có `todo`), hoặc
- **`autoDispatch`** rerun trong ≤ 30 giây, không phụ thuộc bộ lọc job.

Task id rerun tất định (`task-rerun-<deferredTaskId>`) nên job, `autoDispatch` và nhiều instance không bao giờ chạy trùng. Rerun dùng lại nhánh làm việc ghi trong `Run.deferral.workBranches`; không có thì tạo nhánh như dispatch thường. Khi bật `AGENTFLOW_EPIC_BRANCHES`, issue có thêm issue con trong lúc bị hoãn (thành epic giữa hoặc epic cấp cao nhất) giữ epic branch đã ghi, vì nhánh này chứa công việc đã merge của các issue con: nếu nhánh làm việc của lần hoãn khác nhánh đó, rerun bị từ chối `409` (`Issue #N has children now and records the epic branch … but its deferred LOOP pushed the work branch …`) và job định kỳ bỏ qua nó; merge nhánh của lần hoãn vào epic branch nếu cần rồi rerun LOOP một cách tường minh. Lần hoãn thứ 3 liên tiếp bị hạ thành `human`.

## Đẩy prerequisite

Mặc định job không bao giờ chạy cái nằm ngoài bộ lọc, nên issue `todo` chờ prerequisite `backlog` sẽ đợi đến khi có người chạy nó. Trigger job có **`promotePrerequisites: true`** (mặc định `false` khi tạo; khi cập nhật mà bỏ trống thì giữ giá trị đã lưu, muốn tắt phải gửi `false`; chỉ trigger job) sẽ tự chạy các prerequisite đó:

- Với mỗi issue đang chờ (theo số), job duyệt các prerequisite và issue con chưa xong, **sâu nhất trước**, rồi theo số issue, và dispatch những cái chạy được ngay.
- Prerequisite được đẩy khi cùng project, chưa xong, không `cancelled`/`blocked`/bị bỏ qua/bị khoá/thiếu LOOP, resolve được workflow, và **chưa có task** — hoặc task mới nhất là hoãn đã đủ điều kiện rerun. Prerequisite đang chạy, lỗi hoặc chờ duyệt không bị đụng, hiện trong danh sách `stuck` của blocker kèm lý do.
- Thứ tự trong một lần thực thi: prerequisite được đẩy trước, rồi các issue eligible thường (gồm rerun). Dùng chung `maxDispatch`; mỗi issue chạy tối đa một lần mỗi lần thực thi; cổng baseline áp cho cả issue được đẩy.
- Operation: prerequisite ghi "aiSchedule `<job>` chạy trước vì #A đang chờ", issue chờ ghi "aiSchedule `<job>` đã chạy prerequisite #B". Không dispatch thì không ghi gì.
- Blocker dependency của issue chờ có `promoted` (`issueId`, `issueNumber`, `runId`), `stuck` (`issueId`, `reason`) và `rerun`.

**Hệ quả cho chủ project:** theo quy ước `backlog` nghĩa là "không tự chạy". Bật tùy chọn này cho phép job chạy issue `backlog` khi có issue `todo` phụ thuộc nó. Chỉ bật nếu chủ project chấp nhận.

Job khuyến nghị cho bộ issue theo plan: `issueStatuses: ["todo"]` cùng `promotePrerequisites: true` (khi prerequisite `backlog` được phép chạy), để cả bộ chạy đúng thứ tự dependency và issue đã hoãn tự rerun:

```json
{
  "name": "Chạy issue theo plan",
  "projectId": "platform",
  "enabled": true,
  "skipDispatch": false,
  "workflowId": "wf-dev",
  "useIssueWorkflow": true,
  "issueStatuses": ["todo"],
  "promotePrerequisites": true,
  "maxDispatch": 3,
  "cron": "*/10 * * * *"
}
```

Prompt mẫu cho agent tạo `dependsOn` và dùng `defer`: [plan-issue-creator](agent-prompts/plan-issue-creator.dependencies.md), [implement](agent-prompts/implement.prerequisites.md). Áp lên agent nền tảng là thao tác thủ công ngoài repo này.

## Epic branch

Khi bật `AGENTFLOW_EPIC_BRANCHES` (mặc định tắt, xem [deployment](deployment.md#epic-feature-branches)), một issue cha có issue con hoạt động như một **epic**: mọi issue con giao vào một epic branch dùng chung, còn issue cha giao branch đó vào branch chính.

- **Tên.** `feature/epic-<số của issue cha>`, hoặc `<prefix>epic-<số của issue cha>` khi cách đặt tên work branch của repository dùng chế độ `prefix` (chế độ `ai` vẫn dùng `feature/`). Branch đã được ghi trên issue cha (ví dụ branch nhập tay) được giữ và dùng làm epic branch.
- **Khi nào được tạo.** Khi lưu một issue có issue con, hoặc lưu một issue con mà issue cha chưa có epic branch cho một repository của nó. Nền tảng tạo branch trên remote của từng repository được gắn, từ branch chính (`defaultBranch`) của repository đó — epic giữa thì từ epic branch của issue cha, xem **Epic lồng nhau** — bằng credential của người lưu, và ghi vào `repositoryBranches` của issue cha (cùng `baseBranch` khi issue cha chỉ có một repository). Epic đã xong hoặc đã huỷ không được tạo branch mới. Lưu issue không bao giờ tạo lại branch đã được ghi.
- **`warnings`.** Nếu không kết nối được remote hoặc thiếu credential, việc lưu vẫn thành công; response có `warnings` (mỗi repository một thông báo) và repository đó không được ghi gì. Lưu lại để thử lại. Epic branch đã ghi mà một lần sửa để trống thì được giữ lại và cũng được báo trong `warnings`.
- **Run của issue con → epic branch.** Issue con được dispatch với base branch = epic branch và MR target = epic branch, kể cả run theo lịch: integration branch theo lịch của repository bị bỏ qua và nền tảng không merge gì sau LOOP. Work branch được sinh như thường (hoặc tiếp tục branch riêng của issue con / branch của run bị hoãn). Prompt của issue con ghi `this issue is part of epic #N; its MR targets the epic branch …, not <branch chính>`. Chính LOOP của issue con mở MR work → epic, review và merge nó (merge-check, merge, verify-merged); gate `mode=mr` và verify-merged chỉ chấp nhận MR vào epic branch. Với implement LOOP chuẩn, issue con chỉ thành `done` sau khi MR đã merge vào epic branch; LOOP tuỳ chỉnh không có node merge sẽ để issue con `done` với MR còn mở (lựa chọn của người sở hữu LOOP).
- **Run của issue cha → branch chính.** Issue cha cấp cao nhất vẫn chờ mọi issue con chưa xong (`unmetPrerequisites`). Khi tất cả đã done hoặc closed, issue cha được dispatch trên epic branch có sẵn (`existing work branch: feature/epic-N … create or update its MR targeting <branch chính>`), và chính LOOP của nó mở, review và merge MR epic vào branch chính. Nền tảng không bao giờ tự merge epic vào branch chính.
- **Danh sách issue con trong prompt của epic.** Prompt run của một epic (cấp cao nhất hoặc epic giữa) liệt kê các issue con chưa bị huỷ, theo thứ tự số, mỗi con một dòng: `- #N <tiêu đề> [status: <trạng thái>] — MR: <repository>: <url> (<trạng thái>); …` lấy từ các MR giao hàng của issue con, hoặc `— no MR` khi chưa có (thiếu trạng thái issue hoặc trạng thái MR thì hiện `unknown`). Tiêu đề được gộp về một dòng và cắt ở 200 ký tự; quá 50 issue con thì danh sách kết thúc bằng `... and N more child issues`. Agent dùng danh sách này để viết mô tả MR epic. Các MR này vẫn thuộc về issue con: khi run của epic trích lại chúng (trong mô tả MR, closeout hay báo cáo), chúng không bao giờ được coi là MR giao hàng của chính epic, nên epic không bị đánh dấu đã giao nhờ MR của con và issue con vẫn giữ MR của nó. Danh sách chỉ xuất hiện khi bật `AGENTFLOW_EPIC_BRANCHES`.
- **`409` khi dispatch issue con.** `Parent issue #N has no epic branch for repository X; save the parent issue with repositories bound first`: issue cha chưa ghi epic branch cho một repository của issue con (ví dụ lúc lưu không kết nối được remote, hoặc cờ được bật sau khi issue cha đã lưu). Gắn repository vào issue cha rồi lưu lại.
  Thêm hai trường hợp `409`: `Parent issue #N is done; its epic branch no longer receives child merge requests …` (issue cha đã done, closed hoặc cancelled, đã đóng trên tracker kể cả khi trạng thái local chưa cập nhật, hoặc MR epic của nó đã merge; thông báo nêu việc cần làm: mở lại issue cha (trên tracker nếu nó bị đóng ở đó), còn với issue cha đã bàn giao thì tách issue con ra hoặc chuyển nó sang một epic đang mở)., và `Parent issue #N uses the shared branch main as its epic branch …` (branch của issue cha là branch chính, `master` hoặc integration branch: ghi một feature branch riêng cho issue cha). Job theo lịch bỏ qua issue con bị từ chối như vậy và vẫn dispatch các issue khác; issue con bị bỏ qua được liệt kê trong các yêu cầu đang chờ của job (blocker `dependency` có `reason` và mục `stuck` cho issue cha ghi lý do từ chối). Issue con theo lịch không có người phụ trách (không có assignee và project không có Owner) cũng bị bỏ qua và báo cáo như vậy (blocker `dependency` ghi lý do đó) thay vì làm job thất bại.
- **Baseline theo lịch.** Issue con không dùng integration baseline, nên guard baseline theo lịch không align cũng không chặn repository vì nó, và conflict integration trên repository đó không giữ issue con lại.
- **`400` khi dispatch issue con.** Work branch riêng của issue con (nhập tay hoặc từ run bị hoãn) không được trùng epic branch: branch đó dùng chung cho mọi issue con.
- **Epic branch bị xoá phải được khôi phục thủ công.** Nền tảng không bao giờ tạo lại nó từ branch chính, vì như vậy sẽ âm thầm làm mất phần việc đã merge vào. Khi đó run của issue con lỗi lúc checkout với `base branch feature/epic-N does not exist on origin; it is not recreated automatically (…)`, còn run của issue cha lỗi vì work branch có sẵn không còn. Run lỗi ngay, trên nền tảng lẫn trên máy thực thi từ xa; lỗi checkout không được giao cho agent xử lý, vì agent có thể tạo lại branch. Khôi phục branch trên remote (hoặc ghi branch khác cho issue cha) rồi chạy lại.
- **Epic lồng nhau.** Issue vừa là con vừa là cha là một **epic giữa**: epic branch của nó được cắt từ epic branch của issue cha cho cùng repository (không phải từ branch chính), và nó được dispatch trên epic branch của chính nó với base branch = MR target = epic branch của issue cha, nên LOOP của nó merge vào epic cha, rồi epic cha merge vào branch chính. Nếu cùng lần lưu cũng tạo epic branch của issue cha thì branch đó được push trước; nếu thất bại, epic branch của epic giữa bị bỏ qua. Khi issue cha không có epic branch cho một repository, đã kết thúc, hoặc dùng branch dùng chung, epic branch của epic giữa cho repository đó bị bỏ qua và báo trong `warnings` (`… of issue #N was not created because it is cut from its parent's epic branch: …`); phần còn lại của lần lưu vẫn được ghi, và branch không bao giờ được cắt từ branch chính. Branch nguồn không còn trên remote được báo đúng như vậy (`the branch X it is cut from does not exist on the remote`). Run theo lịch coi epic giữa như issue con: integration baseline bị bỏ qua, và epic giữa bị từ chối khi dispatch được bỏ qua như issue con bị từ chối thay vì làm hỏng cả job.
- **`409` khi lưu: chuyển một epic đã có branch.** Đổi issue cha của một epic, hoặc tách nó ra, trong khi nó vẫn giữ epic branch đã ghi (mọi branch khi nó còn issue con, hoặc branch mang tên epic branch của chính nó sau khi các issue con đã bị tách; kể cả epic đã kết thúc) và branch đó được cắt từ epic branch của một issue cha còn tồn tại mà phần việc chưa vào branch chính, sẽ trả `Issue #N already records the epic branch … cut from the epic branch of parent issue #M; changing its parent would merge that parent's work into the new target …` (`PUT` và `POST /api/issues`). Merge branch đó vào epic branch của issue cha nếu cần và xoá nó trên remote, rồi lưu với `clearEpicBranches: true` (có thể bỏ trống các trường branch: epic branch được cắt lại từ base mới, tức epic branch của issue cha mới hoặc branch chính) hoặc ghi một branch khác. Khi branch bị xoá mang tên epic branch của chính epic vẫn còn trên remote, hoặc không kiểm tra được remote, việc chuyển bị từ chối (`Issue #N cannot clear the epic branch …`), nên không lần lưu nào sau đó ghi lại branch cũ dưới issue cha mới; branch đặt tay bị xoá không bao giờ được lên kế hoạch lại nên có thể giữ trên remote. Nếu issue thay đổi trong lúc kiểm tra remote, việc chuyển bị từ chối (`Issue #N changed while its epic branches were checked on the remote …`) thay vì ghi đè thay đổi đó: tải lại rồi lưu lại. Các epic lồng nhau bên dưới epic được chuyển mà vẫn ghi branch cắt từ epic branch cũ của nó được nêu tên trong `warnings` khi việc chuyển xoá hoặc thay branch đó; hãy merge chúng nếu cần, xoá chúng và lưu từng epic với branch để trống và `clearEpicBranches: true`. Epic cấp cao nhất (cắt từ branch chính, trừ khi `epicBranchSources` ghi branch được giữ là cắt từ epic branch của một issue cha cũ, ví dụ sau khi issue cha đó bị xoá), epic có branch được giữ mà nền tảng ghi là cắt từ branch chính (`epicBranchSources`; chuyển một epic cấp cao nhất vào một epic sẽ ghi các branch được giữ như vậy, nên có thể chuyển trở lại) và epic có issue cha đã bàn giao (được đánh dấu bàn giao và các MR bàn giao thực sự đã merge, mỗi repository một MR đã merge khi MR có ghi repository hoặc epic gắn với nhiều repository (MR không ghi repository chỉ được tính cho epic gắn với một repository), và tương tự cho mọi issue tổ tiên, nên phần việc đã nằm trong branch chính) được chuyển mà không bị `409`; epic lồng nhau cũng có thể chuyển vào issue tổ tiên có epic branch đã chứa phần việc đã merge của issue cha (MR bàn giao của epic lồng nhau merge vào epic branch của chính issue cha được ghi là integrated và được tính). Việc tách, hoặc chuyển thẳng vào một epic khác, được cho phép vì issue cha đã bàn giao sẽ ghi branch được giữ là cắt từ branch chính, nên có thể sửa lại việc chuyển sau đó; chuyển vào issue tổ tiên chỉ chứa phần việc của issue cha thì giữ nguyên nguồn đã ghi. Nguồn được đặt lại theo từng repository: khi phần việc của issue cha chỉ vào branch chính ở một số repository, chỉ branch được giữ của các repository đó được ghi là cắt từ branch chính, các repository còn lại vẫn được bảo vệ. Issue cha chỉ done hoặc closed, hoặc có MR bàn giao vẫn mở hoặc không có (hoặc chỉ integrated với epic cấp cao nhất), thì không tính. Việc chuyển xoá hoặc thay một epic branch cũng đánh dấu nguồn đã ghi của các epic lồng nhau trỏ tới branch cũ là cắt từ một epic branch cha đã được cắt lại (một dấu cố định trong `epicBranchSources`, không phải tên branch), nên branch lồng nhau cắt từ nó không được ghi lại khi branch được cắt lại cùng tên, và cũng không được ghi là cắt từ branch chính sau khi epic lồng nhau bị tách. Epic branch giữa đã có sẵn trên remote chỉ được ghi khi nền tảng từng tạo nó cho issue này từ cùng epic branch của issue cha (nguồn được lưu ở trạng thái chờ trước khi push, nên lần lưu đồng thời hoặc lần thử lại sau khi ghi thất bại vẫn nhận ra branch của chính nền tảng); nếu không nó được nêu trong `warnings` và không được ghi. Khi issue cha đã bị xoá (hoặc chuyển sang project khác), lưu epic không có issue cha vẫn thành công kèm cảnh báo rằng branch được giữ có thể vẫn chứa phần việc của issue cha cũ (branch được giữ chưa ghi nguồn khi đó được ghi là cắt từ epic branch của một issue cha cũ đã bị xoá), còn chuyển nó vào một epic khác thì bị từ chối, dù trong một hay hai lần lưu. Branch mà epic bị chuyển, hoặc epic branch của issue cha bị đổi, trong lúc một lần lưu khác đang tạo nó sẽ không được ghi (`warnings`), và không được push nếu việc chuyển được phát hiện trước khi push; khi hai lần lưu cùng tạo một branch từ hai nguồn khác nhau, nguồn chờ của nó được đánh dấu là không rõ, nên không lần lưu nào sau đó (kể cả lần thử lại) ghi branch này khi nó còn trên remote: xoá nó (merge trước nếu cần) rồi lưu lại.
- **`409` khi dispatch epic giữa.** Epic có issue con mà issue cha đã bị xoá hoặc chuyển sang project khác trong khi nó vẫn giữ epic branch đã ghi (tự sinh hoặc đặt tay), hoặc issue như vậy đã mất hết issue con nhưng vẫn giữ branch mang tên epic branch của chính nó hoặc được ghi là cắt từ epic branch khác, sẽ bị từ chối (`The parent issue of #N no longer exists, but #N keeps the epic branch …`) thay vì âm thầm nhắm vào branch chính; hãy lưu nó không có issue cha trước. Epic giữa dưới một issue cha đã kết thúc bị từ chối với lời khuyên khớp quy tắc lưu ở trên: tách hoặc chuyển nó khi issue cha đã bàn giao, nếu không thì mở lại issue cha, hoặc merge epic branch của nó nếu cần và xoá branch đó trước khi chuyển.
- **Bật cờ khi có epic lồng nhau.** Lưu các epic cấp cao nhất trước các epic lồng nhau, để epic branch của mỗi epic giữa được cắt từ epic branch của issue cha.

## Quy ước tạo issue từ plan

Dành cho LOOP `plan-issue-creator` và người tạo issue bằng tay từ plan trong `docs/plans/`:

1. **Tạo theo thứ tự dependency.** Tạo các mục không có dependency trước, rồi tới từng đợt có prerequisite đã tồn tại. Giữ lại id LoopForge mà mỗi lần `issues_save` trả về (`id`, ví dụ `issue-1796…`) — các mục sau cần nó.
2. **Status theo bảng Checklist của plan.**
   - `todo` = được chạy tự động, **kể cả khi có dependency** (trigger job sẽ tự chờ).
   - `backlog` = cần người quyết hoặc để sau; ghi lý do trong mô tả (ví dụ `Backlog: chờ product quyết về X`).
   - Plan không ghi status Checklist cho một mục thì dùng `todo`, trừ khi plan nói mục đó cần người quyết.
3. **Trigger job của project chỉ quét `todo`** (`"issueStatuses": ["todo"]`). Job mặc định gồm cả `backlog` — phải bỏ ra, nếu không các mục để sau cũng bị chạy.
4. **`dependsOn` chứa id LoopForge** (`issue-…`) của prerequisite, không phải `#n` hay `Dn`. Chỉ dùng `parentId` nếu muốn yêu cầu gốc chờ các con (ví dụ LOOP tích hợp trên issue cha).
5. **Vẫn giữ dòng `Deps:` trong mô tả** cho người đọc, ví dụ ``Deps: D1 (#11, `issue-1001`)``. Dòng này chỉ để đọc; nền tảng dùng `dependsOn`.
6. **Không tự đánh dấu dependency là xong** (`done`/`closed`) để mở chặn cho mục khác. Prerequisite xong qua LOOP/MR của chính nó hoặc do người quyết.
7. **Xử lý `400`.** Đọc thông điệp lỗi: id không tồn tại thường là prerequisite chưa được tạo hoặc thuộc project khác (tạo nó trước, dùng id từ response); vòng chờ nghĩa là đồ thị dependency của plan sai — dừng và báo lại, không tự bỏ cạnh; quá 50 phần tử — tách mục. Không gửi lại y nguyên request cũ.
