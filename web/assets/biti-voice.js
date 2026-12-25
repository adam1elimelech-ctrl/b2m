/* ביטי's voice: plays a recorded clip (Google Cloud TTS, made in the admin) instead of the video's sound.
   BitiVoice.play('intro' | 'guest' | 'free' | 'guest_limit' | 'free_limit') picks the next clip of that kind,
   so each time she introduces herself differently. Hebrew only; in another language the video sound stays. */
(function(){
  let list = null, loading = null, cur = null, onChange = null;
  const lang = () => { try { return window.B2ME_LANG || localStorage.getItem('b2me_lang') || 'he'; } catch(e){ return 'he'; } };
  function load(){
    if(list) return Promise.resolve(list);
    if(!loading) loading = fetch('/api/biti/voice').then(r => r.ok ? r.json() : {clips:{}}).then(d => (list = d.clips || {})).catch(() => (list = {}));
    return loading;
  }
  function next(kind){
    const arr = (list && list[kind]) || [];
    if(!arr.length) return null;
    let i = 0;
    try { i = (+(localStorage.getItem('b2me_bv_' + kind) || 0)) % arr.length; localStorage.setItem('b2me_bv_' + kind, String(i + 1)); }
    catch(e){ i = Math.floor(Math.random() * arr.length); }
    return arr[i];
  }
  function set(on){ document.documentElement.classList.toggle('biti-talking', on); if(onChange) onChange(on); }
  function stop(){ if(cur){ cur.pause(); cur = null; } set(false); }
  async function play(kind){
    if(lang() !== 'he') return false;
    await load();
    const src = next(kind);
    if(!src) return false;
    stop();
    const a = new Audio(src);
    cur = a;
    a.addEventListener('ended', () => { if(cur === a){ cur = null; set(false); } });
    a.addEventListener('error', () => { if(cur === a){ cur = null; set(false); } });
    try { await a.play(); set(true); return true; } catch(e){ if(cur === a) cur = null; set(false); return false; }
  }
  window.BitiVoice = {
    load, play, stop,
    ready: () => load().then(l => lang() === 'he' && Object.keys(l).length > 0),
    playing: () => !!cur,
    onChange: fn => { onChange = fn; }
  };
})();
