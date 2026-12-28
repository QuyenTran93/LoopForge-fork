#!/usr/bin/env node
/**
 * Go message catalog sync and coverage gate.
 *
 * Source code keeps its Chinese literals; English and Vietnamese live in
 * internal/locale/catalog/{en,vi}/<area>.json keyed by the Chinese string (or
 * a Chinese fmt pattern such as "运行 %s 已取消"). This script:
 *
 *  - extracts user-visible Chinese literals from internal/**.go (skipping
 *    *_test.go and generic_test_helpers.go): gin.H{"error": …}, fmt.Errorf,
 *    errors.New, the zh argument of .Text(zh, en) and the argument of
 *    .Message(…); Errorf's %w becomes %v so a key matches the final message;
 *  - assigns each key to an area by file path (core, httpapi, assistant, bots,
 *    engine); a key already present in a catalog file stays with that area;
 *  - seeds translations (--write): English from the en argument of
 *    .Text(zh, en) and from web/i18n-en.js, Vietnamese from web/i18n-vi.js,
 *    when the key matches exactly and the placeholders agree;
 *  - lists keys still missing English or Vietnamese in
 *    scripts/i18n-go-baseline/<area>.txt (--write-baseline), one JSON string
 *    per line;
 *  - --check fails when a key misses English or Vietnamese and is neither in
 *    the baseline nor in scripts/i18n-go-allowlist.txt, and warns about stale
 *    baseline lines (translated or no longer in the source);
 *  - --check also fails on Vietnamese entries that read as fragments
 *    (lowercase start where English is capitalized, unpaired quotes or
 *    brackets); --write never seeds such entries. A missing Vietnamese entry
 *    falls back to English at runtime, which beats a broken sentence.
 *    Keys in scripts/i18n-go-vi-fallback.txt (fragments spliced into English
 *    text) deliberately have no Vietnamese entry and are never seeded.
 *  - keeps internal/locale/stored_english.json in sync (--write writes it,
 *    --check fails when it is stale): for each key with a Vietnamese entry,
 *    the English arguments of .Text(zh, en) that differ from the English
 *    catalog entry. Runs of en content store that inline English, so the Go
 *    reverse lookup needs it to show the Vietnamese entry to Vietnamese
 *    readers.
 *
 * Usage:
 *   node scripts/i18n-catalog-sync.mjs --check
 *   node scripts/i18n-catalog-sync.mjs --write --write-baseline
 *   node scripts/i18n-catalog-sync.mjs            # report only
 * LF_REPO points the script at another checkout (used by the tests).
 */
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join, relative, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";
import { createContext, runInContext } from "node:vm";

const __dirname = dirname(fileURLToPath(import.meta.url));

export const AREAS = ["core", "httpapi", "assistant", "bots", "engine"];
export const LANGS = ["en", "vi"];
export const CATALOG_DIR = "internal/locale/catalog";
export const BASELINE_DIR = "scripts/i18n-go-baseline";
export const ALLOWLIST_FILE = "scripts/i18n-go-allowlist.txt";
/** Keys that stay English for Vietnamese users (fragments spliced into English text). */
export const VI_FALLBACK_FILE = "scripts/i18n-go-vi-fallback.txt";
/** Inline English the engine stores for a key, where it differs from the catalog. */
export const STORED_EN_FILE = "internal/locale/stored_english.json";

const HAN = /[\u3400-\u9fff]/;
const SKIP_FILES = new Set(["generic_test_helpers.go"]);

function repoRoot() {
  return resolve(process.env.LF_REPO || join(__dirname, ".."));
}

// ---------------------------------------------------------------- areas

/**
 * Area for a Go file (repo-relative, forward slashes). Mirrors the plan's
 * D3–D6 split: assistant and bots carve files out of internal/httpapi; the
 * remaining httpapi files are D3; every other package is engine (D6) except
 * internal/locale, which owns core.
 */
export function areaFor(file) {
  const path = file.split(sep).join("/");
  const name = path.split("/").pop();
  if (path.startsWith("internal/locale/")) return "core";
  if (path.startsWith("internal/httpapi/")) {
    if (/^(assistant|agent_tool_|clarify_session)/.test(name)) return "assistant";
    if (/^(bot_|stream|discord_|slack_)/.test(name)) return "bots";
    return "httpapi";
  }
  if (path.startsWith("internal/botinteraction/") || path.startsWith("internal/notification/")) return "bots";
  if (path === "internal/repo/notifications.go") return "bots";
  return "engine";
}

