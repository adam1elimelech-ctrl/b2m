// B2ME accessibility menu (Israeli Standard 5568 / WCAG 2.1 AA helpers). Choices are kept in this browser only.
(() => {
  const KEY = 'b2me_a11y';
  const html = document.documentElement;
  let st = {};
  try { st = JSON.parse(localStorage.getItem(KEY) || '{}') || {}; } catch (e) { st = {}; }
  const OPTS = [
    ['contrast', 'ניגודיות גבוהה', '<path d="M12 3a9 9 0 1 0 0 18z" fill="currentColor"/><circle cx="12" cy="12" r="9"/>'],
    ['links', 'הדגשת קישורים וכפתורים', '<path d="M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1"/>'],
    ['font', 'גופן קריא', '<path d="M5 19 11 5h2l6 14M8 13h8"/>'],
    ['spacing', 'ריווח טקסט', '<path d="M4 6h16M4 12h16M4 18h10"/>'],
    ['still', 'עצירת אנימציות וסרטונים', '<rect x="7" y="5" width="3.5" height="14" rx="1"/><rect x="13.5" y="5" width="3.5" height="14" rx="1"/>'],
    ['focus', 'סמן מקלדת בולט', '<rect x="4" y="4" width="16" height="16" rx="3"/><rect x="8" y="8" width="8" height="8" rx="1" fill="currentColor"/>'],
    ['cursor', 'סמן עכבר גדול', '<path d="M6 3l12 9-5.5 1.5L16 20l-2.5 1-3.5-6.5L6 18z"/>']
  ];
  const SIZES = [1, 1.15, 1.3, 1.5];
  function apply() {
    OPTS.forEach(([k]) => html.classList.toggle('a11y-' + k, !!st[k]));
    const z = SIZES[st.size || 0] || 1;
    html.classList.toggle('a11y-zoom', z !== 1);
    html.style.setProperty('--a11y-zoom', z);
    if (st.still) document.querySelectorAll('video').forEach(v => { try { v.pause(); } catch (e) {} });
  }
  function save() { try { localStorage.setItem(KEY, JSON.stringify(st)); } catch (e) {} apply(); paint(); }
  apply();
  new MutationObserver(() => { if (st.still) document.querySelectorAll('video:not([data-a11y])').forEach(v => { v.dataset.a11y = '1'; v.autoplay = false; try { v.pause(); } catch (e) {} }); })
    .observe(document.documentElement, {childList: true, subtree: true});

  const ui = document.createElement('div');
  ui.className = 'a11y-ui';
  ui.innerHTML = `<button type="button" class="a11y-fab" aria-haspopup="dialog" aria-expanded="false" aria-controls="a11y-panel" title="תפריט נגישות">
    <svg width="26" height="26" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true"><circle cx="12" cy="4.5" r="1.8" fill="currentColor"/><path d="M5 8.5l7 1.5 7-1.5M12 10v4.5l-3 6M12 14.5l3 6"/></svg><span class="a11y-sr">תפריט נגישות</span></button>
    <div class="a11y-panel" id="a11y-panel" role="dialog" aria-modal="false" aria-labelledby="a11y-h" hidden>
      <div class="a11y-hd"><h2 id="a11y-h">נגישות</h2><button type="button" class="a11y-x" aria-label="סגירת תפריט הנגישות">×</button></div>
      <div class="a11y-size" role="group" aria-labelledby="a11y-sz"><span id="a11y-sz">גודל טקסט</span><div><button type="button" data-z="-1" aria-label="הקטנת טקסט">א-</button><output aria-live="polite"></output><button type="button" data-z="1" aria-label="הגדלת טקסט">א+</button></div></div>
      <div class="a11y-grid"></div>
      <button type="button" class="a11y-reset">איפוס הגדרות</button>
      <a class="a11y-stmt" href="/accessibility">הצהרת נגישות</a>
    </div>`;
  const fab = ui.querySelector('.a11y-fab'), panel = ui.querySelector('.a11y-panel'), grid = ui.querySelector('.a11y-grid');
  function paint() {
    grid.innerHTML = OPTS.map(([k, l, ic]) => `<button type="button" class="a11y-opt${st[k] ? ' on' : ''}" data-k="${k}" aria-pressed="${!!st[k]}"><svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${ic}</svg><span>${l}</span></button>`).join('');
    ui.querySelector('output').textContent = Math.round((SIZES[st.size || 0] || 1) * 100) + '%';
  }
  function open(v) {
    panel.hidden = !v; fab.setAttribute('aria-expanded', String(v));
    if (v) { const f = panel.querySelector('button'); if (f) f.focus(); } else fab.focus();
  }
  ui.addEventListener('click', e => {
    const b = e.target.closest('button'); if (!b) return;
    if (b === fab) return open(panel.hidden);
    if (b.classList.contains('a11y-x')) return open(false);
    if (b.dataset.k) { st[b.dataset.k] = !st[b.dataset.k]; return save(); }
    if (b.dataset.z) { st.size = Math.max(0, Math.min(SIZES.length - 1, (st.size || 0) + +b.dataset.z)); return save(); }
    if (b.classList.contains('a11y-reset')) { st = {}; save(); document.querySelectorAll('video[data-a11y]').forEach(v => { delete v.dataset.a11y; v.play && v.play().catch(() => {}); }); }
  });
  document.addEventListener('keydown', e => { if (e.key === 'Escape' && !panel.hidden) { e.stopPropagation(); open(false); } }, true);
  document.addEventListener('click', e => { if (!panel.hidden && !ui.contains(e.target)) open(false); });
  paint();
  window.B2ME_A11Y = { get: () => ({...st}), set: (k, v) => { st[k] = v; save(); } };
  const mount = () => document.body.appendChild(ui);
  if (document.body) mount(); else document.addEventListener('DOMContentLoaded', mount);
})();
