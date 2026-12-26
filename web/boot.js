// Apply the language before paint and share it with requests and return pages.
// Fork UI: Vietnamese (default) or English. Chinese is not a display language;
// a stored zh preference becomes vi. The server answers vi from its Vietnamese
// catalog and falls back to English, so text the catalog misses stays readable.
(() => {
  const root = document.documentElement;
  const valid = value => value === 'en' || value === 'vi';
  const display = value => (value === 'zh' ? 'vi' : value);
  let lang = 'vi';
  try {
    const cookie = display((document.cookie || '').match(/(?:^|;\s*)loopforge_ui_lang=(en|vi)(?:;|$)/)?.[1]);
    if (valid(cookie)) lang = cookie;
    const saved = display(localStorage.getItem('loopforge.lang'));
    if (valid(saved)) lang = saved;
    if (saved && saved !== lang) localStorage.setItem('loopforge.lang', lang);
  } catch (_) { /* Restricted storage still permits the default language. */ }
  window.lfLanguageCookie = value => {
    const next = display(value);
    if (!valid(next)) return;
    const secure = window.location?.protocol === 'https:' ? '; Secure' : '';
    try {
      // loopforge_lang is read by the server (zh|en|vi); loopforge_ui_lang keeps the page language.
      document.cookie = `loopforge_lang=${next}; Path=/; Max-Age=31536000; SameSite=Lax${secure}`;
      document.cookie = `loopforge_ui_lang=${next}; Path=/; Max-Age=31536000; SameSite=Lax${secure}`;
    } catch (_) { /* The browser can restrict cookies in embedded views. */ }
  };
  window.lfLanguageCookie(lang);
  // i18n.js replaces this with the dictionary-aware version; pages without it still pick en/zh.
  window.lfT = (zh, en) => (lang === 'en' && en !== undefined ? en : zh);
  root.dataset.lang = lang;
  root.lang = lang;
  if (document.readyState === 'loading') {
    // Parser-inserted, so the dictionary runs before the i18n.js tag that follows boot.js.
    document.write('<script src="/i18n-' + lang + '.js"><\/script>');
  }
  try {
    if (sessionStorage.getItem('loopforge.lang.motion') === 'in') {
      if (matchMedia('(prefers-reduced-motion: reduce)').matches) sessionStorage.removeItem('loopforge.lang.motion');
      else root.classList.add('lang-enter');
    }
  } catch (_) { /* Enter animation is optional when storage is blocked. */ }
})();