// ---------------------------------------------------------------- Go lexing

function unquoteInterpreted(body) {
  let out = "";
  for (let i = 0; i < body.length; i++) {
    const ch = body[i];
    if (ch !== "\\") {
      out += ch;
      continue;
    }
    const next = body[++i];
    switch (next) {
      case "a": out += "\x07"; break;
      case "b": out += "\b"; break;
      case "f": out += "\f"; break;
      case "n": out += "\n"; break;
      case "r": out += "\r"; break;
      case "t": out += "\t"; break;
      case "v": out += "\v"; break;
      case "\\": out += "\\"; break;
      case "'": out += "'"; break;
      case '"': out += '"'; break;
      case "x": out += String.fromCharCode(parseInt(body.slice(i + 1, i + 3), 16)); i += 2; break;
      case "u": out += String.fromCodePoint(parseInt(body.slice(i + 1, i + 5), 16)); i += 4; break;
      case "U": out += String.fromCodePoint(parseInt(body.slice(i + 1, i + 9), 16)); i += 8; break;
      default:
        if (/[0-7]/.test(next)) {
          out += String.fromCharCode(parseInt(body.slice(i, i + 3), 8));
          i += 2;
        } else {
          out += next;
        }
    }
  }
  return out;
}

/** Minimal Go tokenizer: strings, identifiers and single punctuation chars. */
export function tokenize(source) {
  const tokens = [];
  let line = 1;
  for (let i = 0; i < source.length; ) {
    const ch = source[i];
    if (ch === "\n") { line++; i++; continue; }
    if (/\s/.test(ch)) { i++; continue; }
    if (ch === "/" && source[i + 1] === "/") {
      while (i < source.length && source[i] !== "\n") i++;
      continue;
    }
    if (ch === "/" && source[i + 1] === "*") {
      const end = source.indexOf("*/", i + 2);
      const stop = end < 0 ? source.length : end + 2;
      for (let j = i; j < stop; j++) if (source[j] === "\n") line++;
      i = stop;
      continue;
    }
    if (ch === '"') {
      let j = i + 1;
      while (j < source.length && source[j] !== '"' && source[j] !== "\n") j += source[j] === "\\" ? 2 : 1;
      tokens.push({ type: "str", value: unquoteInterpreted(source.slice(i + 1, j)), line });
      i = j + 1;
      continue;
    }
    if (ch === "`") {
      const end = source.indexOf("`", i + 1);
      const stop = end < 0 ? source.length : end;
      const raw = source.slice(i + 1, stop);
      tokens.push({ type: "str", value: raw.replace(/\r/g, ""), line });
      for (const c of raw) if (c === "\n") line++;
      i = stop + 1;
      continue;
    }
    if (ch === "'") {
      let j = i + 1;
      while (j < source.length && source[j] !== "'" && source[j] !== "\n") j += source[j] === "\\" ? 2 : 1;
      tokens.push({ type: "rune", value: source.slice(i, j + 1), line });
      i = j + 1;
      continue;
    }
    if (/[\p{L}_]/u.test(ch)) {
      let j = i + 1;
      while (j < source.length && /[\p{L}\p{N}_]/u.test(source[j])) j++;
      tokens.push({ type: "ident", value: source.slice(i, j), line });
      i = j;
      continue;
    }
    tokens.push({ type: "punct", value: ch, line });
    i++;
  }
  return tokens;
}

/** Normalise a literal into a catalog key: Errorf's %w reads as %v. */
export function normalizeKey(text, site) {
  if (site === "errorf") return text.replace(/%(\[\d+\])?w/g, "%$1v");
  return text;
}

const is = (t, type, value) => t && t.type === type && (value === undefined || t.value === value);

/**
 * Chinese literals in one Go file: [{key, site, line, en?}]. `en` is the
 * literal second argument of .Text(zh, en) when both arguments are literals.
 */
