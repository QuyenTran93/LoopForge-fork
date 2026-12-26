#!/usr/bin/env node
/**
 * Unit tests for the Go catalog sync / coverage gate.
 * Run: node --test scripts/i18n-catalog-sync.test.mjs
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { areaFor, droppedTrailingSpace, extractGo, normalizeKey, placeholderSignature, readKeyList, run, translationStyleIssues } from "./i18n-catalog-sync.mjs";

function fixture(files) {
  const root = mkdtempSync(join(tmpdir(), "lf-catalog-sync-"));
  for (const [path, content] of Object.entries(files)) {
    mkdirSync(dirname(join(root, path)), { recursive: true });
    writeFileSync(join(root, path), typeof content === "string" ? content : `${JSON.stringify(content, null, 2)}\n`);
  }
  return root;
}

const read = (root, path) => readFileSync(join(root, path), "utf8");

describe("extractGo", () => {
  it("finds error fields, Errorf, errors.New, Text and Message", () => {
    const hits = extractGo(`package x
// "error": "注释里的不算"
func f() {
	c.JSON(404, gin.H{"error": "项目不存在", "code": "x"})
	_ = fmt.Errorf("运行 %s 失败：%w", id, err)
	_ = errors.New("名称不能为空")
	_ = lang.Text("保存成功", "Saved")
	_ = lang.Text("仓库拉取失败：" + detail, "Fetch failed: " + detail)
	_ = lang.Message("待处理")
	_ = New("不是 errors.New")
	_ = "普通字符串不算"
	_ = ` + "`多行\n原始 %d 字符串`" + `
	_ = fmt.Errorf(` + "`原始 %d 字符串`" + `, n)
}`);
    const byKey = Object.fromEntries(hits.map((h) => [h.key, h]));
    assert.equal(byKey["项目不存在"].site, "error");
    assert.equal(byKey["运行 %s 失败：%v"].site, "errorf", "%w reads as %v");
    assert.equal(byKey["名称不能为空"].site, "errors.New");
    assert.equal(byKey["保存成功"].en, "Saved");
    assert.equal(byKey["仓库拉取失败："].en, undefined, "a concatenated argument is not a literal pair");
    assert.equal(byKey["待处理"].site, "Message");
    assert.equal(byKey["原始 %d 字符串"].site, "errorf");
    assert.ok(!("注释里的不算" in byKey) && !("普通字符串不算" in byKey) && !("不是 errors.New" in byKey));
    assert.equal(byKey["项目不存在"].line, 4);
  });

  it("unquotes escapes", () => {
    const [hit] = extractGo(`x := errors.New("第一行\\n第二行 \\"引号\\" \\u4e2d")`);
    assert.equal(hit.key, '第一行\n第二行 "引号" 中');
  });

  it("normalizes indexed %w", () => {
    assert.equal(normalizeKey("%[2]w 与 %w", "errorf"), "%[2]v 与 %v");
    assert.equal(normalizeKey("%w", "Text"), "%w");
  });
});

describe("areaFor", () => {
  it("follows the D3–D6 split", () => {
    assert.equal(areaFor("internal/locale/messages.go"), "core");
    assert.equal(areaFor("internal/httpapi/issues.go"), "httpapi");
    assert.equal(areaFor("internal/httpapi/assistant_tasks.go"), "assistant");
    assert.equal(areaFor("internal/httpapi/agent_tool_language.go"), "assistant");
    assert.equal(areaFor("internal/httpapi/clarify_session.go"), "assistant");
    assert.equal(areaFor("internal/httpapi/clarify_jobs.go"), "httpapi");
    assert.equal(areaFor("internal/httpapi/bot_clarify.go"), "bots");
    assert.equal(areaFor("internal/httpapi/stream.go"), "bots");
    assert.equal(areaFor("internal/httpapi/slack_events.go"), "bots");
    assert.equal(areaFor("internal/botinteraction/card.go"), "bots");
    assert.equal(areaFor("internal/repo/notifications.go"), "bots");
    assert.equal(areaFor("internal/repo/store.go"), "engine");
    assert.equal(areaFor("internal/engine/prompt.go"), "engine");
  });
});

describe("placeholderSignature", () => {
  it("ignores %% and order", () => {
    assert.equal(placeholderSignature("%d%% 与 %s"), placeholderSignature("%s and %d%%"));
    assert.notEqual(placeholderSignature("%s"), placeholderSignature("%d"));
  });
});

describe("translationStyleIssues", () => {
  it("flags a lowercase start where English is capitalized", () => {
    assert.deepEqual(translationStyleIssues("项目不存在", "dự án không tồn tại", "Project does not exist"), [
      "starts lowercase while the English text is capitalized",
    ]);
    assert.deepEqual(translationStyleIssues("项目不存在", "Dự án không tồn tại", "Project does not exist"), []);
  });
  it("flags a capitalized start where English is a lowercase fragment", () => {
    assert.deepEqual(translationStyleIssues("用户", "Người dùng", "a user"), [
      "starts capitalized while the English text is a lowercase fragment",
    ]);
    assert.deepEqual(translationStyleIssues("在线", "trực tuyến", "online"), []);
  });
  it("ignores a leading identifier copied from the key", () => {
    assert.deepEqual(translationStyleIssues("cloneUrl 无效：", "cloneUrl không hợp lệ:", "cloneUrl is invalid:"), []);
    assert.deepEqual(translationStyleIssues("zip %s 中没有可用的文件", "Tệp zip %s không chứa tệp nào dùng được", "zip %s contains no usable files"), []);
  });
  it("flags unpaired quotes and brackets unless English has them too", () => {
    assert.deepEqual(translationStyleIssues("项目「x", "Dự án “", "Project \"x"), ["unpaired “”"]);
    assert.deepEqual(translationStyleIssues("（%s）", "(%s", "(%s"), []);
    assert.deepEqual(translationStyleIssues("（%s）", "(%s", "(%s)"), ["unpaired ()"]);
  });
});

describe("run", () => {
  const source = `package httpapi
func h() {
	c.JSON(404, gin.H{"error": "项目不存在"})
	_ = lang.Text("保存成功", "Saved")
	_ = lang.Text("运行 %s 已取消", "Run %s cancelled")
	_ = fmt.Errorf("缺少 %s：%w", name, err)
}`;
  const base = () => ({
    "internal/httpapi/issues.go": source,
    "internal/httpapi/issues_test.go": `package httpapi\nvar _ = errors.New("测试里的不算")`,
    "internal/httpapi/generic_test_helpers.go": `package httpapi\nvar _ = errors.New("测试辅助不算")`,
    "internal/locale/catalog/en/core.json": { "项目不存在": "Project not found" },
    "internal/locale/catalog/vi/core.json": {},
    "web/i18n-en.js": `window.LF_I18N_EN={"保存成功":"Saved!"};`,
    "web/i18n-vi.js": `window.LF_I18N_VI={"保存成功":"Đã lưu","运行 %s 已取消":"Lần chạy %s đã hủy","项":"Mục "};`,
  });

  it("seeds translations, writes a baseline and passes --check", () => {
    const root = fixture(base());
    try {
      const seeded = run(["--write", "--write-baseline"], root);
      assert.equal(seeded.status, 0, seeded.output);
      assert.match(seeded.output, /seeded 2 en and 2 vi entries/);
      const enHttp = JSON.parse(read(root, "internal/locale/catalog/en/httpapi.json"));
      const viHttp = JSON.parse(read(root, "internal/locale/catalog/vi/httpapi.json"));
      assert.equal(enHttp["保存成功"], "Saved", "the inline Text argument wins over web/i18n-en.js");
      assert.equal(enHttp["运行 %s 已取消"], "Run %s cancelled");
      assert.equal(viHttp["运行 %s 已取消"], "Lần chạy %s đã hủy", "pattern keys match web pattern keys");
      assert.ok(!("项目不存在" in enHttp), "a key already in core stays in core");
      assert.deepEqual(readKeyList(join(root, "scripts/i18n-go-baseline/core.txt")), ["项目不存在"]);
      assert.deepEqual(readKeyList(join(root, "scripts/i18n-go-baseline/httpapi.txt")), ["缺少 %s：%v"]);
      assert.ok(!read(root, "scripts/i18n-go-baseline/httpapi.txt").includes("测试"));
      const check = run(["--check"], root);
      assert.equal(check.status, 0, check.output);
      assert.doesNotMatch(check.output, /stale/);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it("keeps the stored English list in sync with inline Text arguments", () => {
    const files = base();
    files["internal/engine/cancel.go"] = `package engine\nfunc c() { _ = lang.Text("流水线已取消", "Pipeline cancelled"); _ = lang.Text("节点「%s」已取消", "Node %q cancelled") }`;
    files["internal/locale/catalog/en/engine.json"] = { "流水线已取消": "LOOP canceled.", "节点「%s」已取消": "Node \"%s\" canceled." };
    files["internal/locale/catalog/vi/engine.json"] = { "流水线已取消": "LOOP đã bị huỷ.", "节点「%s」已取消": "Nút \"%s\" đã bị huỷ." };
    const root = fixture(files);
    try {
      run(["--write", "--write-baseline"], root);
      assert.deepEqual(JSON.parse(read(root, "internal/locale/stored_english.json")), {
        "流水线已取消": ["Pipeline cancelled"],
        "节点「%s」已取消": ["Node %q cancelled"],
      });
      assert.equal(run(["--check"], root).status, 0);
      writeFileSync(join(root, "internal/locale/stored_english.json"), "{}\n");
      const check = run(["--check"], root);
      assert.equal(check.status, 1);
      assert.match(check.output, /stored_english\.json is out of date/);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it("fails --check for a new key outside the baseline and the allowlist", () => {
    const root = fixture(base());
    try {
      run(["--write", "--write-baseline"], root);
      mkdirSync(join(root, "internal/engine"), { recursive: true });
      writeFileSync(join(root, "internal/engine/run.go"), `package engine\nvar errX = errors.New("新的错误")\nvar errY = errors.New("允许的旧格式")`);
      writeFileSync(join(root, "scripts/i18n-go-allowlist.txt"), `# legacy matchers\n"允许的旧格式"  # stored in old databases\n`);
      const check = run(["--check"], root);
      assert.equal(check.status, 1);
      assert.match(check.output, /error: new key without en\+vi \(engine\) at internal\/engine\/run\.go:2: 新的错误/);
      assert.doesNotMatch(check.output, /允许的旧格式/);
      assert.equal(run([], root).status, 0, "report mode never fails");
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it("fails --check when a Vietnamese label drops the trailing space of its English Text argument", () => {
    const files = base();
    files["internal/httpapi/label.go"] = `package httpapi\nfunc l() { _ = lang.Text("用户：", "User: ") + name }`;
    files["internal/locale/catalog/en/httpapi.json"] = { "用户：": "User:" };
    files["internal/locale/catalog/vi/httpapi.json"] = { "用户：": "Người dùng:" };
    const root = fixture(files);
    try {
      run(["--write", "--write-baseline"], root);
      const check = run(["--check"], root);
      assert.equal(check.status, 1, check.output);
      assert.match(check.output, /vi\/httpapi\.json: drops the trailing space that the English Text\(\) argument has: 用户：/);
      writeFileSync(join(root, "internal/locale/catalog/vi/httpapi.json"), `${JSON.stringify({ "用户：": "Người dùng: " })}\n`);
      const fixed = run(["--check"], root);
      assert.doesNotMatch(fixed.output, /trailing space/, fixed.output);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it("flags a dropped trailing space only when the English argument has one", () => {
    assert.equal(droppedTrailingSpace("Người dùng:", { enArgs: new Set(["User: "]) }), true);
    assert.equal(droppedTrailingSpace("Người dùng: ", { enArgs: new Set(["User: "]) }), false);
    assert.equal(droppedTrailingSpace("Đã lưu", { enArgs: new Set(["Saved"]) }), false);
    assert.equal(droppedTrailingSpace("Đã lưu", undefined), false);
  });

  it("warns about stale baseline entries without failing", () => {
    const root = fixture(base());
    try {
      run(["--write", "--write-baseline"], root);
      writeFileSync(join(root, "internal/locale/catalog/vi/core.json"), `${JSON.stringify({ "项目不存在": "Không tìm thấy dự án" })}\n`);
      const check = run(["--check"], root);
      assert.equal(check.status, 0, check.output);
      assert.match(check.output, /warning: stale baseline entry in scripts\/i18n-go-baseline\/core\.txt: 项目不存在/);
      run(["--write-baseline"], root);
      assert.deepEqual(readKeyList(join(root, "scripts/i18n-go-baseline/core.txt")), []);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it("rejects seeds whose placeholders differ", () => {
    const root = fixture({
      "internal/engine/a.go": `package engine\nfunc f() { _ = lang.Text("共 %d 项", "%s items") }`,
      "internal/locale/catalog/en/core.json": {},
    });
    try {
      const result = run(["--write"], root);
      assert.match(result.output, /seeded 0 en and 0 vi entries/);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it("does not seed fragment-style Vietnamese and fails --check on it", () => {
    const root = fixture({
      "internal/httpapi/a.go": `package httpapi\nfunc f() {\n\tc.JSON(401, gin.H{"error": "请先登录"})\n\t_ = lang.Text("账号不存在", "Account not found.")\n}`,
      "internal/locale/catalog/en/core.json": { "请先登录": "Sign in first." },
      "internal/locale/catalog/vi/core.json": {},
      "web/i18n-vi.js": `window.LF_I18N_VI={"账号不存在":"tài khoản không tồn tại","请先登录":"Hãy đăng nhập trước."};`,
    });
    try {
      const seeded = run(["--write", "--write-baseline"], root);
      assert.match(seeded.output, /seeded 1 en and 1 vi entries/);
      const viHttp = JSON.parse(read(root, "internal/locale/catalog/vi/httpapi.json"));
      assert.ok(!("账号不存在" in viHttp), "a lowercase web-dictionary fragment is not seeded");
      assert.deepEqual(readKeyList(join(root, "scripts/i18n-go-baseline/httpapi.txt")), ["账号不存在"]);
      assert.equal(run(["--check"], root).status, 0);
      writeFileSync(join(root, "internal/locale/catalog/vi/httpapi.json"), `${JSON.stringify({ "账号不存在": "tài khoản không tồn tại" })}\n`);
      const check = run(["--check"], root);
      assert.equal(check.status, 1, check.output);
      assert.match(check.output, /error: internal\/locale\/catalog\/vi\/httpapi\.json: starts lowercase while the English text is capitalized: 账号不存在/);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it("keeps keys in the Vietnamese fallback list English", () => {
    const files = {
      "internal/botinteraction/card.go": `package botinteraction\nfunc f() { _ = lang.Text("用户", "a user") }`,
      "internal/locale/catalog/en/core.json": {},
      "web/i18n-vi.js": `window.LF_I18N_VI={"用户":"người dùng"};`,
      "scripts/i18n-go-vi-fallback.txt": `"用户" # " by a user" fragment of an English sentence\n`,
    };
    const root = fixture(files);
    try {
      const seeded = run(["--write", "--write-baseline"], root);
      assert.match(seeded.output, /seeded 1 en and 0 vi entries/);
      assert.deepEqual(readKeyList(join(root, "scripts/i18n-go-baseline/bots.txt")), [], "a fallback key counts as covered");
      assert.equal(run(["--check"], root).status, 0);
      writeFileSync(join(root, "internal/locale/catalog/vi/bots.json"), `${JSON.stringify({ "用户": "người dùng" })}\n`);
      const check = run(["--check"], root);
      assert.equal(check.status, 1);
      assert.match(check.output, /listed in scripts\/i18n-go-vi-fallback\.txt/);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });
});
