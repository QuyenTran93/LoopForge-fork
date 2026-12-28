import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { JSDOM } from 'jsdom';

const root = new URL('../../web/previewui/', import.meta.url);
const HAN = /[\u3400-\u9fff]/;

// Render the Go html/template by hand so the test runs without a Go toolchain.
function renderPicker(count) {
  const src = readFileSync(new URL('index.go', root), 'utf8');
  let tpl = src.slice(src.indexOf('Parse(`') + 7, src.indexOf('`))', src.indexOf('Parse(`')));
  const script = readFileSync(new URL('theme.js', root), 'utf8');
  const style = readFileSync(new URL('sites.css', root), 'utf8');
  const range = tpl.match(/\{\{range \$i, \$s := \.\}\}([\s\S]*?)\{\{end\}\}\s*<\/ul>/);
  const item = range[1].replace(/\{\{if and \$s\.WorkspaceDir[\s\S]*?\{\{end\}\}/g, '');
  const cards = Array.from({ length: count }, (_, i) => item
    .replaceAll('{{$s.Href}}', `_loopforge-sites/${i + 1}/index.html`)
    .replaceAll('{{$s.Name}}', `Site ${i + 1}`)
    .replaceAll('{{siteNum $i}}', String(i + 1).padStart(2, '0'))).join('');
  tpl = tpl.replace(range[0], cards + '</ul>')
    .replace('{{presentation}}', `<style>${style}</style><script>${script}</script>`)
    .replaceAll('{{len .}}', String(count))
    .replace(/\{\{if searchable \(len \.\)\}\}([\s\S]*?)\{\{end\}\}/, count >= 5 ? '$1' : '');
  assert.ok(!tpl.includes('{{'), 'template fully rendered');
  return tpl;
}

async function openPicker(lang, count = 6) {
  const dom = new JSDOM(renderPicker(count), {
    runScripts: 'dangerously',
    url: 'https://preview.example/',
    beforeParse(window) {
      if (lang) window.localStorage.setItem('loopforge.lang', lang);
      window.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
    },
  });
  if (dom.window.document.readyState === 'loading') {
    await new Promise(resolve => dom.window.document.addEventListener('DOMContentLoaded', () => setTimeout(resolve, 0)));
  }
  return dom;
}

function visibleHan(doc) {
  const found = [];
  const walker = doc.createTreeWalker(doc.documentElement, 4);
  for (let n = walker.nextNode(); n; n = walker.nextNode()) {
    const tag = n.parentElement?.tagName;
    if (tag === 'SCRIPT' || tag === 'STYLE') continue;
    if (HAN.test(n.nodeValue)) found.push(n.nodeValue.trim());
  }
  doc.querySelectorAll('*').forEach(el => {
    for (const a of ['aria-label', 'title', 'placeholder', 'alt']) {
      const v = el.getAttribute(a);
      if (v && HAN.test(v)) found.push(`${a}=${v}`);
    }
  });
  if (HAN.test(doc.title)) found.push(`document.title=${doc.title}`);
  return found;
}

for (const [lang, expected] of [
  ['vi', { title: 'Chọn trang xem trước', count: '6 trang', theme: 'Chuyển giao diện sáng/tối', search: 'Lọc trang xem trước', htmlLang: 'vi' }],
  ['en', { title: 'Select Preview Site', count: '6 sites', theme: 'Toggle light/dark theme', search: 'Filter preview sites', htmlLang: 'en' }],
]) {
  test(`the preview site picker shows no Chinese in ${lang}, including aria-label and title`, async () => {
    const dom = await openPicker(lang);
    const doc = dom.window.document;
    assert.deepEqual(visibleHan(doc), []);
    assert.equal(doc.documentElement.lang, expected.htmlLang);
    assert.equal(doc.querySelector('h1').textContent, expected.title);
    assert.equal(doc.querySelector('[data-site-count]').textContent, expected.count);
    const toggle = doc.querySelector('[data-site-theme-toggle]');
    assert.equal(toggle.getAttribute('aria-label'), expected.theme);
    assert.equal(toggle.getAttribute('title'), expected.theme);
    assert.equal(doc.querySelector('[data-site-search]').getAttribute('aria-label'), expected.search);
    assert.ok(doc.title.endsWith('· LoopForge'));
    assert.equal(doc.querySelectorAll('svg').length > 0, true, 'icons are kept');
    dom.window.close();
  });
}

test('the preview site picker uses singular English for one site and keeps Chinese for zh', async () => {
  const one = await openPicker('en', 1);
  assert.equal(one.window.document.querySelector('[data-site-count]').textContent, '1 site');
  assert.match(one.window.document.querySelector('[data-i18n-key="desc"]').textContent, /^1 frontend repository built/);
  one.window.close();
  const zh = await openPicker('zh');
  const doc = zh.window.document;
  assert.equal(doc.documentElement.lang, 'zh-CN');
  assert.equal(doc.querySelector('h1').textContent, '选择预览站点');
  assert.equal(doc.querySelector('[data-site-theme-toggle]').getAttribute('title'), '切换明暗主题');
  assert.equal(doc.querySelector('[data-site-count]').textContent, '6 个站点');
  zh.window.close();
});

test('every Chinese element of the picker template carries a data-i18n-key with en and vi entries', () => {
  const src = readFileSync(new URL('index.go', root), 'utf8');
  const script = readFileSync(new URL('theme.js', root), 'utf8');
  const lines = src.split('\n').filter(l => HAN.test(l) && /^\s*</.test(l));
  assert.ok(lines.length >= 9);
  for (const line of lines) {
    const key = line.match(/data-i18n-key="([^"]+)"/)?.[1];
    assert.ok(key, `missing data-i18n-key: ${line.trim()}`);
    const quoted = key.includes('-') ? `'${key}'` : key;
    const entries = script.split('\n').filter(l => l.trim().startsWith(`${quoted}:`));
    assert.equal(entries.length, 2, `en+vi entries for ${key}`);
  }
});