export function extractGo(source) {
  const tokens = tokenize(source);
  const out = [];
  const push = (tok, site, en) => {
    if (!tok || tok.type !== "str" || !HAN.test(tok.value)) return;
    const entry = { key: normalizeKey(tok.value, site), site, line: tok.line };
    if (en !== undefined) entry.en = en;
    out.push(entry);
  };
  for (let i = 0; i < tokens.length; i++) {
    const t = tokens[i];
    if (is(t, "str", "error") && is(tokens[i + 1], "punct", ":")) {
      push(tokens[i + 2], "error");
      continue;
    }
    if (t.type !== "ident" || !is(tokens[i + 1], "punct", "(")) continue;
    const arg = tokens[i + 2];
    const dotted = is(tokens[i - 1], "punct", ".");
    switch (t.value) {
      case "Errorf":
        push(arg, "errorf");
        break;
      case "New":
        if (dotted && is(tokens[i - 2], "ident", "errors")) push(arg, "errors.New");
        break;
      case "Text": {
        if (!dotted) break;
        const comma = tokens[i + 3];
        const second = tokens[i + 4];
        const close = tokens[i + 5];
        const literalPair = is(arg, "str") && is(comma, "punct", ",") && is(second, "str") && (is(close, "punct", ")") || is(close, "punct", ","));
        push(arg, "Text", literalPair ? second.value : undefined);
        break;
      }
      case "Message":
        if (dotted) push(arg, "Message");
        break;
    }
  }
  return out;
}

function walkGo(root, dir, files) {
  for (const entry of readdirSync(join(root, dir), { withFileTypes: true })) {
    const rel = dir ? `${dir}/${entry.name}` : entry.name;
    if (entry.isDirectory()) {
      if (entry.name === "testdata" || entry.name === "node_modules" || entry.name.startsWith(".")) continue;
      walkGo(root, rel, files);
    } else if (entry.name.endsWith(".go") && !entry.name.endsWith("_test.go") && !SKIP_FILES.has(entry.name)) {
      files.push(rel);
    }
  }
  return files;
}

/** Extract every key from internal/**.go: Map<key, {area, sites[], en?}>. */
export function extractRepo(root = repoRoot()) {
  const keys = new Map();
  const files = existsSync(join(root, "internal")) ? walkGo(root, "internal", []).sort() : [];
  for (const file of files) {
    const area = areaFor(file);
    for (const hit of extractGo(readFileSync(join(root, file), "utf8"))) {
      let entry = keys.get(hit.key);
      if (!entry) {
        entry = { areas: new Set(), sites: [], en: undefined, enArgs: new Set() };
        keys.set(hit.key, entry);
      }
      entry.areas.add(area);
      entry.sites.push(`${file}:${hit.line}`);
      if (hit.en !== undefined && !HAN.test(hit.en)) {
        if (entry.en === undefined) entry.en = hit.en;
        entry.enArgs.add(hit.en);
      }
    }
  }
  return keys;
}

// ---------------------------------------------------------------- catalogs

