// Draws the sheets of a workbook, or one plain table. Only what is on the screen exists: a table may have half a million rows.
(() => {
  const read = id => { const e = document.getElementById(id); if (!e) return null; const x = JSON.parse(e.textContent); e.remove(); return x };
  const D = read('data'), M = read('marks') || {cells: {}, rows: {}, gone: {}}, plainOnes = D.sheets.every(s => s.data);
  const el = (tag, cls, more) => Object.assign(document.createElement(tag), {className: cls || '', ...more});
  const esc = s => String(s).replace(/[&<>"]/g, c => ({'&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;'}[c]));
  const css = document.createElement('style'); css.textContent = (D.styles || []).map((s, i) => `.s${i}{${s}}`).join('\n'); document.head.append(css);
  document.body.innerHTML = '<div id="all"><div id="co"></div><div id="to"></div><div id="le"></div><div id="bo"></div></div><footer hidden><div class="tabs" role="tablist"></div><div class="says" role="status"></div></footer>';
  const $ = s => document.querySelector(s), all = $('#all'), foot = $('footer'), tabs = $('.tabs'), says = $('.says'), L = {co: $('#co'), to: $('#to'), le: $('#le'), bo: $('#bo')};
  const name = n => { let s = ''; for (n++; n > 0; n = Math.floor((n - 1) / 26)) s = String.fromCharCode(65 + (n - 1) % 26) + s; return s };
  const sans = getComputedStyle(document.documentElement).getPropertyValue('--sans');
  const measure = document.createElement('canvas').getContext('2d'), widths = new Map, fonts = new Map;
  const wide = (text, font) => { const k = font + '\0' + text; let w = widths.get(k); if (w === undefined) { measure.font = font; w = measure.measureText(text).width; if (widths.size > 20000) widths.clear(); widths.set(k, w) } return w };
  const fontOf = i => { if (!fonts.has(i)) { const s = D.styles?.[i] || '', size = /font-size:([\d.]+)px/.exec(s); fonts.set(i, `${/font-weight:700/.test(s) ? 700 : 400} ${size ? size[1] : 14.67}px ${/--serif/.test(s) ? 'Cambria,Caladea,serif' : /--mono/.test(s) ? 'monospace' : 'Calibri,Sheet,Carlito,sans-serif'}`) } return fonts.get(i) };
  const numeric = t => !/^\d{1,2}\.\d{1,2}\.\d{2,4}$/.test(t) && /^[-+(]?[$€£]?\s?[-+]?\d[\d.,\u00a0' ]*(e[-+]?\d+)?\s?[%€$£)]?$/i.test(t);
  const amount = t => { const x = String(t).replace(/[^\d.,eE+-]/g, ''); return (/^\(.*\)$/.test(t) ? -1 : 1) * parseFloat(/,\d{1,2}$/.test(x) && !/\.\d/.test(x.replace(/.*,/, '')) ? x.replace(/\./g, '').replace(',', '.') : x.replace(/,/g, '')) };

  // One sheet, ready to be drawn: X and Y are where each column and row begins.
  let S = null, sel = null, hits = null;
  const ready = new Map;
  function prepare(i) {
    if (ready.has(i)) return ready.get(i);
    const g = D.sheets[i], s = {i, g, plain: !!g.data, merges: g.merges || [], shapes: g.shapes || [], order: null, sorted: null, x: 0, y: 0};
    if (s.plain) {
      const rows = g.data, n = rows.reduce((m, r, k) => k < 2000 ? Math.max(m, r.length) : m, 0), first = rows[0] || [];
      s.head = rows.length > 1 && first.filter(Boolean).length > 0 && !first.some(numeric) ? 1 : 0;
      s.right = Array.from({length: n}, (_, c) => { let yes = 0, no = 0; for (let r = s.head; r < rows.length && r < 300; r++) { const t = rows[r][c]; if (t) numeric(t) ? yes++ : no++ } return yes > no * 9 && yes > 0 });
      s.cols = s.right.map((_, c) => { let w = 0; for (let r = 0; r < rows.length && r < 200; r++) { const t = rows[r][c]; if (t) w = Math.max(w, wide(t.slice(0, 60), `${r < s.head ? 600 : 400} 13.5px ${sans}`)) } return Math.round(Math.min(380, Math.max(56, w + 36))) });
      s.count = rows.length; s.high = 32; s.heights = {}; s.freeze = [s.head, 0]; s.lines = false;
    } else {
      s.cols = g.cols; s.count = g.rows.reduce((m, r) => Math.max(m, r[0] + 1), 0); s.high = g.height; s.heights = g.heights || {}; s.freeze = g.freeze; s.lines = g.grid;
      s.rows = new Map(g.rows);
    }
    for (const [r, c, h, w] of s.merges) { s.count = Math.max(s.count, r + h); while (s.cols.length < c + w) s.cols.push(64) }
    ready.set(i, s); return s;
  }
  const at = (list, v) => { let a = 0, b = list.length - 1; while (a < b) { const m = (a + b + 1) >> 1; if (list[m] <= v) a = m; else b = m - 1 } return a };
  /** Sizes, with empty rows and columns up to the edge of the window. */
  function measureAll() {
    const s = S, W = innerWidth, H = innerHeight; s.hy = s.plain ? 0 : 22; s.hx = Math.max(30, 14 + 7.2 * String(s.count).length);
    const right = Math.max(W - s.hx, ...s.shapes.map(p => p[0] + p[2] + 24)), foot_ = Math.max(H - s.hy, ...s.shapes.map(p => p[1] + p[3] + 24));
    s.X = [0]; for (let c = 0; c < s.cols.length || !s.plain && s.X[c] < right; c++) s.X.push(s.X[c] + (s.cols[c] ?? 64));
    let n = s.count; s.Y = new Float64Array(n + (s.plain ? 1 : Math.ceil(foot_ / s.high) + 2)); let r = 0;
    for (; r < n || !s.plain && s.Y[r] < foot_; r++) s.Y[r + 1] = s.Y[r] + (s.heights[r] ?? s.high);
    s.Y = s.Y.subarray(0, r + 1); s.nr = r; s.nc = s.X.length - 1;
    s.fr = Math.min(s.freeze[0], s.nr); s.fc = Math.min(s.freeze[1], s.nc);
    if (s.X[s.fc] + s.hx > W * .55) s.fc = 0; if (s.Y[s.fr] + s.hy > H * .6) s.fr = 0;
    s.x0 = s.X[s.fc] + s.hx; s.y0 = s.Y[s.fr] + s.hy; s.w = s.X[s.nc] + s.hx; s.h = s.Y[s.nr] + s.hy;
    all.style.cssText = `width:${s.w}px;height:${s.h + pad()}px;grid-template:${s.y0}px 1fr / ${s.x0}px 1fr`; document.body.className = s.plain ? 'plain' : '';
    for (const k of ['co', 'le']) L[k].classList.toggle('froze', s.fc > 0); for (const k of ['co', 'to']) L[k].classList.toggle('froze-r', s.fr > 0);
    s.drawn = '';
  }
  const pad = () => foot.hidden ? 0 : foot.offsetHeight;
  const line = r => { const s = S; if (s.plain) { const d = s.g.data[s.order && r >= s.head ? s.order[r - s.head] : r] || []; return d.map((t, c) => [c, t, -1]).filter(c => c[1] !== '') } return s.rows.get(r) || [] };
  const cell = (r, c) => line(r).find(x => x[0] === c);
  const merged = (r, c) => S.merges.find(m => r >= m[0] && r < m[0] + m[2] && c >= m[1] && c < m[1] + m[3]);

  function one(r, x, cells, k, ox, oy, m) {
    const s = S, [c, text, style, more] = x, h = m ? m[2] : 1, w = m ? m[3] : 1, X = s.X[c], W = s.X[Math.min(s.nc, c + w)] - X, H = s.Y[Math.min(s.nr, r + h)] - s.Y[r]; if (!W || !H) return '';
    const change = marked.get(r + ',' + c); let cls = `c s${style}`, css = `left:${X - ox}px;top:${s.Y[r] - oy}px;width:${W}px;height:${H}px`, inner = esc(text), span = '';
    if (s.plain) {
      cls = 'c' + (s.right[c] ? ' right' : '') + (r < s.head ? ' head' : '');
      if (r < s.head && s.sorted?.[0] === c) inner = `${inner}</span><em>${s.sorted[1] > 0 ? '↑' : '↓'}</em><span hidden>`;
    } else {
      const look = D.styles[style] || '', right = /text-align:right/.test(look), wraps = /--w:pre-wrap/.test(look) || text.includes('\n');
      if (more?.c) css += `;background:${more.c}`; if (more?.a) cls += ' note';
      if (text && !wraps) {
        const need = wide(text, fontOf(style)) + 7 + (more?.s ? 18 : 0);
        if (need > W && right && more && 'n' in more) { const f = (W - 6) / (need - 6); if (f > .72) span = `font-size:${f}em`; else inner = '#'.repeat(Math.max(1, Math.floor((W - 6) / 8))) }
        else if (need > W && !right && !/text-align:center/.test(look) && !m) { const next = cells.slice(k + 1).find(n => n[1] !== ''), end = next ? s.X[Math.min(next[0], s.nc)] : s.X[s.nc]; if (end - X > W) { cls += ' over'; span = `max-width:${end - X - 4}px` } }
      }
      if (more?.b) inner = `<i class="bar" style="width:calc(${more.b[0]}% - 4px);background:${more.b[1]}"></i><span>${inner}</span>`; else if (more?.s) inner = `<i class="ic" style="color:${more.s[1]}">${esc(more.s[0])}</i><span>${inner}</span>`; else inner = `<span${span ? ` style="${span}"` : ''}>${inner}</span>`;
    }
    if (s.plain) inner = `<span>${inner}</span>`;
    if (change) cls += ' ins';
    return `<div class="${cls}" style="${css}" data-r="${r}" data-c="${c}"${change || s.plain && text.length > 40 ? ` title="${change ? 'Was ' + esc(change[3]) : esc(text.slice(0, 600))}"` : ''}>${inner}</div>`;
  }
  /** One of the four parts: rows a to b and columns c to d, from ox and oy on. */
  function part(box, a, b, c, d, ox, oy, header, gutter) {
    const s = S, out = [];
    const px = v => `${v}px`, left = s.X[c] - ox, top = s.Y[a] - oy, w = s.X[d] - s.X[c], h = s.Y[b] - s.Y[a];
    if (s.lines) for (let k = c; k < d; k++) if (s.X[k + 1] > s.X[k]) out.push(`<i class="v" style="left:${px(s.X[k + 1] - ox - 1)};top:${px(top)};width:1px;height:${px(h)}"></i>`);
    if (s.lines || s.plain) for (let r = a; r < b; r++) out.push(`<i class="w" style="left:${px(left)};top:${px(s.Y[r + 1] - oy - 1)};width:${px(w)};height:1px"></i>`);
    for (let r = a; r < b; r++) {
      const cells = line(r), from = cells.findIndex(x => x[0] >= c), n = from < 0 ? cells.length : from;
      for (let k = Math.max(0, n - 1); k < cells.length && cells[k][0] < d; k++) { if (s.merges.length && merged(r, cells[k][0])) continue; out.push(one(r, cells[k], cells, k, ox, oy)) }
    }
    for (const m of s.merges) if (m[0] < b && m[0] + m[2] > a && m[1] < d && m[1] + m[3] > c) { const x = cell(m[0], m[1]); if (x) out.push(one(m[0], x, [], 0, ox, oy, m)) }
    for (const [r, n] of M.rows?.[s.i] || []) if (r >= a && r < b) out.push(`<div class="row ins" style="left:${px(left)};top:${px(s.Y[r] - oy)};width:${px(w)};height:${px(s.Y[r + 1] - s.Y[r])}"></div>`);
    for (const [r, n, t] of M.gone?.[s.i] || []) if (r >= a && r <= b) out.push(`<div class="gone" title="Gone: ${esc(t)}" style="left:${px(left)};top:${px(s.Y[Math.min(r, s.nr)] - oy - 1)};width:${px(w)}"></div>`);
    if (hits) for (const [r, k] of hits.list) if (r >= a && r < b && k >= c && k < d) out.push(`<div class="hit" style="left:${px(s.X[k] - ox)};top:${px(s.Y[r] - oy)};width:${px(s.X[k + 1] - s.X[k])};height:${px(s.Y[r + 1] - s.Y[r])}"></div>`);
    for (const p of s.shapes) if (p[0] < s.X[d] && p[0] + p[2] > s.X[c] && p[1] < s.Y[b] && p[1] + p[3] > s.Y[a]) out.push(`<img src="?as=part&amp;part=${esc(p[4])}" alt="A chart or picture on this sheet" style="left:${px(p[0] - ox)};top:${px(p[1] - oy)};width:${px(p[2])};height:${px(p[3])};max-width:none">`);
    if (sel) { const [r1, c1, r2, c2] = area(); if (r1 < b && r2 >= a && c1 < d && c2 >= c) out.push(`<div class="sel ${r1 !== r2 || c1 !== c2 ? 'wide' : ''}" style="left:${px(s.X[c1] - ox - 1)};top:${px(s.Y[r1] - oy - 1)};width:${px(s.X[c2 + 1] - s.X[c1] + 1)};height:${px(s.Y[r2 + 1] - s.Y[r1] + 1)}"></div>`) }
    const on = (v, i) => sel && v >= area()[i] && v <= area()[i + 2] ? ' on' : '';
    if (header) for (let k = c; k < d; k++) if (s.X[k + 1] > s.X[k]) out.push(`<div class="h${on(k, 1)}" style="left:${px(s.X[k] - ox)};top:0;width:${px(s.X[k + 1] - s.X[k])};height:${s.hy}px">${name(k)}</div>`);
    if (gutter) for (let r = a; r < b; r++) if (s.Y[r + 1] > s.Y[r]) out.push(`<div class="h${on(r, 0)}" style="left:0;top:${px(s.Y[r] - oy)};width:${s.hx}px;height:${px(s.Y[r + 1] - s.Y[r])}">${s.plain ? r < s.head ? '' : r + 1 - s.head : r + 1}</div>`);
    box.innerHTML = out.join('');
  }
  let marked = new Map, asked = 0;
  function draw() {
    asked = 0; const s = S, x = Math.max(0, scrollX), y = Math.max(0, scrollY), more = 6;
    const r0 = Math.max(s.fr, at(s.Y, y + s.Y[s.fr]) - more), r1 = Math.min(s.nr, at(s.Y, y + innerHeight - s.hy) + more), c0 = Math.max(s.fc, at(s.X, x + s.X[s.fc]) - 2), c1 = Math.min(s.nc, at(s.X, x + innerWidth - s.hx) + 3);
    const key = [r0, r1, c0, c1].join(); if (s.drawn === key) return; s.drawn = key;
    part(L.co, 0, s.fr, 0, s.fc, -s.hx, -s.hy, !s.plain, true); part(L.to, 0, s.fr, c0, c1, s.X[s.fc], -s.hy, !s.plain, false);
    part(L.le, r0, r1, 0, s.fc, -s.hx, s.Y[s.fr], false, true); part(L.bo, r0, r1, c0, c1, s.X[s.fc], s.Y[s.fr], false, false);
    if (s.fr === 0 && s.plain) L.to.innerHTML = '';
  }
  const again = () => { S.drawn = ''; draw() };
  addEventListener('scroll', () => { asked = asked || requestAnimationFrame(draw) }, {passive: true});
  let was = innerWidth; addEventListener('resize', () => { measureAll(); draw(); was = innerWidth });

  function open(i) {
    if (S) { S.x = scrollX; S.y = scrollY } S = prepare(i); sel = null; hits = null; marked = new Map((M.cells?.[i] || []).map(m => [m[0] + ',' + m[1], m]));
    for (const b of tabs.children) b.setAttribute('aria-selected', +b.dataset.i === i); tabs.querySelector('[aria-selected=true]')?.scrollIntoView({block: 'nearest', inline: 'nearest'});
    tell(); measureAll(); scrollTo(S.x, S.y); again();
  }
  const visible = D.sheets.map((s, i) => i).filter(i => !D.sheets[i].hidden);
  if (visible.length > 1) for (const i of visible) { const b = el('button', '', {textContent: D.sheets[i].name}); b.dataset.i = i; b.setAttribute('role', 'tab'); if (D.sheets[i].tab) b.style.setProperty('--tab', D.sheets[i].tab); tabs.append(b) }
  tabs.addEventListener('click', e => { const b = e.target.closest('button'); if (b) open(+b.dataset.i) });

  /* what is chosen, and what there is to say about it */
  const area = () => { let r1 = Math.min(sel[0], sel[2]), r2 = Math.max(sel[0], sel[2]), c1 = Math.min(sel[1], sel[3]), c2 = Math.max(sel[1], sel[3]); if (r1 === r2 && c1 === c2) { const m = merged(r1, c1); if (m) return [m[0], m[1], m[0] + m[2] - 1, m[1] + m[3] - 1] } return [r1, c1, r2, c2] };
  function tell() {
    let html = ''; const s = S, g = s.g;
    if (sel) {
      const [r1, c1, r2, c2] = area(), single = sel[0] === sel[2] && sel[1] === sel[3], x = cell(r1, c1), more = x?.[3] || {}, m = marked.get(r1 + ',' + c1);
      if (single) {
        const place = s.plain ? r1 < s.head ? '' : s.head ? s.g.data[0][c1] || name(c1) : name(c1) + (r1 + 1) : name(c1) + (r1 + 1), text = x?.[1] || '';
        const link = more.l || (/^https?:\/\/\S+$/.test(text) ? text : '');
        const bits = [more.f ? `<code>${esc(more.f)}</code>` : link ? `<a href="${esc(link)}" target="_blank" rel="noopener">${esc(link)}</a>` : esc(text), more.a && `<span>${esc(more.a)}</span>`, m && `was <del>${esc(m[3])}</del>`].filter(Boolean);
        html = `<b>${esc(place)}</b>${bits.join('  ·  ')}`;
      } else {
        let n = 0, sum = 0, numbers = 0; for (let r = r1; r <= Math.min(r2, s.count); r++) for (const [c, t, , e] of line(r)) if (c >= c1 && c <= c2 && t !== '') { n++; const v = s.plain ? numeric(t) ? amount(t) : NaN : typeof e?.n === 'number' ? e.n : NaN; if (!isNaN(v)) { numbers++; sum += v } }
        html = `<b>${n} cells</b>${numbers > 1 ? `Sum ${(+sum.toPrecision(12)).toLocaleString('en')}  ·  Average ${(+(sum / numbers).toPrecision(6)).toLocaleString('en')}` : ''}`;
      }
    } else if (s.plain && (g.all === false || visible.length === 1 && s.count - s.head > 20)) html = g.all === false ? `The first ${s.count.toLocaleString('en')} rows. Download it to see the rest.` : `${(s.count - s.head).toLocaleString('en')} rows`;
    else if (!s.plain && g.count < g.total) html = `The first ${g.count.toLocaleString('en')} of ${g.total.toLocaleString('en')} rows. Download it to see the rest.`;
    says.innerHTML = html; const hide = visible.length < 2 && !html && !hits; if (hide !== foot.hidden) { foot.hidden = hide; if (S.X) all.style.height = S.h + pad() + 'px' }
  }
  function choose(r, c, more) {
    const s = S; r = Math.max(0, Math.min(s.nr - 1, r)); c = Math.max(0, Math.min(s.nc - 1, c)); sel = more && sel ? [sel[0], sel[1], r, c] : [r, c, r, c]; tell(); inSight(r, c); again();
  }
  function inSight(r, c, middle) {
    const s = S; let x = scrollX, y = scrollY; const foot_ = innerHeight - pad();
    if (r >= s.fr) { const a = s.Y[r] - s.Y[s.fr], b = s.Y[r + 1] - s.Y[s.fr], high = foot_ - s.y0; if (middle) y = a - high / 2 + (b - a) / 2; else if (a < y) y = a; else if (b > y + high) y = b - high }
    if (c >= s.fc) { const a = s.X[c] - s.X[s.fc], b = s.X[c + 1] - s.X[s.fc], w = innerWidth - s.x0; if (a < x) x = a; else if (b > x + w) x = Math.min(a, b - w) }
    scrollTo(x, y);
  }
  function place(e) {
    const s = S, b = document.documentElement.getBoundingClientRect(), x = e.clientX, y = e.clientY; if (y > innerHeight - pad() || x < s.hx || y < s.hy) return null;
    return [at(s.Y, y < s.y0 ? y - s.hy : y - b.top - s.hy), at(s.X, x < s.x0 ? x - s.hx : x - b.left - s.hx)];
  }
  let drag = false, touched = null;
  all.addEventListener('pointerdown', e => {
    if (e.button) return; const p = place(e); if (!p) return; touched = e.pointerType !== 'mouse' ? [e.clientX, e.clientY] : null; if (touched) return;
    if (S.plain && p[0] < S.head) return; e.preventDefault(); focus(); drag = true; choose(...p, e.shiftKey);
  });
  addEventListener('pointermove', e => { if (!drag) return; const p = place(e); if (p && (p[0] !== sel[2] || p[1] !== sel[3])) { sel = [sel[0], sel[1], Math.min(p[0], S.nr - 1), Math.min(p[1], S.nc - 1)]; tell(); again() } });
  for (const k of ['pointerup', 'pointercancel']) addEventListener(k, () => { drag = false });
  all.addEventListener('click', e => {
    const p = place(e); if (!p) return; if (S.plain && p[0] < S.head) return sort(p[1]);
    if (touched) sel && sel[0] === p[0] && sel[1] === p[1] ? (sel = null, tell(), again()) : choose(...p);
  });
  /** By one column: up, down, and as it was. */
  function sort(c) {
    const s = S, way = s.sorted?.[0] === c ? s.sorted[1] === 1 ? -1 : 0 : 1; s.sorted = way ? [c, way] : null; s.order = null; sel = null; hits = null;
    if (way) {
      const d = s.g.data, n = d.length - s.head, keys = new Array(n), compare = new Intl.Collator('en', {numeric: true, sensitivity: 'base'}).compare, right = s.right[c];
      for (let i = 0; i < n; i++) { const t = d[i + s.head][c] ?? ''; keys[i] = right ? numeric(t) ? amount(t) : NaN : t }
      const empty = right ? isNaN : t => t === ''; s.order = Array.from({length: n}, (_, i) => i).sort((a, b) => { const x = keys[a], y = keys[b], ex = empty(x), ey = empty(y); return ex || ey ? ex - ey : way * (right ? x - y : compare(x, y)) || a - b }).map(i => i + s.head);
    }
    tell(); again(); scrollTo(scrollX, 0);
  }
  addEventListener('keydown', e => {
    if ((e.metaKey || e.ctrlKey) && e.key === 'f') { e.preventDefault(); return find() } if (e.target.tagName === 'INPUT' || e.metaKey || e.ctrlKey || e.altKey) return;
    if (e.key === 'Escape' && sel) { e.preventDefault(); sel = null; tell(); again(); return }
    const by = {ArrowUp: [-1, 0], ArrowDown: [1, 0], ArrowLeft: [0, -1], ArrowRight: [0, 1], Enter: [1, 0], Tab: [0, 1]}[e.key]; if (!by || !sel) return;
    e.preventDefault(); const [r, c] = e.shiftKey ? [sel[2], sel[3]] : area(), m = !e.shiftKey && merged(r, c); choose(r + (by[0] > 0 && m ? m[2] : by[0]), c + (by[1] > 0 && m ? m[3] : by[1]), e.shiftKey);
  });
  addEventListener('copy', e => {
    if (!sel || String(getSelection())) return; const [r1, c1, r2, c2] = area(), out = [];
    for (let r = r1; r <= Math.min(r2, S.count); r++) { const l = new Map(line(r).map(x => [x[0], x[1]])), row = []; for (let c = c1; c <= Math.min(c2, S.cols.length); c++) { const t = l.get(c) || ''; row.push(/[\t\n"]/.test(t) ? `"${t.replace(/"/g, '""')}"` : t) } out.push(row.join('\t')) }
    e.clipboardData.setData('text/plain', out.join('\n')); e.preventDefault();
  });
  /* The browser's own search doesn't know what isn't on the screen. */
  function find() {
    if (hits) return foot.querySelector('input').focus(); hits = {list: [], at: -1}; const box = el('input', '', {type: 'search', placeholder: 'Find in this sheet', ariaLabel: 'Find in this sheet'}), count = el('span', 'count'); foot.hidden = false; foot.append(box, count); says.hidden = true; box.focus();
    const end = () => { hits = null; box.remove(); count.remove(); says.hidden = false; tell(); again() };
    const next = by => { const n = hits.list.length; if (!n) return; hits.at = (hits.at + by + n) % n; count.textContent = `${hits.at + 1} of ${n}`; const [r, c] = hits.list[hits.at]; sel = [r, c, r, c]; inSight(r, c, true); again() };
    box.addEventListener('input', () => { const t = box.value.trim().toLowerCase(); hits.list = []; hits.at = -1; if (t) for (let r = 0; r < S.count && hits.list.length < 5000; r++) for (const x of line(r)) if (x[1].toLowerCase().includes(t)) hits.list.push([r, x[0]]); count.textContent = t ? 'Nothing' : ''; if (hits.list.length) next(1); else { sel = null; again() } });
    box.addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); next(e.shiftKey ? -1 : 1) } else if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); end() } });
  }
  /** To a change that someone chose around this, or to the first sheet. */
  function toMark() {
    const n = +(/^#lynk-(\d+)$/.exec(location.hash) || [])[1]; if (!n) return false;
    for (const [i, list] of Object.entries(M.cells || {})) for (const [r, c, k] of list) if (k === n) { if (!S || S.i !== +i) open(+i); sel = [r, c, r, c]; tell(); inSight(r, c, true); again(); return true }
    for (const list of [M.rows, M.gone]) for (const [i, all_] of Object.entries(list || {})) for (const [r, k] of all_) if (k === n) { if (!S || S.i !== +i) open(+i); inSight(Math.min(r, S.nr - 1), S.fc, true); again(); return true }
    return false;
  }
  addEventListener('hashchange', toMark);
  open(visible[0] ?? 0); toMark();
  if (!plainOnes) document.fonts.load('14px Sheet').then(() => Promise.all([document.fonts.load('700 14px Sheet')])).then(() => { widths.clear(); again() }, () => {});
})();
