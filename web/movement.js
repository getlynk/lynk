import { $, $$, app, box, main, reducedMotion } from './dom.js';
import { isArtifact, saveSetting, thing, ui } from './data.js';
import { pagePicture, pictureUrl } from './parts.js';

const css = k => getComputedStyle(document.documentElement).getPropertyValue(k).trim();
export const CURVE = css('--e');
const MOVE = parseFloat(css('--move')) * 1e3;
export const FADE = parseFloat(css('--fade')) * 1e3;
export const flights = new Map();
let turning = null;
let pendingDraw = null;
export const moving = () => flights.size || turning;

const finishMovement = () => {
  if (pendingDraw && !moving()) {
    const render = pendingDraw;
    pendingDraw = null;
    render();
  }
};
// What moves with the scrolling never finishes.
export const afterAnimations = (el, subtree = true) =>
  Promise.allSettled(
    el.getAnimations({ subtree }).flatMap(animation => (animation.timeline === document.timeline ? animation.finished : []))
  );
export const hide = (els, visibility = 'hidden') => els.forEach(x => x && (x.style.visibility = visibility));

/** How a picture is shown: where, the proportions of one that is cut to fit, and its looks. */
export const shape = el => {
  const image = el.matches('.pg,.th') && $('img', el);
  const {
    borderTopLeftRadius: top,
    borderBottomLeftRadius: low,
    boxShadow,
    color,
    strokeWidth,
  } = getComputedStyle(el);
  return {
    rect: el.getBoundingClientRect(),
    ratio: (image && image.naturalWidth / image.naturalHeight) || 0,
    styles: {
      borderRadius: `${top} ${top} ${low} ${low}`,
      boxShadow: boxShadow === 'none' ? '' : boxShadow,
      color,
      strokeWidth,
    },
  };
};

const ghost = inner => {
  const el = document.createElement('div');
  el.className = 'ghost';
  el.innerHTML = inner;
  return { el, attempt: 0 };
};

// Use layout transitions for the picture and sidebar so they stay in sync.
function place(flight, { rect, ratio, styles }, x = 0, y = 0) {
  const width = Math.max(rect.width, rect.height * ratio);

  const px = values => {
    const pixels = {};
    for (const name in values) pixels[name] = values[name] + 'px';
    return pixels;
  };
  flight.el.classList.toggle('small', ratio > 0);
  Object.assign(
    flight.el.style,
    px({ left: rect.x - x, top: rect.y - y, width: rect.width, height: rect.height }),
    styles
  );
  for (const i of flight.el.children) Object.assign(i.style, px({ left: (rect.width - width) / 2, width: width }));
}

// Only sites that cannot be embedded keep their picture after the card lands.
export const needsStill = id => {
  const item = thing(id);
  return !isArtifact(id) && (item.health === 'FAILING' || item.frame !== '');
};
export const viewerContent = () => $('.view .body .layer') || $('.view .body');
export const picturesOf = id => $$(`[data-open="${CSS.escape(id)}"] :is(.pg,.th:not(.ico))`, box);

/** The picture of a thing on the page, if it is in sight, and rather in `it` than elsewhere. */
export const visiblePicture = (id, it) => {
  const items = picturesOf(id).filter(x => {
    const r = x.getBoundingClientRect();
    return r.bottom > 0 && r.top < innerHeight;
  });
  return items.find(x => it?.contains(x)) || items[0];
};

// Redirect an active flight from its current position, including when Escape reverses it.
export function fly(id, start, to, then) {
  let flight = flights.get(id);
  if (!flight) {
    flight = ghost(
      `${needsStill(id) ? `<img src="${pagePicture(id)}" alt="">` : ''}
        <img class="p" src="${pictureUrl(id, '.p')}" alt="">`
    );
    flight.landed = new Promise(r => (flight.land = r));
    place(flight, start);
    if (!start.ratio && !needsStill(id)) flight.el.style.opacity = 0;
    document.body.append(flight.el);
    flight.el.offsetWidth;
    flights.set(id, flight);
  }
  flight.to = to;
  flight.then = then;
  retarget(flight, id);
}