/** Sorted fmt verbs of text ("%%" excluded), as the Go loader compares them. */
export function placeholderSignature(text) {
  const verbs = [];
  for (const m of String(text).matchAll(/%(?:\[\d+\])?[-+# 0]*\d*(?:\.\d+)?([sdvq%])/g)) {
    if (m[1] !== "%") verbs.push(`%${m[1]}`);
  }
  return verbs.sort().join(",");
}

export function readCatalogs(root = repoRoot()) {
  const catalogs = {};
  for (const lang of LANGS) {
    catalogs[lang] = {};
    for (const area of AREAS) {
      const file = join(root, CATALOG_DIR, lang, `${area}.json`);
      catalogs[lang][area] = existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : {};
    }
  }
  return catalogs;
}

function writeCatalog(root, lang, area, entries) {
  const file = join(root, CATALOG_DIR, lang, `${area}.json`);
  mkdirSync(dirname(file), { recursive: true });
  writeFileSync(file, Object.keys(entries).length ? `${JSON.stringify(entries, null, 2)}\n` : "{}\n");
}

/** Area of a key: the catalog file that already holds it, else its source path. */
function keyArea(key, entry, catalogs) {
  for (const lang of LANGS) {
    for (const area of AREAS) {
      if (Object.prototype.hasOwnProperty.call(catalogs[lang][area], key)) return area;
    }
  }
  return AREAS.find((area) => entry.areas.has(area)) || "engine";
}

function merged(catalogs, lang) {
  const out = {};
  for (const area of AREAS) {
    for (const [k, v] of Object.entries(catalogs[lang][area])) if (!(k in out) && v) out[k] = v;
  }
  return out;
}

export function loadWebDict(root, relPath, globalName) {
  const file = join(root, relPath);
  if (!existsSync(file)) return {};
  const ctx = createContext({ window: {} });
  runInContext(readFileSync(file, "utf8"), ctx, { filename: relPath });
  const suffix = globalName.replace(/^LF_I18N_/, "");
  return {
    ...(ctx.window[`LF_I18N_EXACT_${suffix}`] || {}),
    ...(ctx.window[`LF_I18N_INLINE_${suffix}`] || {}),
    ...(ctx.window[globalName] || {}),
  };
}

const PAIRS = [["(", ")"], ["“", "”"], ["「", "」"], ["[", "]"]];
const count = (text, ch) => text.split(ch).length - 1;

/**
 * Style problems that make a translation unfit as a user-visible message:
 * a lowercase start where the English sentence is capitalized (web
 * dictionary fragments such as "dự án không tồn tại") or a capitalized
 * start where English is a lowercase sentence fragment, and brackets or quotes
 * that do not pair up although they pair in English (fragments such as
 * "Dự án “"). A leading word copied from the key (an identifier such as
 * "cloneUrl" or "zip") is not a style problem. Returns a list of reasons.
 */
export function translationStyleIssues(key, value, en) {
  const issues = [];
  if (typeof value !== "string" || !value) return issues;
  const word = /^\p{L}[\p{L}\p{N}_]*/u;
  const first = value.match(word)?.[0];
  const enFirst = typeof en === "string" ? en.trimStart().match(word)?.[0] : undefined;
  if (first && enFirst && !key.includes(first) && !key.includes(enFirst)) {
    const upper = (w) => w[0] !== w[0].toLowerCase();
    if (upper(enFirst) && !upper(first)) issues.push("starts lowercase while the English text is capitalized");
    if (!upper(enFirst) && upper(first)) issues.push("starts capitalized while the English text is a lowercase fragment");
  }
  for (const [open, close] of PAIRS) {
    const balanced = (text) => count(text, open) === count(text, close);
    if (!balanced(value) && (typeof en !== "string" || balanced(en))) issues.push(`unpaired ${open}${close}`);
  }
  return issues;
}

/** A seed is usable when it is a whole translation, not a markup fragment. */
function usableSeed(key, value, lang, en) {
  if (typeof value !== "string" || !value.trim() || HAN.test(value)) return false;
  if ([...key].length < 2 || value !== value.trim()) return false;
  if (/[\u3000-\u303f\uff01-\uff60]/.test(value)) return false;
  if (placeholderSignature(key) !== placeholderSignature(value)) return false;
  if (lang === "vi" && translationStyleIssues(key, value, en).length) return false;
  return lang === "en" || lang === "vi";
}

/**
 * Seed missing translations into the catalogs (in memory). Returns the number
 * of entries added per language.
 */
export function seedCatalogs(keys, catalogs, root = repoRoot()) {
  const viFallback = new Set(readKeyList(join(root, VI_FALLBACK_FILE)));
  const webEn = loadWebDict(root, "web/i18n-en.js", "LF_I18N_EN");
  const webVi = loadWebDict(root, "web/i18n-vi.js", "LF_I18N_VI");
  const added = { en: 0, vi: 0 };
  const have = { en: merged(catalogs, "en"), vi: merged(catalogs, "vi") };
  for (const [key, entry] of [...keys.entries()].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))) {
    const area = keyArea(key, entry, catalogs);
    const candidates = {
      en: [entry.en, webEn[key]],
      vi: [webVi[key]],
    };
    for (const lang of LANGS) {
      if (have[lang][key] || (lang === "vi" && viFallback.has(key))) continue;
      const value = candidates[lang].find((v) => usableSeed(key, v, lang, have.en[key]));
      if (!value) continue;
      catalogs[lang][area][key] = value;
      have[lang][key] = value;
      added[lang]++;
    }
  }
  return added;
}

// ---------------------------------------------------------------- stored English

const verbCount = (text) => (placeholderSignature(text) ? placeholderSignature(text).split(",").length : 0);

