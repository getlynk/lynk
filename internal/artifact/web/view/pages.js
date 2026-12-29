// Pages and slides: where one is, arrow keys, and the way to a change that someone chose.
(() => {
  const main = document.querySelector('main'), all = [...document.querySelectorAll('section')], calm = matchMedia('(prefers-reduced-motion: reduce)');
  const slides = main.className === 'slides', where = document.createElement('div');
  where.className = 'where'; where.setAttribute('aria-hidden', 'true'); document.body.append(where);
  const now = () => { const middle = innerHeight / 2; let best = 0; all.forEach((s, i) => { if (s.getBoundingClientRect().top <= middle) best = i }); return best };
  // Safari fetches a picture only when it is on the screen. So the pages next to it are fetched ahead.
  const soon = new IntersectionObserver(seen => { for (const x of seen) if (x.isIntersecting) { const i = x.target.querySelector('img'); if (i) i.loading = 'eager'; soon.unobserve(x.target) } }, {root: document, rootMargin: '250% 0px'});
  for (const s of all) soon.observe(s);
  let hide = 0, first = true;
  addEventListener('scroll', () => {
    if (all.length < 2) return; if (first) { first = false; if (scrollY < 4) return }
    where.textContent = `${now() + 1} of ${all.length}`; where.classList.add('on'); clearTimeout(hide); hide = setTimeout(() => where.classList.remove('on'), 900);
  }, {passive: true});
  const go = to => all[Math.max(0, Math.min(all.length - 1, to))].scrollIntoView({block: slides ? 'center' : 'start', behavior: calm.matches ? 'auto' : 'smooth'});
  let aim = -1, settled = 0;
  function key(k) {
    const by = {ArrowRight: 1, PageDown: 1, ArrowLeft: -1, PageUp: -1, ...(slides && {ArrowDown: 1, ArrowUp: -1, ' ': 1})}[k]; if (!by && k !== 'Home' && k !== 'End') return false;
    const from = aim >= 0 ? aim : now(); aim = k === 'Home' ? 0 : k === 'End' ? all.length - 1 : Math.max(0, Math.min(all.length - 1, from + by)); go(aim);
    clearTimeout(settled); settled = setTimeout(() => { aim = -1 }, 700); return true;
  }
  addEventListener('keydown', e => { if (!e.metaKey && !e.ctrlKey && !e.altKey && !e.shiftKey && key(e.key)) e.preventDefault() });
  addEventListener('message', e => { if (e.source === parent && typeof e.data?.lynkKey === 'string') key(e.data.lynkKey) });  // pressed in LYNK, around this
  function mark() {
    document.querySelectorAll('.at').forEach(x => x.classList.remove('at')); const m = /^#(lynk-\d+|p\d+)$/.test(location.hash) && document.getElementById(location.hash.slice(1)); if (!m) return;
    if (m.tagName !== 'SECTION') m.classList.add('at'); m.scrollIntoView({block: m.tagName === 'rect' ? 'center' : 'start'});
  }
  addEventListener('hashchange', mark); mark();
})();
