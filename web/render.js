import {
  bytes,
  cap,
  comparisonFor,
  comparisonKey,
  comparisons,
  isArtifact,
  loadComparison,
  machine,
  machineName,
  markedStage,
  snapshot,
  thing,
  ui,
  viewer,
} from './data.js';
import { networkPage, validPage } from './network.js';
import { execute } from './controls.js';
import { drawSidebar, pages } from './pages.js';
import { files, loading, viewerMarkup } from './panels.js';
import { $, $$, app, box, esc, main, morph, reconcile, trouble } from './dom.js';
import { afterAnimations, flights, leave, retarget } from './movement.js';
import { icon } from './icons.js';
import { symbol } from './parts.js';

export function draw(fresh) {
  if (!snapshot) return;
  if (ui.open && !snapshot.resources[ui.open]) ui.open = null;
  if (!validPage(ui.at) && ui.at !== 'artifacts') ui.at = 'home';
  drawSidebar();
  if (ui.open) {
    const template = document.createElement('template');
    template.innerHTML = viewerMarkup();
    const nextView = template.content.firstChild;
    const view = $('.view');
    if (!viewer.on) {
      viewer.on = true;
      if (!app.classList.contains('slim')) app.classList.add('slim', 'auto');
      if (view) {
        $('.body', view).replaceChildren(...$('.body', nextView).childNodes);
        $('.pc', view).scrollTop = 0;
      }
    }
    if (!view) {
      nextView.classList.add('off');
      main.after(nextView);
    } else {
      reconcile(view, nextView);
      for (const x of nextView.attributes) view.setAttribute(x.name, x.value);
      view.style.left = '';
      view.inert = app.classList.contains('drawer');
    }
    box.inert = true;
    flights.forEach(retarget);
    renderStage();
    watchVersions();
    return;
  }
  leave();
  const html = networkPage() || pages[ui.at]();
  const pair = html.startsWith('<section class="pane');
  app.classList.toggle('pair', pair);
  if (fresh && pair && $('.pane', box)) {
    // The list stays as it is. Only what stands beside it is new.
    morph(box, html);
    $('.detail', box).firstElementChild.classList.add('in');
  } else if (fresh) {
    box.innerHTML = html;
    box.firstElementChild.classList.add('in');
    main.scrollTop = 0;
  } else morph(box, html);
  if (fresh && pair) $('.list [aria-current]', box)?.scrollIntoView({ block: 'nearest' });
  flights.forEach(retarget);
}

const LINKS = 'allow-popups allow-popups-to-escape-sandbox';
const RUNS = LINKS + ' allow-scripts allow-forms allow-modals allow-downloads';
const BOX = {
  site: RUNS + ' allow-same-origin',
  page: RUNS,
  marked: RUNS,
  markdown: LINKS + ' allow-scripts',
  view: LINKS + ' allow-scripts',
  text: '',
  pdf: null,
};
const stageUrl = stage =>
  stage.how === 'site' ? stage.src : stage.src + (stage.src?.includes('?') ? '&' : '?') + 'light=1';

function stageMarkup(stage, name) {
  if (stage.how in BOX)
    return `<iframe
          title="${esc(name)}"
          ${BOX[stage.how] === null ? '' : `sandbox="${BOX[stage.how]}"`}
          allow="fullscreen; clipboard-write"></iframe>`;
  if (stage.how === 'image') return `<div class="fit"><img src="${esc(stage.src)}" alt="${esc(name)}"></div>`;
  if (stage.how === 'beside')
    return `<div class="fit">
        <div>
          <div class="beside">
            <img src="${esc(stage.was)}" alt="Version ${stage.since}">
            <img src="${esc(stage.src)}" alt="Version ${viewer.version}">
            <i></i>
            <input
              type="range" min="0" max="100" value="50" step=".1"
              aria-label="How much to show of each version"
              data-cut>
          </div>
          <small class="names"><span>Version ${stage.since}
            </span>
            <span>Drag to compare</span>
            <span>Version ${viewer.version}
            </span></small>
        </div>
      </div>`;
  if (stage.how === 'video' || stage.how === 'audio')
    return `<div class="fit"><${stage.how} controls playsinline src="${esc(stage.src)}"></${stage.how}></div>`;
  if (stage.how === 'list') return `<div class="page">${files()}</div>`;
  const reason = stage.why
    ? `${esc(stage.why)}. ${bytes(stage.size)}.`
    : `${bytes(stage.size)}. A browser can’t show this kind.`;
  return `<div class="void">
      ${icon('file-text')}
      <b>${esc(stage.file)}</b>
      <p>${reason}</p>
      <a class="btn k" href="${esc(stage.download)}" download>Download</a>
    </div>`;
}

const LATER = { coming: ['late', 6000], late: ['long', 14000] };
let later;
/** Says how it goes with what belongs on the stage: coming, late, long or failed. Nothing once it is there. */
export function setLoading(state, size) {
  clearTimeout(later);
  viewer.wait = state && { state, size };
  const [next, after] = LATER[state] || [];
  if (next) later = setTimeout(setLoading, after, next);
  const shown = $('.view .loading');
  if (!shown) return; // the page that opens brings it
  const template = document.createElement('template');
  template.innerHTML = loading();
  shown.className = template.content.firstChild.className;
  reconcile(shown, template.content.firstChild);
}