/**
 * Inline English arguments of .Text(zh, en) that differ from the English
 * catalog entry of a key with a Vietnamese entry: {key: [english...]}, keys
 * and variants sorted. A variant must have as many fmt verbs as its key.
 */
export function computeStoredEnglish(keys, catalogs) {
  const en = merged(catalogs, "en");
  const vi = merged(catalogs, "vi");
  const out = {};
  for (const key of [...keys.keys()].sort()) {
    if (!vi[key]) continue;
    const variants = [...keys.get(key).enArgs]
      .filter((v) => v && v !== en[key] && v.trim() && verbCount(v) === verbCount(key))
      .sort();
    if (variants.length) out[key] = variants;
  }
  return out;
}

export function formatStoredEnglish(stored) {
  return `${JSON.stringify(stored, null, 2)}\n`;
}

// ---------------------------------------------------------------- baseline

export function readKeyList(file) {
  if (!existsSync(file)) return [];
  const keys = [];
  for (const raw of readFileSync(file, "utf8").split("\n")) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    // Allow a trailing "# reason" after the JSON string in the allowlist.
    const literal = line.match(/^"(?:[^"\\]|\\.)*"/)?.[0];
    try {
      if (!literal || !/^(\s*#.*)?$/.test(line.slice(literal.length))) throw new Error("bad line");
      keys.push(JSON.parse(literal));
    } catch {
      throw new Error(`${relative(repoRoot(), file)}: not a JSON string: ${line}`);
    }
  }
  return keys;
}

export function readBaselines(root = repoRoot()) {
  const baselines = {};
  for (const area of AREAS) baselines[area] = readKeyList(join(root, BASELINE_DIR, `${area}.txt`));
  return baselines;
}

function writeBaseline(root, area, keys) {
  const file = join(root, BASELINE_DIR, `${area}.txt`);
  mkdirSync(dirname(file), { recursive: true });
  const header =
    `# Chinese keys of area "${area}" that still miss an English or Vietnamese catalog entry.\n` +
    "# Generated by: node scripts/i18n-catalog-sync.mjs --write-baseline (one JSON string per line).\n" +
    "# Translate them into internal/locale/catalog/{en,vi}/" + area + ".json and regenerate; do not add lines by hand.\n";
  writeFileSync(file, header + keys.map((k) => JSON.stringify(k)).join("\n") + (keys.length ? "\n" : ""));
}

// ---------------------------------------------------------------- report

/**
 * Compare source keys with the catalogs.
 * missing[area]: keys without both an en and a vi entry;
 * unlisted: missing keys in neither baseline nor allowlist (fail --check);
 * stale[area]: baseline keys that are translated or gone (warn).
 */
export function computeReport({ keys, catalogs, baselines, allowlist, viFallback = [] }) {
  const en = merged(catalogs, "en");
  const vi = merged(catalogs, "vi");
  const fallback = new Set(viFallback);
  const missing = Object.fromEntries(AREAS.map((a) => [a, []]));
  for (const [key, entry] of keys) {
    if (en[key] && (vi[key] || fallback.has(key))) continue;
    missing[keyArea(key, entry, catalogs)].push(key);
  }
  for (const area of AREAS) missing[area].sort();
  const listed = new Set([...Object.values(baselines).flat(), ...allowlist]);
  const unlisted = [];
  for (const area of AREAS) {
    for (const key of missing[area]) {
      if (!listed.has(key)) unlisted.push({ area, key, sites: keys.get(key).sites, en: !!en[key], vi: !!vi[key] });
    }
  }
  const missingSet = new Set(Object.values(missing).flat());
  const stale = Object.fromEntries(AREAS.map((a) => [a, (baselines[a] || []).filter((k) => !missingSet.has(k))]));
  const style = [];
  for (const area of AREAS) {
    for (const [key, value] of Object.entries(catalogs.vi[area] || {})) {
      if (fallback.has(key)) style.push({ area, key, issue: `listed in ${VI_FALLBACK_FILE} (stays English)` });
      for (const issue of translationStyleIssues(key, value, en[key])) style.push({ area, key, issue });
      if (droppedTrailingSpace(value, keys.get(key))) style.push({ area, key, issue: "drops the trailing space that the English Text() argument has" });
    }
  }
  return { missing, unlisted, stale, style };
}

