// Draws the Mermaid diagrams in a page. What they say was written by others: "strict" lets nothing in them act.
(() => {
  const dark = !document.documentElement.hasAttribute('data-light') && matchMedia('(prefers-color-scheme: dark)').matches;
  const list = [...document.querySelectorAll('pre.mermaid')].slice(0, 60);
  mermaid.initialize({startOnLoad: false, securityLevel: 'strict', theme: dark ? 'dark' : 'neutral', fontFamily: 'ui-sans-serif, system-ui, sans-serif', suppressErrorRendering: true, maxTextSize: 100000});
  (async () => { for (const [i, p] of list.entries()) {
    const mark = p.querySelector('[id^=lynk-]'); p.querySelectorAll('del.lynk').forEach(d => d.remove());  // of two versions, the newer one is drawn
    try { const {svg} = await mermaid.render('drawing-' + i, p.textContent); if (mark) p.id = mark.id; p.innerHTML = svg; p.dataset.processed = 'true' } catch { p.title = 'This diagram has a mistake in it, so here is how it is written.' }
  } })();
})();
