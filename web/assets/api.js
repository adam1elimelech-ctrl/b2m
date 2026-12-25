// B2ME shared helpers for every page.
window.B2ME = (() => {
  const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  const fmt = n => Math.round(Number(n) || 0).toLocaleString('he-IL');
  const money = n => '₪' + (Number(n) || 0).toLocaleString('he-IL', {maximumFractionDigits: 2});
  const date = d => d ? new Date(d).toLocaleString('he-IL', {dateStyle: 'short', timeStyle: 'short'}) : '';

  async function api(path, opts = {}) {
    const init = {method: opts.method || 'GET', credentials: 'same-origin', headers: {'X-B2ME': '1'}};
    if (opts.body !== undefined) {
      init.headers['Content-Type'] = 'application/json';
      init.body = JSON.stringify(opts.body);
    }
    let res;
    try { res = await fetch(path, init); } catch (e) { throw new Error('אין חיבור לשרת. בדוק את האינטרנט ונסה שוב'); }
    const data = await res.json().catch(() => ({}));
    if (!res.ok) { const e = new Error(data.error || ('שגיאה ' + res.status)); e.status = res.status; e.data = data; throw e; }
    return data;
  }
  const get = p => api(p);
  const post = (p, body = {}) => api(p, {method: 'POST', body});
  const patch = (p, body = {}) => api(p, {method: 'PATCH', body});
  const put = (p, body) => api(p, {method: 'PUT', body});
  const del = p => api(p, {method: 'DELETE'});

  let toastT;
  function toast(msg) {
    const el = document.getElementById('toast');
    if (!el) return;
    el.innerHTML = '<div>' + esc(msg) + '</div>';
    clearTimeout(toastT);
    toastT = setTimeout(() => el.innerHTML = '', 3200);
  }

  // Funnel session id: random, kept in this browser only, never linked to a person until they sign up.
  let sid = '';
  try { sid = localStorage.getItem('b2me_sid') || ''; } catch (e) {}
  if (!sid) { sid = (crypto.randomUUID ? crypto.randomUUID() : String(Math.random()).slice(2) + Date.now()); try { localStorage.setItem('b2me_sid', sid); } catch (e) {} }
  const seen = new Set();
  function track(step, meta) {
    if (seen.has(step)) return;
    seen.add(step);
    post('/api/events', {session: sid, step, meta: meta || {}}).catch(() => {});
  }

  return {esc, fmt, money, date, api, get, post, patch, put, del, toast, track};
})();
