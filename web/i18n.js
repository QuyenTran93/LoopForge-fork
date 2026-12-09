// Runtime UI translation. The app renders Chinese copy directly; in English
// or Vietnamese mode this layer rewrites text nodes and a few attributes as
// they appear, using the zh→locale dictionary in i18n-en.js / i18n-vi.js.
(() => {
  // Close over document: jsdom MutationObserver callbacks leave the VM global
  // scope, so a bare `document` lookup can be undefined there.
  const doc = document;
  const root = doc.documentElement;
  const lang = root.dataset.lang === 'en' ? 'en' : 'vi';
  window.lfLang = () => lang;
  window.lfSetLang = next => {
    const value = next === 'en' ? 'en' : 'vi';
    const current = root.dataset.lang === 'en' ? 'en' : 'vi';
    if (value === current || root.classList.contains('lang-leaving')) return;
    window.lfLanguageCookie?.(value);
    try { localStorage.setItem('loopforge.lang', value); } catch { /* A blocked store keeps the previous language after reload. */ }
    // Pages that hold unsaved input (the login form) stash it before the reload.
    try { window.dispatchEvent(new Event('loopforge:lang-leave')); } catch { /* Listeners must not block the switch. */ }
    const groups = [...doc.querySelectorAll('.lang-switch')];
    for (const group of groups) {
      group.querySelectorAll('[data-lang-value]').forEach(btn => {
        const on = btn.dataset.langValue === value;
        btn.classList.toggle('active', on);
        btn.setAttribute('aria-checked', String(on));
      });
    }
    const reduce = matchMedia('(prefers-reduced-motion: reduce)').matches;
    if (reduce) { location.reload(); return; }
    try { sessionStorage.setItem('loopforge.lang.motion', 'in'); } catch { /* Fade-in is skipped when the flag cannot be stored. */ }
    root.classList.add('lang-leaving');
    let done = false;
    const finish = () => { if (!done) { done = true; location.reload(); } };
    const indicator = groups.find(group => group.getClientRects().length)?.querySelector(':scope > [data-sliding-indicator]');
    if (indicator) {
      indicator.addEventListener('transitionend', event => {
        if (event.target === indicator && (event.propertyName === 'transform' || event.propertyName === 'width')) finish();
      });
    }
    setTimeout(finish, 560);
  };

  // Fragment rules only use the main dictionary; EXACT entries (upstream
  // LF_I18N_EXACT_EN, generated LF_I18N_EXACT_VI) match whole strings only.
  const mainDict = (lang === 'vi' ? window.LF_I18N_VI : window.LF_I18N_EN) || {};
  const dict = {...((lang === 'vi' ? window.LF_I18N_EXACT_VI : window.LF_I18N_EXACT_EN) || {}), ...mainDict};
  window.lfT = (zh, en, vi) => {
    if (lang === 'vi') return vi || dict[zh] || en || zh;
    return en || dict[zh] || zh;
  };

  function bindLangSwitch() {
    const current = root.dataset.lang === 'en' ? 'en' : 'vi';
    doc.querySelectorAll('.lang-switch').forEach(group => {
      group.querySelectorAll('[data-lang-value]').forEach(btn => {
        const on = btn.dataset.langValue === current;
        if (current === 'en') {
          const chinese = btn.dataset.langValue === 'zh';
          if (chinese && btn.textContent.trim() === '中') btn.textContent = 'ZH';
          btn.setAttribute('aria-label', chinese ? 'Chinese' : 'English');
        }
        btn.classList.toggle('active', on);
        btn.setAttribute('aria-checked', String(on));
        btn.tabIndex = on ? 0 : -1;
        if (btn.dataset.langBound) return;
        btn.dataset.langBound = '1';
        btn.addEventListener('click', () => window.lfSetLang(btn.dataset.langValue));
      });
      if (!group.dataset.langKeys) {
        group.dataset.langKeys = '1';
        group.addEventListener('keydown', event => {
          if (event.altKey || event.ctrlKey || event.metaKey || !['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return;
          const buttons = [...group.querySelectorAll('[data-lang-value]')];
          if (!buttons.length) return;
          event.preventDefault();
          const index = Math.max(0, buttons.findIndex(btn => btn.classList.contains('active')));
          const nextIndex = event.key === 'Home' ? 0 : event.key === 'End' ? buttons.length - 1 : (index + (event.key === 'ArrowRight' ? 1 : -1) + buttons.length) % buttons.length;
          buttons[nextIndex].focus();
          buttons[nextIndex].click();
        });
      }
      window.AgentFlowSlidingTabs?.mount(group, { activeSelector: '.active', auto: true, compact: true, cacheKey: group.id || 'lang-switch' });
    });
  }
  function finishLangEnter() {
    if (!root.classList.contains('lang-enter')) return;
    try { sessionStorage.removeItem('loopforge.lang.motion'); } catch { /* The flag only skips the splash on the next load. */ }
    const shell = doc.querySelector('.app-shell, .login-card');
    const clear = () => root.classList.remove('lang-enter', 'lang-shown');
    requestAnimationFrame(() => requestAnimationFrame(() => {
      root.classList.add('lang-shown');
      if (!shell) { clear(); return; }
      shell.addEventListener('transitionend', event => {
        if (event.target === shell && event.propertyName === 'opacity') clear();
      });
      setTimeout(clear, 700);
    }));
  }
  function startLangMotion() {
    bindLangSwitch();
    finishLangEnter();
  }
  if (doc.readyState === 'loading') doc.addEventListener('DOMContentLoaded', startLangMotion, { once: true });
  else startLangMotion();

  // HAN detects source text that still needs translation (Han + CJK punctuation).
  // HAN_CHARS filters dictionary values: only reject entries that still contain real Han,
  // so Vietnamese/English values that keep a CJK period/quote are still usable.
  const HAN_CHARS = /[\u3400-\u9fff]/;
  const HAN = /[\u3400-\u9fff\u300c\u300d\uff0c\u3002\uff1a\uff08\uff09\u3001\uff1b\uff01\uff1f]/;
  const SKIP = new Set(['SCRIPT', 'STYLE', 'TEXTAREA', 'CODE', 'PRE', 'NOSCRIPT']);
  // Attributes: skip only editors / explicit opt-out (still translate .markdown-body
  // aria-label and PRE chrome). Text nodes use tighter rules in translateText.
  const SKIP_ATTR_SEL = '[data-i18n-skip],.monaco-editor,.xterm,[contenteditable="true"]';
  // User-authored text only gets whole-string dictionary hits, never fragment
  // rewrites, so a sentence typed by a person is not turned into mixed prose.
  const DATA_SEL = '[data-i18n-data],.ai-user-bubble,.ai-think-body,.collab-process-body,.collab-list-item,.issue-title-cell b,#issueDetailTitle,.detail-desc,.comment-row p';
  const ATTRS = ['placeholder', 'title', 'alt', 'aria-label', 'aria-placeholder', 'aria-description', 'aria-roledescription', 'data-tip', 'data-tooltip', 'data-title'];
  // data-i18n-data-attrs="aria-label title" marks only those attributes as
  // user data, for an element whose own copy must still be translated.
  const dataAttr = (el, name) => !!closestAcrossShadow(el, DATA_SEL) || (el.getAttribute('data-i18n-data-attrs') || '').split(/\s+/).includes(name);
  // data-i18n-skip-attrs="title" leaves those attributes untouched: the page
  // already wrote them in the active language around a name people typed.
  const skipAttr = (el, name) => (el.getAttribute('data-i18n-skip-attrs') || '').split(/\s+/).includes(name);
  const escape = s => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  // Short labels (外观, 保存) are applied only as whole-string matches.
  // Fragment replace of 1–2 character keys produced mixed Chinese/Vietnamese.
  // ≥3 Han, or any Han mixed with Latin (省 Token / 减少 Token / Worker日志).
  const fragments = Object.keys(mainDict).filter(k => {
    const han = (k.match(/[\u3400-\u9fff]/g) || []).length;
    if (han < 1) return false;
    if (han < 3 && !/[A-Za-z]/.test(k)) return false;
    const val = dict[k];
    return typeof val === 'string' && val.length && !HAN_CHARS.test(val);
  }).sort((a, b) => b.length - a.length);
  const fragmentREs = [];
  const CHUNK = 200;
  for (let i = 0; i < fragments.length; i += CHUNK) {
    const chunk = fragments.slice(i, i + CHUNK);
    fragmentREs.push(new RegExp('(?<![\\u3400-\\u9fff])(?:' + chunk.map(escape).join('|') + ')(?![\\u3400-\\u9fff])', 'g'));
  }
  function applyFragments(text) {
    const wordy = /[A-Za-zÀ-ỹ0-9]/;
    for (const re of fragmentREs) {
      text = text.replace(re, (m, offset, full) => {
        let rep = dict[m];
        if (typeof rep !== 'string') return m;
        const before = full[offset - 1] || '';
        const after = full[offset + m.length] || '';
        if (wordy.test(before) && wordy.test(rep[0] || '')) rep = ' ' + rep;
        if (wordy.test(rep[rep.length - 1] || '') && wordy.test(after)) rep = rep + ' ';
        return rep;
      });
    }
    return text;
  }
  // Whole-string %s templates so runtime text like 给规则起个名字 hits 给%s起个名字.
  const printfKeys = Object.keys(dict)
    .filter(k => {
      if (!k.includes('%s')) return false;
      const val = dict[k];
      if (typeof val !== 'string' || !val || HAN_CHARS.test(val)) return false;
      const lit = k.replace(/%s/g, '');
      const han = (lit.match(/[\u3400-\u9fff]/g) || []).length;
      if (han >= 2) return true;
      // Single-Han affix templates (`较%s`, `%s 项`, `%s值`) need whole-string printf
      // because fragment rules exclude keys with <3 Han and no Latin.
      if (han >= 1 && lit.trim().length >= 1) return true;
      return /[A-Za-z]{2,}/.test(lit) && lit.trim().length >= 3;
    })
    .sort((a, b) => b.length - a.length || a.split('%s').length - b.split('%s').length);
  const printfPatterns = printfKeys.map(k => {
    const parts = k.split('%s');
    let reSrc = '^';
    for (let i = 0; i < parts.length; i++) {
      reSrc += escape(parts[i]);
      if (i < parts.length - 1) reSrc += '([\\s\\S]+?)';
    }
    reSrc += '$';
    return { re: new RegExp(reSrc), key: k };
  });
  function translateSlot(slot) {
    const trimmed = slot && String(slot).trim();
    if (
      trimmed &&
      Object.prototype.hasOwnProperty.call(dict, trimmed) &&
      dict[trimmed] &&
      !HAN_CHARS.test(dict[trimmed])
    ) {
      return String(slot).replace(trimmed, dict[trimmed]);
    }
    return slot;
  }
  function applyPrintf(text) {
    const trimmed = text.trim();
    for (const { re, key } of printfPatterns) {
      const m = trimmed.match(re);
      if (!m) continue;
      // Reject greedy short suffixes (e.g. %s运行) that swallow compound Chinese.
      // Slots may be numbers/Latin/exact dict keys only — never raw Han (even 1 char),
      // so 正在%s%s%s cannot carve 正在执行子 LOOP into 执/行/….
      // Exception: keys with enough fixed Han literals (≥3) are unique enough that
      // Han slots are safe (e.g. evolution title …（当前：%s）); fragments clean slots.
      const litHan = ((key.replace(/%s/g, '')).match(/[\u3400-\u9fff]/g) || []).length;
      const slots = m.slice(1);
      if (litHan < 3 && slots.some(slot => {
        const t = String(slot || '').trim();
        if (!t || !HAN_CHARS.test(t)) return false;
        if (Object.prototype.hasOwnProperty.call(dict, t) && dict[t] && !HAN_CHARS.test(dict[t])) return false;
        return (t.match(/[\u3400-\u9fff]/g) || []).length >= 1;
      })) continue;
      let i = 1;
      const filled = dict[key].replace(/%s/g, () => translateSlot(m[i++]));
      return text.replace(trimmed, filled);
    }
    return text;
  }
  const punct = [[/，/g, ', '], [/。/g, '. '], [/：/g, ': '], [/；/g, '; '], [/、/g, ', '], [/！/g, '! '], [/？/g, '? '], [/（/g, ' ('], [/）/g, ') '], [/「|」/g, '"'], [/『|』/g, '"']];
  const MONTHS_EN = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
  const MONTHS_VI = ['Thg 1', 'Thg 2', 'Thg 3', 'Thg 4', 'Thg 5', 'Thg 6', 'Thg 7', 'Thg 8', 'Thg 9', 'Thg 10', 'Thg 11', 'Thg 12'];
  const MONTHS = lang === 'vi' ? MONTHS_VI : MONTHS_EN;
  // Digit+unit affixes (incl. short 1-Han units that dict fragments exclude).
  const UNITS = lang === 'vi'
    ? {
        次: ['lần', 'lần'], 步: ['bước', 'bước'], 个: ['', ''], 台: ['', ''], 条: ['', ''],
        项: ['mục', 'mục'], 轮: ['vòng', 'vòng'], 篇: ['bài', 'bài'], 类: ['loại', 'loại'],
        位: ['người', 'người'], 字: ['ký tự', 'ký tự'], 值: ['giá trị', 'giá trị'],
        亿: null, 万: null,
      }
    : {
        次: ['time', 'times'], 步: ['step', 'steps'], 个: ['', ''], 台: ['', ''], 条: ['', ''],
        项: ['item', 'items'], 轮: ['round', 'rounds'], 篇: ['article', 'articles'], 类: ['kind', 'kinds'],
        位: ['person', 'people'], 字: ['character', 'characters'], 值: ['value', 'values'],
        亿: null, 万: null,
      };
  const level = lang === 'vi' ? {高: 'Cao', 中: 'Trung bình', 低: 'Thấp'} : {高: 'High', 中: 'Medium', 低: 'Low'};
  const stage = lang === 'vi' ? 'Giai đoạn $1' : 'Stage $1';
  const round = lang === 'vi' ? 'Vòng $1' : 'Round $1';
  const inout = lang === 'vi' ? 'Vào $1 / Ra $2' : 'In $1 / Out $2';
  const stepOf = lang === 'vi' ? 'Bước $1/$2' : 'Step $1 of $2';
  const stepOnly = lang === 'vi' ? 'Bước $1' : 'Step $1';
  // Counted nouns before a fragment such as 个任务 can hide the number.
  // Only a count that stands apart from other Chinese text is UI copy ("3 个模型",
  // "每 10 次"). One inside a name such as "每 2 次重试的修复 LOOP（3 个模型）" is
  // what the user typed.
  const vi = lang === 'vi';
  const CJK = '[\\u3000-\\u303f\\u3400-\\u9fff\\uf900-\\ufaff\\uff00-\\uffef]';
  const counted = body => new RegExp(`(?<!${CJK}\\s*)${body}(?!\\s*${CJK})`, 'g');
  const pl = (n, one, many) => (n === '1' ? one : many);
  const countedNouns = [
    [counted('(?:共\\s*)?(\\d+)\\s*个自定义模型'), (_, n) => (vi ? `${n} mô hình tùy chỉnh` : `${n} custom model${pl(n, '', 's')}`)],
    [counted('(?:共\\s*)?(\\d+)\\s*个模型'), (_, n) => (vi ? `${n} mô hình` : `${n} model${pl(n, '', 's')}`)],
    [counted('(?:共\\s*)?(\\d+)\\s*个任务'), (_, n) => (vi ? `${n} tác vụ` : `${n} task${pl(n, '', 's')}`)],
    [counted('每\\s*(\\d+)\\s*次'), (_, n) => (vi ? `Mỗi ${n} lần chạy` : `Every ${n} run${pl(n, '', 's')}`)],
    [/每\s*(\d+)\s*分钟/g, (_, n) => (vi ? `Mỗi ${n} phút` : `Every ${n} min`)],
    // A single recent run reads "Last run", not "Last 1 runs" from the 最近 %s 次 template.
    ...(vi ? [] : [[/^最近\s*1\s*次\s*·\s*/, 'Last run · ']]),
  ];
  const patterns = [
    // LOOP trace detection summary (internal/runeval/sop_detection.go): the fixed
    // wording survives whole-string lookup, the count needs a pattern.
    [/发现\s*(\d+)\s*条运行轨迹问题/g, (_, n) => (vi ? `Phát hiện ${n} vấn đề trong vết chạy` : `Found ${n} run trace issue${n === '1' ? '' : 's'}`)],
    [/第\s*(\d+)\s*步[，,]\s*共\s*(\d+)\s*步/g, stepOf],
    [/第\s*(\d+)\s*步(?![\u3400-\u9fff])/g, stepOnly],
    [/第\s*(\d+)\s*(?:阶段|Stage)/g, stage],
    [/阶段\s*(\d+)(?:\s*\/\s*(\d+))?/g, (_, a, b) => (b ? (lang === 'vi' ? `Giai đoạn ${a}/${b}` : `Stage ${a}/${b}`) : (lang === 'vi' ? `Giai đoạn ${a}` : `Stage ${a}`))],
    [/第\s*(\d+)\s*(?:轮|Round)/g, round],
    [/ · (高|中|低) · /g, (_, p) => ` · ${level[p]} · `],
    [/入\s*(\d+)\s*\/\s*出\s*(\d+)/g, inout],
    [/(\d{4})年(\d{1,2})月/g, (_, y, m) => `${MONTHS[m - 1] || m} ${y}`],
    [/(^|[^\d])(\d{1,2})月(?![\u3400-\u9fff])/g, (_, pre, m) => pre + (MONTHS[m - 1] || m)],
    [/Last\s*1\s*times?\s*·\s*/g, 'Last run · '],
    [/共\s*(\d+)/g, lang === 'vi' ? 'Tổng $1' : '$1'],
    [/更新于/g, lang === 'vi' ? 'cập nhật lúc' : 'updated'],
    // Schedule rows: "最近：<time>，<status>" (sync-schedule.js), worded like the 最近：%s template;
    // the status slot holds Chinese, so that template does not apply.
    [/^最近[：:]\s*/, lang === 'vi' ? 'Gần nhất: ' : 'Recent: '],
    [/近\s*(\d+)\s*天/g, lang === 'vi' ? 'Gần $1 ngày' : 'Last $1 days'],
    [/最近\s*(\d+)\s*天/g, lang === 'vi' ? '$1 ngày gần đây' : 'Last $1 days'],
    [/成功率/g, lang === 'vi' ? 'Tỷ lệ thành công' : 'Success rate'],
    [/累计/g, lang === 'vi' ? 'Tổng' : 'Total'],
    [/(\d+)\s*人(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1 người' : '$1 people'],
    [/(\d+)\s*单(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1 yêu cầu' : '$1 issues'],
    [/(^|[\s·])成功\s+(\d+)/g, lang === 'vi' ? '$1Thành công $2' : '$1Succeeded $2'],
    [/(^|[\s·])失败\s+(\d+)/g, lang === 'vi' ? '$1Thất bại $2' : '$1Failed $2'],
    [/于\s+(\d{1,2}:\d{2})/g, lang === 'vi' ? 'lúc $1' : 'at $1'],
    [/默认[:：]\s*/g, lang === 'vi' ? 'Mặc định: ' : 'Default: '],
    [/创建\s+/g, lang === 'vi' ? 'Tạo ' : 'Created '],
    [/LoopForge 云端/g, 'LoopForge Cloud'],
    [/云端/g, 'Cloud'],
    [/停下(?=[\u3400-\u9fffA-Za-zÀ-ỹ])/g, lang === 'vi' ? 'Dừng ' : 'Pause '],
    [/^停下$/g, lang === 'vi' ? 'Dừng' : 'Pause'],
    [/并归档/g, lang === 'vi' ? ' và lưu trữ' : ' and archive'],
    [/按\s*(?=SOP|PR|MR)/g, lang === 'vi' ? 'Theo ' : 'By '],
    [/(\d{4}-\d{2}-\d{2})\s*至\s*(\d{4}-\d{2}-\d{2})/g, '$1 – $2'],
    // Time units: keep 分钟/小时 ahead of bare 分; 刚刚 after · or alone.
    [/(\d+(?:\.\d+)?)\s*分钟前/g, lang === 'vi' ? '$1 phút trước' : '$1m ago'],
    [/(\d+(?:\.\d+)?)\s*小时前/g, lang === 'vi' ? '$1 giờ trước' : '$1h ago'],
    [/(\d+(?:\.\d+)?)\s*天前/g, lang === 'vi' ? '$1 ngày trước' : '$1d ago'],
    [/(\d+(?:\.\d+)?)\s*秒前/g, lang === 'vi' ? '$1 giây trước' : '$1s ago'],
    [/(\d+(?:\.\d+)?)\s*分钟(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1 phút' : '$1 min'],
    [/(\d+(?:\.\d+)?)\s*小时(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1 giờ' : '$1h'],
    [/(\d+(?:\.\d+)?)\s*秒(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1 giây' : '$1s'],
    // N 分 M 秒 = duration; bare N 分 = score points in this UI.
    [/(\d+(?:\.\d+)?)\s*分\s+(\d+(?:\.\d+)?)\s*秒(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1 phút $2 giây' : '$1m $2s'],
    [/(\d+(?:\.\d+)?)\s*分(?![\u3400-\u9fff钟])/g, lang === 'vi' ? '$1 điểm' : '$1 pts'],
    [/(^|[\s·（(])刚刚(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1Vừa xong' : '$1just now'],
    [/(^|[\s·])尚未(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1Chưa' : '$1Not yet'],
    [/（等待\s*([^）]+)）/g, lang === 'vi' ? '(chờ $1)' : '(waiting $1)'],
    [/\(等待\s*([^)]+)\)/g, lang === 'vi' ? '(chờ $1)' : '(waiting $1)'],
    [/等待(?=\s*[\d])/g, lang === 'vi' ? 'chờ' : 'waiting'],
    // Timing chip: 执行/端到端 are 2-char labels before durations (not fragment-eligible alone).
    [/执行(?=\s*[\d.])/g, lang === 'vi' ? 'Chạy' : 'Run'],
    [/端到端(?=\s*[\d.])/g, lang === 'vi' ? 'Đầu cuối' : 'End-to-end'],
    [/已占\s*(\d+)\s*\/\s*(\d+)/g, lang === 'vi' ? 'Đã dùng $1 / $2' : 'Used $1 / $2'],
    [/(^|[\s·])不限(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1Không giới hạn' : '$1Unlimited'],
    [/并行\s*(\d+)/g, lang === 'vi' ? 'song song $1' : 'parallel $1'],
    [/^[？?]+/, ''],
    // Scale units used in skillhub download counts (亿/万 → M/K style).
    [/(\d+(?:\.\d+)?)\s*亿(?![\u3400-\u9fff])/g, (_, n) => {
      const v = Number(n) * 100;
      return lang === 'vi' ? `${v} triệu` : `${v}M`;
    }],
    [/(\d+(?:\.\d+)?)\s*万(?![\u3400-\u9fff])/g, (_, n) => {
      const v = Number(n) * 10;
      const rounded = Number.isInteger(v) ? String(v) : v.toFixed(1).replace(/\.0$/, '');
      return lang === 'vi' ? `${rounded} nghìn` : `${rounded}K`;
    }],
    // Prefix fragments that are <3 Han alone (较/本/该) before a Latin/digit hole.
    [/较(?=[\wÀ-ỹ(])/g, lang === 'vi' ? 'So với ' : 'vs. '],
    [/本(?=[\wÀ-ỹ])/g, lang === 'vi' ? '' : 'This '],
    [/该(?=[\wÀ-ỹ])/g, lang === 'vi' ? '' : 'This '],
    [/该(月|周|日)(?=[\s\d])/g, (_, g) => {
      const map = lang === 'vi'
        ? {月: 'tháng này', 周: 'tuần này', 日: 'hôm nay'}
        : {月: 'this month', 周: 'this week', 日: 'today'};
      return map[g] || g;
    }],
    // Suffix 值 after Latin/digit labels (API_KEY值); 等 after a value.
    [/([A-Za-z0-9_)\]])值(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1 giá trị' : '$1 value'],
    [/([A-Za-z0-9_%]|」|》|\)|\]|})等(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1…' : '$1…'],
    [/(\d+(?:\.\d+)?)\s*(次|步|个|台|条|项|轮|篇|类|位|字|值)(?![\u3400-\u9fff])/g, (_, n, u) => {
      const pair = UNITS[u];
      if (!pair) return n;
      const word = pair[Number(n) === 1 ? 0 : 1];
      return word ? `${n} ${word}` : n;
    }],
  ];
  const cache = new Map();

  // Server errors wrapping ErrSharedScheduleReferences (internal/repo/shared_schedule_assets.go)
  // read "共享任务引用资产不可用：<detail>", and the detail carries asset ids and names. No
  // dictionary key can match such a message whole, and translating only the prefix leaves the
  // detail Chinese, so the whole message is translated here and the fragment passes never see it.
  // An asset reference is "type/id" or a bare type: no spaces, no full-width colon.
  const SHARED_REF = vi ? 'Tài sản dự án mà tác vụ chia sẻ tham chiếu không khả dụng: ' : 'A project asset referenced by the shared task is unavailable: ';
  const REF = '([^\\s：]+)';
  const shareCauses = [
    [/^共享 LOOP 只能使用已共享的沙箱$/, () => (vi ? 'LOOP được chia sẻ chỉ có thể dùng sandbox đã chia sẻ' : 'a shared LOOP can only use shared sandboxes')],
    [/^沙箱不属于当前项目且尚未共享$/, () => (vi ? 'sandbox của nó không thuộc dự án này và chưa được chia sẻ' : "its sandbox isn't in this project and isn't shared yet")],
    [/^角色 (".*") 不存在$/, (_, name) => (vi ? `vai trò ${name} không tồn tại` : `role ${name} doesn't exist`)],
    [/^角色 (".*") 不属于当前项目且尚未共享$/, (_, name) => (vi ? `vai trò ${name} không thuộc dự án này và chưa được chia sẻ` : `role ${name} isn't in this project and isn't shared yet`)],
  ];
  const shareCause = cause => {
    for (const [re, rep] of shareCauses) if (re.test(cause)) return cause.replace(re, rep);
    return HAN.test(cause) ? translate(cause) : cause;
  };
  // A slot in the chat sentences below holds either a placeholder the chat
  // writes itself or a name someone typed. Only the placeholders are product
  // copy; a name stays as typed even when it equals a dictionary key.
  const PLACEHOLDERS = new Set(['LoopForge 云端', '加载执行机器…', '执行机器加载失败', '由 Agent 选择', '任务运行环境']);
  const placeholder = name => PLACEHOLDERS.has(name) && Object.prototype.hasOwnProperty.call(dict, name) ? dict[name] : name;
  const nword = (n, one, many) => `${n} ${n === '1' ? one : many}`;
  const spoke = (n, partial) => (vi
    ? `${n} người đã phát biểu${partial ? ', một số người phát biểu trước đó không được ghi lại' : ''}`
    : `${nword(n, 'person', 'people')} spoke${partial ? ', some earlier speakers were not recorded' : ''}`);
  const W = (en, viText) => (vi ? viText : en);
  const CODEBUDDY_SITE_LABELS = { 国际站: 'International', 国内站: 'Mainland China', iOA: 'iOA' };
  const CODEBUDDY_SITE_LABELS_VI = { 国际站: 'Quốc tế', 国内站: 'Trung Quốc đại lục', iOA: 'iOA' };
  const wrapped = [
    // First, so a cause ending in 不存在 etc. is not taken for a reference by the rules below.
    [new RegExp(`共享任务引用资产不可用：共享 ${REF} 失败：(.+?)(?=\\s*$)`), (_, ref, cause) => `${SHARED_REF}${W('failed to share', 'chia sẻ thất bại')} ${ref}: ${shareCause(cause)}`],
    [new RegExp(`共享任务引用资产不可用：${REF} 不存在或尚未共享(?=\\s*$)`), (_, ref) => `${SHARED_REF}${W(`${ref} doesn't exist or isn't shared yet`, `${ref} không tồn tại hoặc chưa được chia sẻ`)}`],
    [new RegExp(`共享任务引用资产不可用：${REF} 不属于当前项目且尚未共享(?=\\s*$)`), (_, ref) => `${SHARED_REF}${W(`${ref} isn't in this project and isn't shared yet`, `${ref} không thuộc dự án này và chưa được chia sẻ`)}`],
    [new RegExp(`共享任务引用资产不可用：${REF} 不支持随 AI 定时任务共享(?=\\s*$)`), (_, ref) => `${SHARED_REF}${W(`${ref} can't be shared with an AI scheduled task`, `${ref} không thể chia sẻ cùng tác vụ định kỳ AI`)}`],
    [new RegExp(`共享任务引用资产不可用：${REF} 的归属已变更，请发布新版本(?=\\s*$)`), (_, ref) => `${SHARED_REF}${W(`the owner of ${ref} has changed. Publish a new version`, `chủ sở hữu của ${ref} đã thay đổi. Hãy phát hành phiên bản mới`)}`],
    [new RegExp(`共享任务引用资产不可用：${REF} 的权限或归属已变更(?=\\s*$)`), (_, ref) => `${SHARED_REF}${W(`the access or owner of ${ref} has changed`, `quyền truy cập hoặc chủ sở hữu của ${ref} đã thay đổi`)}`],
    [new RegExp(`共享任务引用资产不可用：${REF} 不存在(?=\\s*$)`), (_, ref) => `${SHARED_REF}${W(`${ref} doesn't exist`, `${ref} không tồn tại`)}`],
    [/共享任务引用资产不可用：最多引用 (\d+) 个资产(?=\s*$)/, (_, n) => `${SHARED_REF}${W(`a task can reference up to ${n} assets`, `một tác vụ chỉ có thể tham chiếu tối đa ${n} tài sản`)}`],
    [/共享任务引用资产不可用：直接引用列表与共享版本不一致(?=\s*$)/, () => `${SHARED_REF}${W("the referenced assets don't match the shared version", 'danh sách tài sản được tham chiếu không khớp với phiên bản đã chia sẻ')}`],
    [/CodeBuddy 企业服务拒绝了 API Key（HTTP (\d{3})）。请核对企业版本、服务地址、密钥和模型权限，再测试连接。(?=\s*$)/, (_, status) => W(`The CodeBuddy enterprise service rejected the API key (HTTP ${status}). Check the edition, service URL, API key, and model permissions, then test the connection again.`, `Dịch vụ CodeBuddy doanh nghiệp đã từ chối API Key (HTTP ${status}). Hãy kiểm tra phiên bản, địa chỉ dịch vụ, API Key và quyền model rồi kiểm tra kết nối lại.`)],
    [/自定义网关拒绝了 CodeBuddy API Key（HTTP (\d{3})）。请核对网关的 Base URL、密钥和模型权限，再测试连接。(?=\s*$)/, (_, status) => W(`The custom gateway rejected the CodeBuddy API key (HTTP ${status}). Check the gateway Base URL, API key, and model permissions, then test the connection again.`, `Gateway tùy chỉnh đã từ chối CodeBuddy API Key (HTTP ${status}). Hãy kiểm tra Base URL của gateway, API Key và quyền model rồi kiểm tra kết nối lại.`)],
    [/(国际站|国内站|iOA)拒绝平台共享 CodeBuddy API Key（HTTP (\d{3})）。请联系管理员检查签发站点与模型权限。(?=\s*$)/, (_, site, status) => W(`The ${CODEBUDDY_SITE_LABELS[site]} site rejected the shared CodeBuddy API key (HTTP ${status}). Ask a platform administrator to check the issuing site and model permissions.`, `Trang ${CODEBUDDY_SITE_LABELS_VI[site]} đã từ chối CodeBuddy API Key dùng chung (HTTP ${status}). Hãy nhờ quản trị viên nền tảng kiểm tra trang cấp Key và quyền model.`)],
    [/CodeBuddy API Key 在(国际站|国内站|iOA)(鉴权失败|拒绝访问，请同时确认 Key 的模型权限)（HTTP (\d{3})）。Key 只在签发站点有效。请在个人配置核对站点和密钥，再测试连接。(?=\s*$)/, (_, site, detail, status) => {
      const denied = detail.startsWith('拒绝访问');
      if (vi) {
        const result = denied ? 'từ chối truy cập' : 'không xác thực được API Key';
        const checks = denied ? 'trang cấp Key, API Key và quyền model' : 'trang cấp Key và API Key';
        return `Trang ${CODEBUDDY_SITE_LABELS_VI[site]} của CodeBuddy ${result} (HTTP ${status}). Key CodeBuddy chỉ dùng được trên trang đã cấp nó. Trong Cài đặt cá nhân, hãy kiểm tra ${checks} rồi kiểm tra kết nối lại.`;
      }
      const result = denied ? 'denied access' : 'could not authenticate the API key';
      const checks = denied ? 'issuing site, API key, and model permissions' : 'issuing site and API key';
      return `The CodeBuddy ${CODEBUDDY_SITE_LABELS[site]} site ${result} (HTTP ${status}). CodeBuddy keys only work on the site that issued them. In Personal settings, check the ${checks}, then test the connection again.`;
    }],
    [/执行机器需升级至 (\S+) 才能使用 CodeBuddy 企业域(?=\s*$)/, (_, version) => W(`Update Runner to ${version} or later to use CodeBuddy enterprise domains`, `Cần nâng cấp Runner lên ${version} trở lên để dùng tên miền doanh nghiệp CodeBuddy`)],
    // Chat home: the count or the name is filled in, so no dictionary key can match.
    [/^执行机器：(.+)$/, (_, name) => `${W('Runner', 'Runner')}: ${placeholder(name)}`],
    [/^运行环境：(.+)$/, (_, name) => `${W('Environment', 'Môi trường')}: ${placeholder(name)}`],
    [/^当前项目：(.+)，切换项目$/, (_, name) => W(`Current project: ${name}. Switch project`, `Dự án hiện tại: ${name}. Chuyển dự án`)],
    [/^当前项目：(.+)，点击切换项目$/, (_, name) => W(`Current project: ${name}. Click to switch`, `Dự án hiện tại: ${name}. Nhấp để chuyển`)],
    [/^查看改动，共 (\d+) 个文件$/, (_, n) => W(`View changes, ${nword(n, 'file', 'files')}`, `Xem thay đổi, ${n} tệp`)],
    [/^(\d+) 个新产物$/, (_, n) => W(nword(n, 'new artifact', 'new artifacts'), `${n} sản phẩm mới`)],
    [/^(\d+) 条未读$/, (_, n) => W(`${n} unread`, `${n} chưa đọc`)],
    [/^(\d+) 个运行中$/, (_, n) => W(`${n} running`, `${n} đang chạy`)],
    [/^(\d+) 个失败$/, (_, n) => W(`${n} failed`, `${n} thất bại`)],
    [/^(\d+) 个任务启用中$/, (_, n) => W(`${nword(n, 'task', 'tasks')} enabled`, `${n} tác vụ đang bật`)],
    [/^展开其余 (\d+) 条$/, (_, n) => W(`Show ${n} more`, `Hiện thêm ${n} mục`)],
    [/^(.+) 未安装在平台服务器上。请联系管理员安装。$/, (_, name) => W(`${name} is not installed on the platform server. Ask an administrator to install it.`, `${name} chưa được cài trên máy chủ nền tảng. Hãy liên hệ quản trị viên để cài đặt.`)],
    [/^(.+) 未安装在平台服务器上。$/, (_, name) => W(`${name} is not installed on the platform server.`, `${name} chưa được cài trên máy chủ nền tảng.`)],
    [/^本对话使用 (.+)，对话开始后不能切换 CLI；换 CLI 请新建对话$/, (_, name) => W(`This conversation uses ${name}. The CLI can't be changed after it starts; start a new conversation to switch.`, `Cuộc trò chuyện này dùng ${name}. Không thể đổi CLI sau khi bắt đầu; hãy tạo cuộc trò chuyện mới để đổi.`)],
    [/^定时任务 (.+) 的会话$/, (_, name) => W(`Conversations for scheduled task ${name}`, `Các cuộc trò chuyện của tác vụ định kỳ ${name}`)],
    [/^立即执行 (?!一次$)(.+)$/, (_, name) => W(`Run ${name} now`, `Chạy ${name} ngay`)],
    [/^打开 (.+) 设置$/, (_, name) => W(`Open settings for ${name}`, `Mở cài đặt ${name}`)],
    [/^(.+)的会话$/, (_, name) => W(`${name} conversations`, `Các cuộc trò chuyện của ${name}`)],
    [/^(.+)的搜索结果$/, (_, name) => W(`Search results in ${name}`, `Kết quả tìm kiếm trong ${name}`)],
    [/^移除引用 (.+)$/, (_, name) => W(`Remove reference ${name}`, `Gỡ tham chiếu ${name}`)],
    [/^已关联 · (.+)$/, (_, name) => W(`Linked · ${name}`, `Đã liên kết · ${name}`)],
    [/^(\d+) 人发过言(，部分历史发言人未记录)?：(.+)$/, (_, n, partial, names) => `${spoke(n, partial)}: ${names}`],
    [/^查看会话参与人，(\d+) 人发过言(，部分历史发言人未记录)?$/, (_, n, partial) => W(`View participants, ${spoke(n, partial)}`, `Xem người tham gia, ${spoke(n, partial)}`)],
    [/^(\d+) 人发过言(，部分历史发言人未记录)?$/, (_, n, partial) => spoke(n, partial)],
    [/^你不是「(.+)」的成员，不能在这个项目里对话。请项目 Owner 把你加入项目，或先用「个人对话」。$/, (_, name) => W(`You aren't a member of “${name}”, so you can't chat in this project. Ask the owner to add you, or start from a personal chat.`, `Bạn không phải thành viên của “${name}” nên không thể trò chuyện trong dự án này. Hãy nhờ Owner thêm bạn vào dự án, hoặc dùng “Trò chuyện cá nhân” trước.`)],
    [/^你不是「(.+)」的成员，只能查看这个会话。加入项目后可以继续聊。$/, (_, name) => W(`This conversation is read-only. Join “${name}” to reply.`, `Cuộc trò chuyện này chỉ xem được. Hãy tham gia “${name}” để trả lời.`)],
    [/^你不是「(.+)」的 Owner，不能为它绑定仓库。请新建自己的项目并绑定，或关闭「绑定仓库」继续体验。$/, (_, name) => W(`You aren't the owner of “${name}”, so you can't link a repository to it. Create your own project and link it, or turn off “Link repository” to continue.`, `Bạn không phải Owner của “${name}” nên không thể liên kết kho mã cho dự án này. Hãy tạo dự án của riêng bạn và liên kết, hoặc tắt “Liên kết kho mã” để tiếp tục.`)],
    [/^由 Runner 在所选机器上执行。会话已绑定到 (.+)。$/, (_, name) => W(`Runs on the selected machine via Runner. This conversation is bound to ${placeholder(name)}.`, `Chạy trên máy đã chọn thông qua Runner. Cuộc trò chuyện đã gắn với ${placeholder(name)}.`)],
    [/^由平台托管的执行环境运行。会话已绑定到 (.+)。$/, (_, name) => W(`Runs in the platform-hosted environment. This conversation is bound to ${placeholder(name)}.`, `Chạy trong môi trường do nền tảng lưu trữ. Cuộc trò chuyện đã gắn với ${placeholder(name)}.`)],
    [/^新建项目「(.+)」$/, (_, name) => W(`Create the project “${name}”`, `Tạo dự án “${name}”`)],
    [/^绑定 (.+)$/, (_, name) => W(`Link ${name}`, `Liên kết ${name}`)],
    [/^使用 "(.+)"$/, (_, value) => W(`Use "${value}"`, `Dùng "${value}"`)],
    [/^以本会话已发布的文件 (.+)（附件 ID (.+)）为准。$/, (_, file, id) => W(`Use the file published in this conversation, ${file} (attachment ID ${id}).`, `Dùng tệp đã phát hành trong cuộc trò chuyện này, ${file} (ID tệp đính kèm ${id}).`)],
    [/^请读取本会话当前工作区中我选定的文件，工作区相对路径为 (.+)。$/, (_, path) => W(`Read the file I selected in this conversation's workspace. Workspace path: ${path}.`, `Hãy đọc tệp tôi đã chọn trong không gian làm việc của cuộc trò chuyện này. Đường dẫn trong không gian làm việc: ${path}.`)],
    [/^使用已有项目「(.+)」$/, (_, name) => W(`Use the existing project “${name}”`, `Dùng dự án hiện có “${name}”`)],
    [/^移除 (.+)$/, (_, name) => W(`Remove ${name}`, `Gỡ ${name}`)],
    [/^查看图片 (.+)$/, (_, name) => W(`View image ${name}`, `Xem ảnh ${name}`)],
    [/^正在上传 (.+)$/, (_, name) => W(`Uploading ${name}`, `Đang tải lên ${name}`)],
    [/^环境已不可用 · (.+)$/, (_, name) => W(`Environment unavailable · ${name}`, `Môi trường không khả dụng · ${name}`)],
    [/^运行 (.+) 的「(.+)」节点失败了，帮我分析具体卡在哪里、原因是什么、需要谁做什么。$/, (_, run, node) => W(`Run ${run}, node “${node}”, failed. Help me see where it is stuck, why, and who needs to do what.`, `Lần chạy ${run}, nút “${node}” đã thất bại. Hãy giúp tôi phân tích đang kẹt ở đâu, vì sao và ai cần làm gì.`)],
    [/^运行 (.+) 的「(.+)」节点在等待人工确认，帮我分析具体卡在哪里、原因是什么、需要谁做什么。$/, (_, run, node) => W(`Run ${run}, node “${node}”, is waiting for approval. Help me see where it is stuck, why, and who needs to do what.`, `Lần chạy ${run}, nút “${node}” đang chờ phê duyệt. Hãy giúp tôi phân tích đang kẹt ở đâu, vì sao và ai cần làm gì.`)],
  ];
  // Text before the wrapped error (a caller's own prefix) still goes through the usual passes.
  function translateWrapped(text) {
    for (const [re, rep] of wrapped) {
      const m = re.exec(text);
      if (!m) continue;
      const head = translate(text.slice(0, m.index));
      return head + (head && !/\s$/.test(head) ? ' ' : '') + text.slice(m.index).replace(re, rep);
    }
    return null;
  }
  // Output of translateWrapped can still hold user names in Chinese. Writing it back to a text
  // node fires the observer again, and that second pass must not run the fragment rules over it.
  const wrappedDone = new Set();

  // Labels added for product chrome. A requirement or role titled the same way
  // stays as typed; product surfaces still go through translate().
  const productOnly = window.LF_I18N_PRODUCT_ONLY || {};
  function translateExact(text) {
    const trimmed = text && text.trim();
    if (trimmed && Object.prototype.hasOwnProperty.call(productOnly, trimmed)) return text;
    return trimmed && Object.prototype.hasOwnProperty.call(dict, trimmed) && dict[trimmed] && !HAN_CHARS.test(dict[trimmed])
      ? text.replace(trimmed, dict[trimmed]) : text;
  }

  function translate(text) {
    if (!text || !HAN.test(text) || wrappedDone.has(text)) return text;
    const hit = cache.get(text);
    if (hit !== undefined) return hit;
    // Drop leading fullwidth/ASCII ? so confirm/impact fragments still hit printf keys.
    const cleaned = text.replace(/^[？?]+/, '');
    const trimmed = cleaned.trim();
    const whole = Object.prototype.hasOwnProperty.call(dict, trimmed) ? null : translateWrapped(text);
    if (whole !== null) {
      if (cache.size > 20000) { cache.clear(); wrappedDone.clear(); }
      cache.set(text, whole);
      if (HAN.test(whole)) wrappedDone.add(whole);
      return whole;
    }
    let out;
    // Exact key and printf templates first (original CJK punctuation), then
    // fragments/patterns. Punctuation normalization is fallback only.
    if (Object.prototype.hasOwnProperty.call(dict, trimmed) && dict[trimmed] && !HAN_CHARS.test(dict[trimmed])) {
      out = cleaned.replace(trimmed, dict[trimmed]);
    } else {
      out = cleaned;
      for (const [re, r] of countedNouns) out = out.replace(re, r);
      out = applyPrintf(out);
    }
    if (HAN.test(out)) {
      out = applyFragments(out);
      for (const [re, rep] of patterns) out = out.replace(re, rep);
    }
    // Normalize leftover CJK punctuation only after dict/printf/fragments — never
    // before lookup (PR #8 regression: 、（： rewritten before …（当前：%s） matched).
    if (out !== text && /[\u3001\uff0c\u3002\uff1a\uff1b\uff01\uff1f\uff08\uff09\u300c\u300d\u300e\u300f]/.test(out)) {
      for (const [re, rep] of punct) out = out.replace(re, rep);
      out = out.replace(/:\s*:/g, ':').replace(/ {2,}/g, ' ').replace(/ ([,.:;!?)])/g, '$1').replace(/\( /g, '(');
      if (/^\s/.test(text) === false) out = out.replace(/^\s+/, '');
      if (/\s$/.test(text) === false) out = out.replace(/\s+$/, '');
    } else if (out !== text) {
      out = out.replace(/ {2,}/g, ' ');
      if (/^\s/.test(text) === false) out = out.replace(/^\s+/, '');
      if (/\s$/.test(text) === false) out = out.replace(/\s+$/, '');
    }
    if (cache.size > 20000) cache.clear();
    cache.set(text, out);
    return out;
  }
  window.lfTranslate = translate;
  window.lfTranslateExact = translateExact;

  function skippedHard(el) {
    return !el || (SKIP.has(el.tagName) && el.tagName !== 'PRE' && el.tagName !== 'CODE' && el.tagName !== 'TEXTAREA');
  }
  // closest() stops at the shadow boundary; climb through hosts so skip rules
  // still apply when UI chrome lives inside an open shadow root.
  function closestAcrossShadow(el, selector) {
    let node = el;
    while (node) {
      if (node.nodeType === 1 && node.matches && node.matches(selector)) return node;
      if (node.nodeType === 1 && node.closest) {
        const hit = node.closest(selector);
        if (hit) return hit;
      }
      const root = node.getRootNode && node.getRootNode();
      if (root && root.nodeType === 11 && root.host) {
        node = root.host;
        continue;
      }
      break;
    }
    return null;
  }
  function inPreOrCode(el) {
    if (!el) return false;
    if (el.tagName === 'PRE' || el.tagName === 'CODE') return true;
    return !!closestAcrossShadow(el, 'pre, code');
  }
  function translateText(node) {
    const parent = node.parentElement;
    if (!parent) return;
    // Editors / logs / contenteditable: leave text alone.
    if (closestAcrossShadow(parent, '[data-i18n-skip],.monaco-editor,.xterm,.log-line,.run-log,[contenteditable="true"]')) return;
    // PRE/CODE and markdown-body: whole-string hits only (UI chrome like 生成中… /
    // revision hint / hidden preview aria is handled via attrs). Avoid fragment
    // rewrites inside code or user markdown.
    if (inPreOrCode(parent) || closestAcrossShadow(parent, '.markdown-body')) {
      const next = translateExact(node.nodeValue);
      if (next !== node.nodeValue) node.nodeValue = next;
      return;
    }
    if (skippedHard(parent)) return;
    const text = node.nodeValue;
    const inline = lang === 'vi' ? window.LF_I18N_INLINE_VI : window.LF_I18N_INLINE_EN;
    const next = closestAcrossShadow(parent, DATA_SEL) ? translateExact(text)
      : inline && Object.hasOwn(inline, text) ? inline[text] : translate(text);
    if (next !== node.nodeValue) node.nodeValue = next;
  }
  function translateAttrs(el) {
    if (!el || closestAcrossShadow(el, SKIP_ATTR_SEL)) return;
    for (const name of ATTRS) {
      if (el.getAttribute && skipAttr(el, name)) continue;
      const value = el.getAttribute && el.getAttribute(name);
      if (value && HAN.test(value)) {
        const buildTitle = name === 'title' && el.classList.contains('loopforge-build');
        const next = buildTitle ? value.replace(/^镜像版本 /, 'Build commit ')
          : dataAttr(el, name) ? translateExact(value) : translate(value);
        if (next !== value) el.setAttribute(name, next);
      }
    }
    if (el.tagName === 'INPUT' && /^(button|submit|reset)$/i.test(el.type) && HAN.test(el.value)) el.value = translate(el.value);
  }
  // CSS overlays in chat-codex.css read content:attr(data-title). Stamp Chinese
  // source titles so ATTRS / translateAttrs can localize them (hosts may be
  // legacy or injected without setting data-title themselves).
  function stampCssOverlayTitle(el) {
    if (!el || el.nodeType !== 1 || !el.classList) return;
    if (el.classList.contains('collab-image-thumb') && !el.getAttribute('data-title')) {
      el.setAttribute('data-title', '图片无法加载');
    }
    if (el.classList.contains('ai-compose-box') && !el.getAttribute('data-title')) {
      el.setAttribute('data-title', '松开即可上传图片或文件');
    }
  }
  function stampCssOverlayTitles(root) {
    if (!root) return;
    stampCssOverlayTitle(root);
    if (!root.querySelectorAll) return;
    root.querySelectorAll('.collab-image-thumb:not([data-title]), .ai-compose-box:not([data-title])').forEach(stampCssOverlayTitle);
  }
  function walk(node) {
    if (!node) return;
    if (node.nodeType === 3) return translateText(node);
    // ShadowRoot / DocumentFragment (nodeType 11): TreeWalker needs an Element
    // root, so walk each child. lfI18nObserve relies on this for closed roots
    // and already-populated open roots.
    if (node.nodeType === 11) {
      stampCssOverlayTitles(node);
      for (const child of Array.from(node.childNodes || [])) walk(child);
      return;
    }
    if (node.nodeType !== 1) return;
    stampCssOverlayTitles(node);
    translateAttrs(node);
    if (closestAcrossShadow(node, '[data-i18n-skip],.monaco-editor,.xterm,.log-line,.run-log,[contenteditable="true"]')) return;
    if (SKIP.has(node.tagName) && node.tagName !== 'PRE' && node.tagName !== 'CODE') return;
    // Open shadow roots are invisible to TreeWalker; walk them explicitly.
    if (node.shadowRoot) walkShadowRoot(node.shadowRoot);
    const tw = doc.createTreeWalker(node, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT, {
      acceptNode: n => {
        if (n.nodeType !== 1) return NodeFilter.FILTER_ACCEPT;
        if (closestAcrossShadow(n, '[data-i18n-skip],.monaco-editor,.xterm,.log-line,.run-log,[contenteditable="true"]')) {
          return NodeFilter.FILTER_REJECT;
        }
        if (SKIP.has(n.tagName) && n.tagName !== 'PRE' && n.tagName !== 'CODE') {
          if (n.tagName === 'TEXTAREA') translateAttrs(n);
          return NodeFilter.FILTER_REJECT;
        }
        if (n.shadowRoot) walkShadowRoot(n.shadowRoot);
        translateAttrs(n);
        return NodeFilter.FILTER_ACCEPT;
      },
    });
    let n;
    while ((n = tw.nextNode())) {
      if (n.nodeType === 3) translateText(n);
      else translateAttrs(n);
    }
  }
  const OBSERVE_OPTS = {subtree: true, childList: true, characterData: true, attributes: true, attributeFilter: ATTRS};
  const observedRoots = new WeakSet();
  function walkShadowRoot(root) {
    if (!root || observedRoots.has(root)) {
      if (root) walk(root);
      return;
    }
    observedRoots.add(root);
    walk(root);
    observer.observe(root, OBSERVE_OPTS);
  }
  /** Explicit opt-in for hosts that attach closed roots or mount late. */
  window.lfI18nObserve = root => {
    if (!root) return;
    if (root.nodeType === 11) walkShadowRoot(root);
    else walk(root);
  };
  // Upstream name for the same hook (chatbot prompt editor shadow roots).
  window.lfTranslateRoot = window.lfI18nObserve;
  function translateTitle() {
    const next = translate(doc.title);
    if (next !== doc.title) doc.title = next;
  }

  const observer = new MutationObserver(records => {
    for (const r of records) {
      if (r.type === 'childList') {
        r.addedNodes.forEach(node => {
          walk(node);
          if (node.nodeType === 1) {
            if (node.tagName === 'IFRAME') bindFrame(node);
            else if (node.querySelectorAll) node.querySelectorAll('iframe').forEach(bindFrame);
          }
        });
      } else if (r.type === 'characterData') translateText(r.target);
      else if (r.type === 'attributes') translateAttrs(r.target);
    }
  });
  function bindFrame(iframe) {
    if (!iframe || iframe.tagName !== 'IFRAME' || iframe.dataset.lfI18nBound === '1') return;
    const run = () => {
      try {
        const doc = iframe.contentDocument;
        if (!doc || !doc.defaultView) return;
        // Chatbot and other same-origin frames that already load /i18n.js
        // keep their own observer. Still walk once in case their boot lagged.
        if (doc.body) walk(doc.body);
        if (doc.title && HAN.test(doc.title)) doc.title = translate(doc.title);
        if (!doc.defaultView.lfTranslate && doc.body) {
          observer.observe(doc.body, OBSERVE_OPTS);
        }
        iframe.dataset.lfI18nBound = '1';
      } catch (_) { /* cross-origin preview frames stay untouched */ }
    };
    iframe.addEventListener('load', run);
    try {
      const doc = iframe.contentDocument;
      if (doc && (doc.readyState === 'complete' || doc.body)) run();
    } catch (_) { /* ignore */ }
  }
  function collectShadowRoots(root, out = []) {
    if (!root || !root.querySelectorAll) return out;
    const nodes = root.querySelectorAll ? root.querySelectorAll('*') : [];
    for (const el of nodes) {
      if (el.shadowRoot) {
        out.push(el.shadowRoot);
        collectShadowRoots(el.shadowRoot, out);
      }
    }
    return out;
  }
  // Install before any component mounts (i18n.js loads first via boot).
  // Only open roots are reachable; closed roots need lfI18nObserve.
  const nativeAttachShadow = Element.prototype.attachShadow;
  Element.prototype.attachShadow = function attachShadowPatched(init) {
    const shadow = nativeAttachShadow.call(this, init);
    if (init && init.mode === 'open') {
      try { walkShadowRoot(shadow); } catch (_) { /* observer may not exist yet during early boot */ }
    }
    return shadow;
  };
  function start() {
    walk(doc.body);
    for (const root of collectShadowRoots(doc)) walkShadowRoot(root);
    translateTitle();
    observer.observe(doc.body, OBSERVE_OPTS);
    doc.querySelectorAll('iframe').forEach(bindFrame);
    const title = doc.querySelector('title');
    if (title) new MutationObserver(translateTitle).observe(title, {childList: true, characterData: true, subtree: true});
  }
  if (doc.body) start();
  else doc.addEventListener('DOMContentLoaded', start, {once: true});

  const nativeConfirm = window.confirm.bind(window);
  const nativeAlert = window.alert.bind(window);
  const nativePrompt = window.prompt.bind(window);
  window.confirm = message => nativeConfirm(translate(String(message ?? '')));
  window.alert = message => nativeAlert(translate(String(message ?? '')));
  window.prompt = (message, value) => nativePrompt(translate(String(message ?? '')), value);
})();