/**
 * A label such as Text("用户：", "User: ") is concatenated with a value, so a
 * Vietnamese entry must keep the trailing space of the English argument.
 */
export function droppedTrailingSpace(value, entry) {
  if (typeof value !== "string" || !value || /\s$/.test(value)) return false;
  const args = entry?.enArgs ? [...entry.enArgs] : entry?.en !== undefined ? [entry.en] : [];
  return args.some((en) => / $/.test(en));
}

function preview(key) {
  const flat = key.replace(/\n/g, "\\n");
  return flat.length > 100 ? `${flat.slice(0, 97)}...` : flat;
}

export function run(argv = process.argv.slice(2), root = repoRoot()) {
  const flags = new Set(argv);
  const keys = extractRepo(root);
  const catalogs = readCatalogs(root);
  const lines = [];
  if (flags.has("--write")) {
    const added = seedCatalogs(keys, catalogs, root);
    for (const lang of LANGS) for (const area of AREAS) writeCatalog(root, lang, area, catalogs[lang][area]);
    lines.push(`seeded ${added.en} en and ${added.vi} vi entries`);
  }
  const storedFile = join(root, STORED_EN_FILE);
  const stored = formatStoredEnglish(computeStoredEnglish(keys, catalogs));
  if (flags.has("--write")) {
    mkdirSync(dirname(storedFile), { recursive: true });
    writeFileSync(storedFile, stored);
  }
  const allowlist = readKeyList(join(root, ALLOWLIST_FILE));
  const viFallback = readKeyList(join(root, VI_FALLBACK_FILE));
  let baselines = readBaselines(root);
  let report = computeReport({ keys, catalogs, baselines, allowlist, viFallback });
  if (flags.has("--write-baseline")) {
    for (const area of AREAS) writeBaseline(root, area, report.missing[area].filter((k) => !allowlist.includes(k)));
    baselines = readBaselines(root);
    report = computeReport({ keys, catalogs, baselines, allowlist, viFallback });
  }
  const total = keys.size;
  const missingCount = Object.values(report.missing).flat().length;
  lines.push(`${total} Chinese keys in internal/**.go; ${total - missingCount} have en+vi; ${missingCount} missing (${AREAS.map((a) => `${a} ${report.missing[a].length}`).join(", ")})`);
  for (const area of AREAS) {
    for (const key of report.stale[area]) lines.push(`warning: stale baseline entry in ${BASELINE_DIR}/${area}.txt: ${preview(key)}`);
  }
  let status = 0;
  if (report.style.length) {
    const action = flags.has("--check") ? "error" : "note";
    for (const s of report.style) lines.push(`${action}: ${CATALOG_DIR}/vi/${s.area}.json: ${s.issue}: ${preview(s.key)}`);
    if (flags.has("--check")) {
      lines.push(`${report.style.length} Vietnamese entries read as fragments. Rewrite them as full sentences, or delete them so English is shown.`);
      status = 1;
    }
  }
  if (report.unlisted.length) {
    const action = flags.has("--check") ? "error" : "note";
    for (const u of report.unlisted) {
      const lacks = [!u.en && "en", !u.vi && "vi"].filter(Boolean).join("+");
      lines.push(`${action}: new key without ${lacks} (${u.area}) at ${u.sites[0]}: ${preview(u.key)}`);
    }
    if (flags.has("--check")) {
      lines.push(`${report.unlisted.length} new Chinese keys miss a translation. Add them to ${CATALOG_DIR}/{en,vi}/<area>.json (or run --write to seed from Text/web dictionaries).`);
      status = 1;
    }
  }
  if ((existsSync(storedFile) ? readFileSync(storedFile, "utf8") : "{}\n") !== stored) {
    const action = flags.has("--check") ? "error" : "note";
    lines.push(`${action}: ${STORED_EN_FILE} is out of date with the English Text() arguments. Run --write to regenerate it.`);
    if (flags.has("--check")) status = 1;
  }
  return { status, output: lines.join("\n"), report };
}

const isMain = process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) {
  try {
    const { status, output } = run();
    (status ? console.error : console.log)(output);
    process.exit(status);
  } catch (err) {
    console.error(err?.stack || String(err));
    process.exit(2);
  }
}
