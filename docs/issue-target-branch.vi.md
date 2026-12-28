# Nhánh đích của MR trong issue

Issue chọn được nhánh sẽ nhận MR của chính nó, riêng cho từng repo đã gắn. Dùng cho việc nhỏ chạy thẳng
LOOP implement, không qua epic. Bản tiếng Anh: [issue-target-branch.md](issue-target-branch.md).

## Hai ô nhánh khác nhau

| Trường | Nhãn trên form | Ý nghĩa |
|---|---|---|
| `repositoryBranches` / `baseBranch` | Nhánh làm việc có sẵn | Nhánh có sẵn để làm tiếp. Để trống thì tạo nhánh làm việc mới. |
| `targetBranches` | Nhánh đích của MR | Nhánh làm việc được tách từ nhánh này và MR nhắm vào nhánh này. Để trống thì dùng nhánh mặc định của repo. |

Nhánh đích là cấu hình của issue, không phải cài đặt của repository. `defaultBranch` của repository chỉ
dùng khi issue để trống.

## API

`PUT/POST /api/issues` (và tool MCP `issues_save`) nhận `targetBranches: {"<id repo>": "<nhánh>"}`.

- Repo không có trong map hoặc có giá trị `""` thì dùng nhánh mặc định. Run theo lịch vẫn dùng nhánh
  integrate của repo đó.
- Sửa issue mà không gửi trường này thì giữ giá trị đã lưu của các repo còn gắn. Gửi `{}` thì xóa lựa chọn.
- Trả về `400` khi tên nhánh không hợp lệ, id repo không gắn với issue, hoặc nhánh đích trùng nhánh làm việc
  có sẵn của cùng repo (MR không thể nhắm vào chính nhánh nguồn).
- Lúc lưu không kiểm tra nhánh có tồn tại trên remote hay không.

## Khi chạy run

Khi repo có nhánh đích `X`:

- nhánh làm việc mới tách từ `origin/X`; nếu làm tiếp nhánh có sẵn thì MR nhắm vào `X`;
- `AGENTFLOW_BASE_BRANCH` = `X`, nên các script merge-check / merge / verify-merged của LOOP implement
  nhắm vào `X`;
- prompt ghi `merge request target branch: X` và thêm một dòng nói `X` là nhánh chọn trong issue, không
  phải nhánh mặc định;
- nhánh đích được ưu tiên hơn nhánh integrate của run theo lịch, nên repo đó không dùng luồng integrate:
  không align baseline, baseline không chặn issue, không merge ngược vào nhánh integrate;
- nếu `X` không tồn tại trên remote, run dừng với lỗi nêu tên nhánh và repo
  (`repository <tên>: base branch X does not exist on origin; it is not recreated automatically ...`).
  Run không tự tạo nhánh và không rơi về nhánh mặc định. Quy tắc này đúng cả trên platform lẫn trên runner
  từ xa.

## Epic

Khi bật `AGENTFLOW_EPIC_BRANCHES`, issue con của epic luôn nhắm vào nhánh epic của issue cha:

- form khóa ô nhánh đích và hiển thị nhánh epic;
- API từ chối mọi giá trị khác bằng `400` (gửi đúng nhánh epic thì được chấp nhận nhưng không lưu);
- gắn issue đã chọn nhánh đích vào epic thì giá trị cũ bị xóa và response có cảnh báo (kể cả khi lần lưu
  gửi lại đúng giá trị đã lưu);
- epic cấp cao nhất đã chọn nhánh đích `X` thì nhánh epic được tách từ `X`, không phải từ nhánh mặc định,
  vì MR của chính epic nhắm vào `X`. Nguồn của nhánh epic (`epicBranchSources[].from`) được ghi là `X`
  (để trống khi `X` là nhánh mặc định);
- epic như vậy, có nhánh epic tách từ `X`, không chuyển được vào dưới epic khác: lưu trả về `409`
  (`Issue #N keeps the epic branch ..., cut from a branch other than the default branch ...`), vì nhánh đó
  mang thay đổi của `X`. Merge nếu cần, xóa nhánh trên remote rồi lưu với issue cha mới và
  `clearEpicBranches: true`;
- khi epic cấp cao nhất đã có nhánh epic, đổi nhánh đích sang nhánh khác với nhánh mà nhánh epic được tách
  ra sẽ trả về `409` (`Issue #N keeps the epic branch ...; changing its MR target branch would ...`, mã
  `epic_branch_target_change`; form web đề nghị xóa và tạo lại nhánh). Xóa nhánh epic trên remote rồi lưu
  với nhánh đích mới và `clearEpicBranches: true` (có thể bỏ trống các trường nhánh) để tách nhánh epic mới
  từ nhánh đích mới; lần lưu lại bị từ chối nếu nhánh cũ vẫn còn trên remote. Các epic lồng nhau bên dưới
  vẫn ghi nhánh tách từ nhánh epic cũ được nêu trong cảnh báo của lần lưu.
- nếu nhánh đích của epic bị đổi (bởi một lần lưu khác) trong lúc một lần lưu đang tạo nhánh epic, nhánh đó
  không được tạo hoặc không được ghi nhận, và lần lưu cảnh báo `... because the MR target branch of issue #N
  changed from X since the save started ...`; xóa nhánh đã đẩy lên (merge trước nếu cần) rồi lưu lại issue để
  tách nhánh epic từ nhánh đích mới.

Trong run theo lịch, issue có nhánh đích mà không dispatch được (không có người phụ trách, hoặc nhánh làm
việc trùng nhánh đích) bị bỏ qua và được báo lại; job vẫn chạy tiếp các issue khác.

Khi MR giao hàng đã merge vào đúng nhánh đích của issue, issue hiển thị "MR đã merge" (liên kết MR ghi
"Đã hợp nhất vào nhánh đích") thay vì "đã merge vào baseline". MR đã đóng của issue không được tính
cho nhãn này. Trang thống kê giao hàng đếm MR như vậy là PR đã merge (`mrMerged`, phần vào nhánh đích nằm
ở `mrMergedTarget`), không phải merge vào baseline, trong số tổng, bộ lọc và báo cáo xuất ra. MR chỉ
được so với nhánh đích chọn cho chính repo của nó, nên với issue gắn nhiều repo, merge vào nhánh được
chọn cho repo khác vẫn là merge vào baseline. "Đã bàn giao" vẫn chỉ tính nhánh mặc định.

Khi tắt tính năng epic, issue có cha vẫn chọn nhánh đích tự do.