function showStage(stage, mark = 0) {
  const body = $('.view .body');
  const stageKey = stage.how + ' ' + stageUrl(stage);
  const previous = body?.lastElementChild;
  if (!body) return;
  if (previous?.dataset.at === stageKey) {
    if (mark) $('iframe', previous)?.contentWindow.location.replace(stageUrl(stage) + '#lynk-' + mark);
    if (!viewer.wait && previous.dataset.there !== '') setLoading(previous.dataset.there || 'coming', stage.size);
    return;
  }
  const layer = document.createElement('div');
  layer.className = 'layer coming';
  layer.dataset.at = stageKey;
  layer.innerHTML = stageMarkup(stage, thing(ui.open)?.name || '');
  const frame = $('iframe', layer);
  const media = $('video,audio', layer);
  const slow = frame || media || $$('img', layer).pop();
  const landed = flights.get(ui.open)?.landed;

  const reveal = async () => {
    await landed;
    if (!layer.classList.contains('coming')) return;
    layer.classList.remove('coming');
    afterAnimations(layer, false).then(() => {
      while (layer.previousElementSibling) layer.previousElementSibling.remove();
    });
  };
  const done = failed => {
    reveal();
    if (!layer.isConnected || body.lastElementChild !== layer) return; // something else is wanted by now
    layer.dataset.there = failed || '';
    setLoading(failed);
  };
  setLoading('coming', stage.size);
  if (slow) {
    const loaded = () => {
      if (!frame || mark || !viewer.at) return done();
      frame.contentWindow.postMessage({ lynkTo: viewer.at }, '*');
      waitForScroll(frame).then(() => done());
    };
    // A phone may fetch nothing of a video before someone plays it. Then it only says "suspend".
    for (const event of media ? ['loadedmetadata', 'suspend'] : ['load']) slow.addEventListener(event, loaded);
    slow.addEventListener('error', () => done('failed'));
    setTimeout(reveal, 6000); // what is there by then can be read while the rest comes
  }
  if (frame) frame.src = stageUrl(stage) + (mark ? '#lynk-' + mark : '');
  // Discard a superseded load without removing the visible layer.
  while (previous?.classList.contains('coming') && body.children.length > 1) body.lastElementChild.remove();
  body.append(layer);
  if (!slow) done();
}
/** When a page has scrolled to where it was sent. It says so, or was there already. */
const waitForScroll = frame =>
  new Promise(done => {
    const heard = e => e.source === frame.contentWindow && typeof e.data?.lynkAt === 'number' && end();

    const end = () => {
      removeEventListener('message', heard);
      done();
    };
    addEventListener('message', heard);
    setTimeout(end, 150);
  });
/** Puts on the stage what belongs there now. Does nothing if it is there already. */
export function renderStage(mark) {
  if (!ui.open || !viewer.live || $('dialog[open] [data-barred]')) return;
  const c = markedStage();
  return viewer.artifact && showStage(c || viewer.artifact.stage, mark);
}

// Suspend an embedded page if it takes focus while the user is typing in a dialog.
function guard(lostInput = false) {
  const modal = $('dialog[open]');
  const body = $('.view .body');
  if (!modal || !body) return;
  // Firefox can report BODY when focus leaves the modal for an embedded page.
  const lostToFrame =
    lostInput && document.hasFocus() && document.activeElement === document.body && $('iframe', body);
  if (!lostToFrame && document.activeElement?.tagName !== 'IFRAME') return;
  body.replaceChildren();
  setLoading();
  const warning = document.createElement('p');
  warning.className = 'warn';
  warning.dataset.barred = '';
  warning.setAttribute('role', 'alert');
  warning.textContent = 'This page tried to take over your keyboard, so it is closed while you write.';
  ($('.say', modal) || modal).append(warning);
  $('textarea,input,button', modal)?.focus();
  modal.addEventListener(
    'close',
    () => {
      warning.remove();
      renderStage();
    },
    { once: true }
  );
}
document.addEventListener('focusout', event => {
  if (!event.relatedTarget && event.target.matches('dialog[open] textarea')) setTimeout(guard, 0, true);
});
addEventListener('blur', () => setTimeout(guard));
addEventListener('load', () => setInterval(guard, 250));
/* The changes of versions come when they are in sight, one after the other. */
const inSight = new Set();
let working = false;
const sight = new IntersectionObserver(
  all => {
    for (const e of all) inSight[e.isIntersecting ? 'add' : 'delete'](e.target);
    loadVisibleVersions();
  },
  { rootMargin: '200px' }
);
const watched = new WeakSet();

function watchVersions() {
  if (viewer.panel !== 'history') return;
  $$('.line-of .ver[data-v]').forEach(li => {
    if (!watched.has(li)) {
      watched.add(li);
      sight.observe(li);
    }
  });
  loadVisibleVersions();
}

async function loadVisibleVersions() {
  if (working) return;
  working = true;
  try {
    while (viewer.panel === 'history' && isArtifact(ui.open)) {
      const li = [...inSight].find(
        row => row.isConnected && +row.dataset.v !== viewer.version && !comparisonFor(+row.dataset.v)
      );
      if (!li) break;
      await loadComparison(+li.dataset.v).catch(() =>
        comparisons.set(comparisonKey(+li.dataset.v), { say: 'This can’t be compared right now.' })
      );
      draw();
    }
  } finally {
    working = false;
  }
}

export async function act(what, id, args = {}, quiet) {
  ui.busy[id] = what;
  draw();
  let result;
  try {
    result = await execute({ argv: ['artifact', what.split('.')[1], id.slice(4)] });
  } catch {
    result = { ok: false, text: 'LYNK did not answer' };
  }
  delete ui.busy[id];
  draw();
  if (!result.ok && !quiet) trouble(thing(id)?.name || machineName(id), result.text || result.error);
  return result;
}