export function retarget(flight, id) {
  const target = flight.to();
  const attempt = ++flight.attempt;
  flight.el.style.opacity = target ? '' : 0;
  if (target) place(flight, shape(target));
  afterAnimations(flight.el).then(() => {
    if (attempt !== flight.attempt) return;
    flights.delete(id);
    flight.land();
    hide([...picturesOf(id), ...(ui.open === id ? $$('.view .body img') : [])], '');
    requestAnimationFrame(() => requestAnimationFrame(() => flight.el.remove()));
    target && flight.then?.();
    finishMovement();
  }); // it goes two frames later, when what it stood for is painted
}

export const preloadPicture = id => {
  if (!thing(id).picture || !needsStill(id)) return Promise.resolve();
  const i = new Image();
  i.src = pagePicture(id);
  return Promise.race([i.decode().catch(() => {}), new Promise(r => setTimeout(r, 400))]);
};

export function drawWhenStill(render) {
  if (moving()) pendingDraw = render;
  else render();
}

/** The page goes where it is, and the sidebar grows back over it. What was behind has kept its place. */
export function leave() {
  const view = $('.view:not(.off)');
  box.inert = false;
  if (!view) return;
  view.inert = true;
  view.style.left = view.offsetLeft + 'px';
  view.classList.add('off');
  if (app.classList.contains('auto')) app.classList.remove('slim', 'auto');
  if (reducedMotion.matches) return view.remove();
  afterAnimations(view, false).then(() => view.classList.contains('off') && view.remove());
}

// Switching layouts moves each visible picture and title while the rest crossfades.
const lists = () => $$('[data-k^="as-"]', box);
const previewOf = it => $('.pg,.th:not(.ico)', it) || $('.none svg,.ico svg', it);
const titleOf = it => $('.cap b,.go b', it);

