// B2ME languages: Hebrew (source), Arabic, English, Russian, Amharic.
// The pages are written in Hebrew; for other languages every Hebrew text on screen is swapped for its
// professional translation from /assets/i18n/<lang>.json. Content written by people (laws, comments) stays as written.
(() => {
  const LANGS = {he: ['עברית', 'rtl'], ar: ['العربية', 'rtl'], en: ['English', 'ltr'], ru: ['Русский', 'ltr'], am: ['አማርኛ', 'ltr']};
  const html = document.documentElement;
  let lang = '';
  try {
    const q = new URLSearchParams(location.search).get('lang');
    if (q && LANGS[q]) localStorage.setItem('b2me_lang', q);
    lang = localStorage.getItem('b2me_lang') || '';
  } catch (e) {}
  if (!LANGS[lang]) {
    const nav = (navigator.languages || [navigator.language || 'he']).map(l => String(l).slice(0, 2).toLowerCase());
    lang = nav.find(l => l === 'ar' || l === 'ru' || l === 'am') || 'he';
  }
  window.B2ME_LANG = lang;
  window.B2ME_SET_LANG = l => { if (!LANGS[l]) return; try { localStorage.setItem('b2me_lang', l); } catch (e) {} location.reload(); };
  window.B2ME_LANGS = LANGS;
  html.lang = lang; html.dir = LANGS[lang][1];
  html.classList.add('lang-' + lang);

  // language button, under the accessibility button
  function picker() {
    const ui = document.createElement('div');
    ui.className = 'lang-ui notranslate'; ui.setAttribute('translate', 'no');
    ui.innerHTML = `<button type="button" class="lang-fab" aria-haspopup="listbox" aria-expanded="false" aria-label="שפה · Language · اللغة · Язык · ቋንቋ"><svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3a14 14 0 0 1 0 18M12 3a14 14 0 0 0 0 18"/></svg><b>${lang.toUpperCase()}</b></button>
      <ul class="lang-list" role="listbox" aria-label="Language" hidden>${Object.entries(LANGS).map(([k, [n]]) => `<li role="option" aria-selected="${k === lang}"><button type="button" data-l="${k}" lang="${k}" dir="${LANGS[k][1]}">${n}</button></li>`).join('')}</ul>`;
    const fab = ui.querySelector('.lang-fab'), list = ui.querySelector('.lang-list');
    const open = v => { list.hidden = !v; fab.setAttribute('aria-expanded', String(v)); if (v) { const b = list.querySelector('[aria-selected=true] button') || list.querySelector('button'); b && b.focus(); } };
    ui.addEventListener('click', e => { const b = e.target.closest('button'); if (!b) return; if (b === fab) return open(list.hidden); if (b.dataset.l) window.B2ME_SET_LANG(b.dataset.l); });
    document.addEventListener('keydown', e => { if (e.key === 'Escape' && !list.hidden) { open(false); fab.focus(); } });
    document.addEventListener('click', e => { if (!list.hidden && !ui.contains(e.target)) open(false); });
    document.body.appendChild(ui);
  }
  const whenBody = fn => document.body ? fn() : document.addEventListener('DOMContentLoaded', fn);
  whenBody(picker);
  if (lang === 'he') return;

  html.classList.add('i18n-wait');
  const done = () => html.classList.remove('i18n-wait');
  setTimeout(done, 2500);
  const HEB = /[\u0590-\u05FF]/;
  let EX = {}, PATS = [], PRE = {};
  const SKIP = new Set(['SCRIPT', 'STYLE', 'TEXTAREA', 'CODE', 'PRE', 'NOSCRIPT']);
  function tr(s, depth) {
    if (!s || !HEB.test(s)) return null;
    const n = s.replace(/\s+/g, ' ').trim();
    if (EX[n] !== undefined) return EX[n];
    if ((depth || 0) > 3) return null;
    for (const [re, tpl] of PATS) {
      const m = n.match(re);
      if (m) return tpl.replace(/\{(\d+)\}/g, (_, i) => { const g = m[+i + 1] || ''; const t = tr(g, (depth || 0) + 1); return t == null ? g : t; });
    }
    const p = n.match(/^([\s·•\-–—✓"'«»(.,]*)(.*?)([\s.:!?,،"'»)]*)$/u);
    if (p && (p[1] || p[3]) && p[2] && p[2] !== n) { const t = EX[p[2]] !== undefined ? EX[p[2]] : tr(p[2], (depth || 0) + 1); if (t != null) return p[1] + t + p[3]; }
    const em = n.match(/^((?:\p{Extended_Pictographic}|\uFE0F|\u200D)+\s*)(.+)$/u);
    if (em) { const t = tr(em[2], (depth || 0) + 1); if (t != null) return em[1] + t; }
    const pf = n.match(/^([בלמ])([\u0590-\u05FF].+)$/u);
    if (pf && PRE[pf[1]] && EX[pf[2]] !== undefined) return PRE[pf[1]].replace('{0}', EX[pf[2]]);
    const co = n.match(/^([^:]{2,40}:)\s+(.+)$/u);
    if (co && EX[co[1]] !== undefined) { const t = tr(co[2], (depth || 0) + 1); return EX[co[1]] + ' ' + (t == null ? co[2] : t); }
    for (const sep of [' · ', ' | ', ' / ', ', ']) {
      if (n.includes(sep)) {
        let changed = false;
        const out = n.split(sep).map(x => { const t = tr(x, (depth || 0) + 1); if (t != null) { changed = true; return t; } return x; });
        if (changed) return out.join(sep);
      }
    }
    return null;
  }
  function skip(el) {
    for (let e = el; e && e !== document.body; e = e.parentElement) {
      if (SKIP.has(e.tagName) || e.isContentEditable || e.getAttribute && (e.getAttribute('translate') === 'no' || e.classList.contains('notranslate'))) return true;
    }
    return false;
  }
  function doText(node) {
    const v = node.nodeValue;
    if (!v || !HEB.test(v) || skip(node.parentElement)) return;
    const t = tr(v);
    if (t == null) return;
    const lead = v.match(/^\s*/)[0], trail = v.match(/\s*$/)[0];
    node.nodeValue = lead + t + trail;
  }
  const ATTRS = ['placeholder', 'aria-label', 'title', 'alt', 'aria-roledescription'];
  function doAttrs(el) {
    if (skip(el)) return;
    for (const a of ATTRS) {
      const v = el.getAttribute(a);
      if (v && HEB.test(v)) { const t = tr(v); if (t != null) el.setAttribute(a, t); }
    }
  }
  function walk(root) {
    if (root.nodeType === 3) return doText(root);
    if (root.nodeType !== 1) return;
    doAttrs(root);
    const w = document.createTreeWalker(root, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT);
    let n;
    while ((n = w.nextNode())) { if (n.nodeType === 3) doText(n); else doAttrs(n); }
  }
  if (location.pathname === '/privacy') whenBody(() => {
    const note = {ar: 'النص الملزم لهذه السياسة متاح حاليًا بالعبرية. الترجمة قيد الإعداد. لأي سؤال: adam@adam1.co.il', en: 'The binding version of this policy is currently in Hebrew. A translation is on the way. Questions: adam@adam1.co.il', ru: 'Обязательная версия этой политики пока доступна на иврите. Перевод готовится. Вопросы: adam@adam1.co.il', am: 'የዚህ ፖሊሲ አስገዳጅ ቅጂ በአሁኑ ጊዜ በዕብራይስጥ ነው። ትርጉሙ በዝግጅት ላይ ነው። ጥያቄዎች፦ adam@adam1.co.il'}[lang];
    const m = document.querySelector('main'); if (!m || !note) return;
    const p = document.createElement('p'); p.className = 'draft notranslate'; p.setAttribute('translate', 'no'); p.textContent = note; m.insertBefore(p, m.children[1] || null);
  });
  fetch('/assets/i18n/' + lang + '.json').then(r => r.json()).then(d => {
    EX = d.exact || {};
    PATS = (d.patterns || []).map(([re, t]) => [new RegExp(re, 'u'), t]);
    PRE = d.prefix || {};
    if (document.title && HEB.test(document.title)) { const t = tr(document.title); if (t) document.title = t; }
    whenBody(() => {
      walk(document.body);
      done();
      new MutationObserver(ms => {
        for (const m of ms) {
          if (m.type === 'characterData') doText(m.target);
          else if (m.type === 'attributes') doAttrs(m.target);
          else m.addedNodes.forEach(walk);
        }
      }).observe(document.body, {subtree: true, childList: true, characterData: true, attributes: true, attributeFilter: ATTRS});
    });
  }).catch(done);
  // native dialogs (prompt/confirm) get their text translated too
  const wrap = name => { const orig = window[name]; if (!orig) return; window[name] = (msg, ...rest) => orig.call(window, tr(String(msg ?? '')) ?? msg, ...rest); };
  wrap('prompt'); wrap('confirm'); wrap('alert');
})();
