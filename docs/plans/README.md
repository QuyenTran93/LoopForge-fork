# Plans

Plans live here so the team keeps one shared record of analysis and decisions. One file per plan: `<yyyy-mm-dd>-<slug>.md`.
Before writing a new plan, read the existing ones. If you extend or replace a plan, write a new file with `supersedes: <old id>` and set the old one to `status: superseded`.

| id | title | status | parent issue | supersedes |
|---|---|---|---|---|
| [2026-12-08-runner-agent-done-finish](2026-12-08-runner-agent-done-finish.md) | Runner: kết thúc bước khi agent đã nộp kết quả cuối | done | issue-1796315744909848892 | — |
| [2026-12-08-issue-dependencies](2026-12-08-issue-dependencies.md) | Dependency giữa các issue để tác vụ định kỳ chọn đúng yêu cầu xử lý | superseded | issue-1796316522328876151 | — |
| [2026-12-08-sync-fork-upstream-pr](2026-12-08-sync-fork-upstream-pr.md) | Đồng bộ hai chiều QuyenTran93/LoopForge-fork ↔ puma2k/LoopForge (main) bằng PR | done | issue-1796742623749640884 | — |
| [2026-12-09-issue-dependencies-finish](2026-12-09-issue-dependencies-finish.md) | Hoàn thành dependency giữa các issue trên thiết kế upstream (dependsOn / UnmetIssuePrerequisites) | active | issue-1796832896373653459 | 2026-12-08-issue-dependencies |
| [2026-12-10-schedule-prerequisite-promotion-rerun](2026-12-10-schedule-prerequisite-promotion-rerun.md) | aiSchedules tự đẩy prerequisite lên chạy trước và tự rerun issue đã hoãn vì chờ prerequisite | active | issue-1796914349527282545 | — |
| [2026-12-15-refresh-sop-rewind](2026-12-15-refresh-sop-rewind.md) | Cập nhật LOOP sau quyết định routing bằng cách quay về một node trước đó (rewind + refresh-sop) | active | issue-1797268130132362740 | — |
| [2026-12-19-urgent-issue-priority](2026-12-19-urgent-issue-priority.md) | Ưu tiên issue gấp (priority=urgent) — xếp hàng theo hạng và nhường chỗ ở ranh giới node | active | — | — |
| [2026-12-20-catalog-bundle-import-export](2026-12-20-catalog-bundle-import-export.md) | Import / export role, LOOP, skill, rule, MCP server dưới dạng gói file | active | issue-1797741859467383857 | — |
| [2026-12-21-slack-bot-gate-card-sync](2026-12-21-slack-bot-gate-card-sync.md) | Kênh bot Slack + đồng bộ trạng thái thẻ human gate trên mọi kênh | active | issue-1797827355147780011 | — |
| [2026-12-21-translate-cn-en-vi](2026-12-21-translate-cn-en-vi.md) | Dịch toàn bộ nội dung tiếng Trung sang tiếng Anh / tiếng Việt (không bỏ sót) | superseded | issue-1797850372099687693 | — |
| [2026-12-22-translate-ui-response-en-vi](2026-12-22-translate-ui-response-en-vi.md) | Hiển thị UI và response bằng EN/VI từ nguồn tiếng Trung (không ghi đè bản CN) | active | issue-1797850372099687693 | 2026-12-21-translate-cn-en-vi |
| [2026-12-24-epic-feature-branch](2026-12-24-epic-feature-branch.md) | Epic feature branch: child-issue MRs go into the epic branch, the epic MR goes into the main branch | active | issue-1798092599037888152 | — |