export function switchLayout(layout, draw) {
  if (ui.view[ui.at] === layout) return;
  ui.view[ui.at] = layout;
  saveSetting('view', ui.view);
  const page = box.firstElementChild;
  const was = lists();
  const previous = turning;
  if (reducedMotion.matches || !was.length) {
    finishLayout();
    return draw();
  }
  // Read the old layout before moving any elements, including a transition still in progress.
  const viewport = main.getBoundingClientRect();
  const scrollBefore = main.scrollTop;
  const seen = (rect, more = 0) => rect.bottom > viewport.top - more && rect.top < viewport.bottom + more;
  const old = new Map();
  const stay = new Map();
  const level = list => +getComputedStyle(list).opacity;
  for (const el of page.children)
    if (!was.includes(el)) {
      stay.set(el, el.getBoundingClientRect().top);
      el.getAnimations().forEach(entry => entry.cancel());
    }
  const left = was.map(list => {
    const items = [...list.children].filter(item => {
      const bounds = item.getBoundingClientRect();
      const visible = seen(bounds);
      if (seen(bounds, viewport.height))
        old.set(item.dataset.k, {
          visible,
          preview: shape(previewOf(item)),
          title: titleOf(item).getBoundingClientRect(),
        });
      return visible;
    });
    const rect = list.getBoundingClientRect();
    return {
      list,
      items,
      rect,
      y: items[0]?.getBoundingClientRect().top - viewport.top + scrollBefore,
      opacity: level(list),
    };
  });
  const back = previous ? level(previous.gone) : 0;
  const layer = previous?.layer || document.createElement('div');
  const ghosts = previous?.ghosts || new Map();
  const gone = document.createElement('div');
  const generation = (previous?.generation || 0) + 1;
  previous?.gone.remove();
  for (const entry of left) {
    entry.list.remove();
    if (!entry.items.length) continue;
    const list = entry.list.cloneNode(false);
    list.classList.add('was');
    list.style.cssText = `left:${entry.rect.x - viewport.x}px;top:${entry.y}px;width:${entry.rect.width}px`;
    list.append(...entry.items);
    for (const item of entry.items) hide([previewOf(item), titleOf(item)]);
    gone.append(list);
  }
  draw();
  main.scrollTop = scrollBefore;
  // Measure the new layout before starting the transitions in the same frame.
  const scrollAfter = main.scrollTop;
  const now = lists();
  const moves = [];
  for (const list of now)
    for (const item of list.children) {
      const key = item.dataset.k;
      const rect = item.getBoundingClientRect();
      const original = old.get(key);
      const ghostItem = ghosts.get(key);
      if (!ghostItem && !original?.visible && !seen(rect)) continue;
      moves.push({
        item,
        key,
        original,
        ghost: ghostItem,
        preview: previewOf(item),
        to: shape(previewOf(item)),
        title: titleOf(item),
        titleRect: titleOf(item).getBoundingClientRect(),
        index: moves.length,
      });
    }
  for (const [el, top] of stay)
    if (el.isConnected) {
      const d = top - el.getBoundingClientRect().top;
      if (d)
        el.animate(
          [
            {
              transform: `translateY(${d}px)`,
            },
            { transform: 'none' },
          ],
          { duration: MOVE, easing: CURVE }
        );
    }
  layer.className = 'turn';
  layer.setAttribute('aria-hidden', 'true');
  layer.style.height = Math.max(page.offsetHeight + page.offsetTop, main.clientHeight) + 'px';
  layer.prepend(gone);
  if (!previous) main.append(layer);
  const translate = (rect, scroll) => `translate(${rect.x - viewport.x}px,${rect.y - viewport.y + scroll}px)`;
  for (const entry of moves)
    if (!entry.ghost && entry.original) {
      const pic = $('img', entry.preview);
      const ghostItem = (entry.ghost = {
        ...ghost(pic ? `<img src="${pic.getAttribute('src')}" alt="">` : entry.preview.outerHTML),
        name: document.createElement('b'),
      });
      ghostItem.name.textContent = entry.title.textContent;
      ghostItem.name.className = 'name';
      place(ghostItem, entry.original.preview, viewport.x, viewport.y - scrollBefore);
      ghostItem.name.style.transform = translate(entry.original.title, scrollBefore);
      layer.append(ghostItem.el, ghostItem.name);
      ghosts.set(entry.key, ghostItem);
    }
  // Commit the starting positions before setting destinations in the same frame.
  layer.offsetWidth;
  for (const { item, preview, to, title, titleRect, ghost: ghostItem, index } of moves)
    if (ghostItem) {
      const wait = previous ? 0 : Math.min(index, 8) * 10 + 'ms';
      for (const el of [ghostItem.el, ...ghostItem.el.children, ghostItem.name]) el.style.transitionDelay = wait;
      place(ghostItem, to, viewport.x, viewport.y - scrollAfter);
      const fresh = item.classList.contains('fresh');
      ghostItem.name.className = `name ${layout === 'grid' ? 'two' : ''} cut ${fresh ? 'fresh' : ''}`;
      ghostItem.name.style.width = titleRect.width + 'px';
      ghostItem.name.style.transform = translate(titleRect, scrollAfter);
      hide([preview, title]);
    }
  gone.animate([{ opacity: left[0].opacity }, { opacity: 0 }], { duration: FADE, fill: 'forwards' });
  for (const list of now)
    list.animate([{ opacity: back }, { opacity: 1 }], {
      duration: FADE,
      delay: previous ? 0 : MOVE - FADE,
      fill: 'backwards',
    });
  turning = { layer, ghosts, gone, generation };
  afterAnimations(layer).then(
    () => turning?.generation === generation && turning.layer === layer && finishLayout()
  );
}

/** The list is where it belongs, at once. */
export function finishLayout() {
  const transition = turning;
  if (!transition) return;
  turning = null;
  for (const list of lists())
    for (const item of list.children)
      if (transition.ghosts.has(item.dataset.k)) hide([previewOf(item), titleOf(item)], '');
  transition.layer.remove();
  finishMovement();
}
