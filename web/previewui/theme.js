(() => {
  const root = document.documentElement;
  const embedded = window.parent !== window;
  if (embedded) root.classList.add('is-embedded');

  const resolveInitialTheme = () => {
    try {
      const keys = ['agentflow.theme.v3', 'agentflow.native-chat.theme', 'loopforge.theme.v3'];
      for (const k of keys) {
        const pref = localStorage.getItem(k);
        if (pref === 'light' || pref === 'dark') return pref;
        if (pref === 'system') return matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
      }
      if (!embedded) {
        const saved = localStorage.getItem('loopforge.preview.theme');
        if (saved === 'light' || saved === 'dark') return saved;
      }
    } catch {}
    return '';
  };

  const applyTheme = theme => {
    if (theme === 'light' || theme === 'dark') root.dataset.previewTheme = theme;
  };
  applyTheme(resolveInitialTheme());

  // Inline catalog keyed by data-i18n-key. This page also ships inside static
  // ZIP exports, so it cannot load /i18n.js; the Chinese markup stays the
  // source text and is restored when switching back to zh.
  const plural = (n, one, many) => (n === 1 ? one : many);
  const I18N = {
    en: {
      'doc-title': 'Select Preview Site · LoopForge',
      brand: 'Multi-repository frontend preview',
      'theme-toggle': { 'aria-label': 'Toggle light/dark theme', title: 'Toggle light/dark theme' },
      title: 'Select Preview Site',
      count: n => `${n} ${plural(n, 'site', 'sites')}`,
      desc: n => `${n} frontend ${plural(n, 'repository', 'repositories')} built in this run. Select a site to preview.`,
      search: { placeholder: 'Filter by repository name or directory…', 'aria-label': 'Filter preview sites' },
      open: 'Open preview',
      empty: 'No matching preview sites',
    },
    vi: {
      'doc-title': 'Chọn trang xem trước · LoopForge',
      brand: 'Xem trước frontend nhiều kho mã',
      'theme-toggle': { 'aria-label': 'Chuyển giao diện sáng/tối', title: 'Chuyển giao diện sáng/tối' },
      title: 'Chọn trang xem trước',
      count: n => `${n} trang`,
      desc: n => `Lần chạy này đã dựng ${n} kho mã frontend. Chọn một trang để xem trước.`,
      search: { placeholder: 'Lọc theo tên kho mã hoặc thư mục…', 'aria-label': 'Lọc trang xem trước' },
      open: 'Mở xem trước',
      empty: 'Không có trang xem trước phù hợp',
    },
  };
  const LANGS = ['zh', 'en', 'vi'];
  const pickLang = value => {
    const v = String(value || '').toLowerCase();
    if (/^zh(?:-|$)/.test(v)) return 'zh';
    if (/^vi(?:-|$)/.test(v)) return 'vi';
    if (/^en(?:-|$)/.test(v)) return 'en';
    return '';
  };
  let lang = pickLang(navigator.language) || 'en';
  try {
    const saved = localStorage.getItem('loopforge.lang');
    if (LANGS.includes(saved)) lang = saved;
  } catch {}
  const TRANSLATED_ATTRS = ['aria-label', 'title', 'placeholder'];
  const original = el => {
    if (!el.__lfZh) {
      const zh = { text: el.textContent };
      TRANSLATED_ATTRS.forEach(a => { if (el.hasAttribute(a)) zh[a] = el.getAttribute(a); });
      el.__lfZh = zh;
    }
    return el.__lfZh;
  };
  const applyLang = nextLang => {
    if (!LANGS.includes(nextLang)) return;
    lang = nextLang;
    root.lang = lang === 'zh' ? 'zh-CN' : lang;
    const table = I18N[lang];
    const countEl = document.querySelector('[data-site-count]');
    const n = Number(countEl?.dataset.siteCount || document.querySelectorAll('.site-item').length || '0');
    document.querySelectorAll('[data-i18n-key]').forEach(el => {
      const zh = original(el);
      let entry = table ? table[el.dataset.i18nKey] : undefined;
      if (typeof entry === 'function') entry = entry(n);
      if (entry === undefined) entry = zh;
      else if (typeof entry === 'string') entry = { ...zh, text: entry };
      else entry = { ...zh, ...entry };
      if (entry.text !== undefined && el.children.length === 0 && el.textContent !== entry.text) el.textContent = entry.text;
      TRANSLATED_ATTRS.forEach(a => { if (entry[a] !== undefined) el.setAttribute(a, entry[a]); });
      if (el.tagName === 'TITLE') document.title = entry.text;
    });
  };

  const collectSites = () => {
    const links = [...document.querySelectorAll('main a[href]')];
    return links.map(link => {
      let name = link.dataset.siteName || '';
      let dir = link.dataset.siteDir || '';
      if (!name) {
        const clone = link.cloneNode(true);
        const small = clone.querySelector('small');
        if (small) {
          dir = small.textContent.trim();
          small.remove();
        }
        name = clone.textContent.trim();
      }
      return { name, dir, href: link.href };
    }).filter(s => s.href);
  };

  let parentOrigin = '';
  try {
    if (document.referrer) {
      const ref = new URL(document.referrer);
      if (ref.protocol === 'http:' || ref.protocol === 'https:') parentOrigin = ref.origin;
    }
  } catch {}

  const postToParent = payload => {
    if (!embedded || !parentOrigin) return;
    try {
      window.parent.postMessage(payload, parentOrigin);
    } catch {}
  };

  if (embedded) {
    window.addEventListener('message', event => {
      if (event.source !== window.parent || event.data?.type !== 'loopforge:preview-theme') return;
      if (event.origin && event.origin !== 'null') parentOrigin = event.origin;
      const { theme, lang: nextLang } = event.data;
      applyTheme(theme);
      if (nextLang) applyLang(nextLang);
      if (document.readyState !== 'loading') {
        postToParent({ type: 'loopforge:preview-sites', sites: collectSites() });
      }
    });
  }

  document.addEventListener('DOMContentLoaded', () => {
    applyLang(lang);
    const sites = collectSites();
    if (embedded) {
      postToParent({ type: 'loopforge:preview-sites', sites });
    }
    document.querySelector('main')?.addEventListener('click', event => {
      const link = event.target.closest?.('a[href]');
      if (!link || !embedded) return;
      const item = sites.find(s => s.href === link.href) || { name: link.dataset.siteName || link.textContent.trim(), dir: link.dataset.siteDir || '', href: link.href };
      postToParent({ type: 'loopforge:preview-site-selected', ...item });
    });
    const search = document.querySelector('[data-site-search]');
    const empty = document.querySelector('[data-site-empty]');
    if (search) {
      search.addEventListener('input', () => {
        const q = search.value.trim().toLocaleLowerCase();
        let shown = 0;
        document.querySelectorAll('.site-item').forEach(li => {
          const link = li.querySelector('a[href]');
          const hay = `${link?.dataset.siteName || ''} ${link?.dataset.siteDir || ''}`.toLocaleLowerCase();
          const match = !q || hay.includes(q);
          li.hidden = !match;
          if (match) shown++;
        });
        if (empty) empty.hidden = shown > 0;
      });
    }
    const toggle = document.querySelector('[data-site-theme-toggle]');
    if (toggle) {
      toggle.addEventListener('click', () => {
        const current = root.dataset.previewTheme || (matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light');
        const next = current === 'dark' ? 'light' : 'dark';
        applyTheme(next);
        try { localStorage.setItem('loopforge.preview.theme', next); } catch {}
      });
    }
  });
})();
