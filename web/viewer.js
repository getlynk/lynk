import {
  brief,
  cap,
  comparisonFor,
  ensureEntry,
  isArtifact,
  readAddress,
  readSetting,
  resetViewer,
  saveSetting,
  snapshot,
  stepBack,
  storeRequest,
  thing,
  ui,
  viewer,
  writeAddress,
} from './data.js';
import { $, $$, app, box, dialog, esc, phone, reducedMotion, toast } from './dom.js';
import {
  afterAnimations,
  finishLayout,
  fly,
  hide,
  needsStill,
  picturesOf,
  preloadPicture,
  shape,
  viewerContent,
  visiblePicture,
} from './movement.js';
import {
  askForChange,
  chooseVersion,
  loadArtifact,
  openFile,
  refreshWaiting,
  requestUpdate,
  restoreVersion,
  stepChange,
  stepVersion,
  togglePanel,
} from './versions.js';
import { draw, renderStage } from './render.js';
import { menu } from './parts.js';
import { listOf, paired } from './network.js';
import { restorePlaces, savePlaces } from './places.js';

let openedFrom = null;

// History navigation keeps the browser URL. The first view skips the opening transition.
export function openItem(id, el, version = 0, file = '', fromHistory, instant) {
  if (snapshot.resources[id]?.inside) id = snapshot.resources[id].inside;
  if (!snapshot.resources[id]) return;
  if (!isArtifact(id)) return showPage(id, fromHistory);
  app.classList.remove('drawer');
  const mine = ++ui.turn;
  const sourceCard = el && box.contains(el) ? el.closest('.it,.row') : null;
  instant ||= reducedMotion.matches;
  (instant ? Promise.resolve() : preloadPicture(id)).then(() => {
    if (mine !== ui.turn || !snapshot.resources[id]) return;
    finishLayout(); // someone wanted something else meanwhile
    const was = ui.open;
    const picture =
      !instant && !was && !version && !file && (sourceCard || fromHistory) && thing(id).picture
        ? visiblePicture(id, sourceCard)
        : null;
    const start = picture && shape(picture);
    openedFrom = picture && { id, card: picture.closest('.it,.row') };
    if (!was) savePlaces();
    resetViewer();
    viewer.top = 0;
    if (thing(id).type !== 'art' && !phone.matches && readSetting('details', true))
      viewer.panel = viewer.last = 'details';
    app.style.removeProperty('--sheet');
    ui.open = id;
    ui.recent = [id, ...ui.recent.filter(x => x !== id)].slice(0, 12);
    saveSetting('recent', ui.recent);
    if (isArtifact(id)) loadArtifact(version, file);
    app.classList.toggle('still', instant);
    draw();
    writeAddress(0, fromHistory, !was && ui.at);
    const view = $('.view');
    const here = () => mine === ui.turn && loadContent();
    if (!was) view.classList.toggle('plain', !picture);
    if (picture) {
      fly(id, start, () => ui.open === id && viewerContent(), isArtifact(id) ? null : here);
      if (isArtifact(id)) setTimeout(here, 120);
      hide([...picturesOf(id), ...$$('.body img', view)]);
    }
    view.offsetWidth;
    view.classList.remove('off');
    if (instant) {
      view.offsetWidth;
      app.classList.remove('still');
    }
    if (!picture) instant || was ? here() : afterAnimations(view, false).then(here);
  });
}

/** Back to the page one came from, or false when this is the first one. */
export function goBack() {
  const { from, steps } = history.state || {};
  if (!from) return false;
  history.go(-steps);
  return true;
}

export function closeItem(byKeyboard, fromHistory) {
  ui.turn++;
  if (!ui.open) return;
  const { from, steps } = (!fromHistory && history.state) || {};
  if (from && !isArtifact(from)) ui.at = from;
  const id = ui.open;
  const at = openedFrom?.id === id && openedFrom.card;
  const start = shape(viewerContent());
  viewer.turn++;
  ui.open = null;
  draw();
  restorePlaces(true);
  if (from && !ui.closing) stepBack(steps, () => writeAddress(0, 0, null));
  else writeAddress(0, fromHistory);
  const picture = !reducedMotion.matches && at && visiblePicture(id, at);
  if (picture) {
    fly(id, start, () => !ui.open && visiblePicture(id, at));
    hide(picturesOf(id));
    if (needsStill(id)) $('.view .body')?.replaceChildren();
  }
  if (byKeyboard && at)
    $(
      `.cap [data-open="${CSS.escape(id)}"],.row [data-open="${CSS.escape(id)}"]`,
      at.isConnected ? at : box
    )?.focus({ preventScroll: true });
}

export function showPage(k, fromHistory) {
  ui.turn++;
  app.classList.remove('drawer');
  finishLayout();
  savePlaces();
  const from = ui.open || ui.at;
  const list = listOf(k);
  // Beside its list something else is shown in the same entry of the history, so that going back leaves the section.
  // On a phone that was folded meanwhile, the way back is the list.
  const beside = !ui.open && listOf(ui.at) === list;
  const same =
    beside && paired(k) && k !== list
      ? { chosen: true }
      : beside && k === list && history.state?.chosen && { chosen: undefined };
  if (k === list && !fromHistory) delete ui.shown[list];
  ui.open = null;
  ui.at = k;
  writeAddress(same, fromHistory, from !== k && from);
  draw(1);
  if (fromHistory) restorePlaces();
  const heading = $('.detail h1', box) || $('h1', box);
  if (heading) {
    heading.tabIndex = -1;
    heading.focus({ preventScroll: true });
  }
}

export function followAddress(now) {
  const route = readAddress();
  ensureEntry();
  if (!route.open) return route.at === ui.at ? closeItem(0, 1) : showPage(route.at, 1);
  if (snapshot.resources[route.open]) {
    const version = route.version || viewer.artifact?.latest;
    if (ui.open !== route.open) openItem(route.open, 0, route.version, route.file, 1, now);
    else if (viewer.artifact && route.file !== viewer.file) {
      viewer.version = version;
      openFile(route.file, 1);
    } else if (viewer.artifact && version !== viewer.version) chooseVersion(version, 0, 0, 1);
    return;
  }
  closeItem(0, 1);
  if (route.open.startsWith('art:'))
    storeRequest(`/artifacts/${route.open.slice(4)}/view`).then(
      () => {
        if (snapshot.resources[route.open]) followAddress(true);
        else ui.awaits = route.open;
      },
      e => dialog('This can’t be shown', `<p>${esc(cap(e.message))}</p>`, [['Close', 1]])
    );
}

// Start loading the document as the card grows. Heavy sites wait until it lands.
async function loadContent() {
  const id = ui.open;
  const item = thing(id);
  const mine = viewer.turn;
  if (item.type === 'art')
    try {
      await viewer.coming;
    } catch (e) {
      return ui.open === id && cannotOpen(e);
    }
  if (ui.open === id && viewer.turn >= mine) {
    viewer.live = true;
    viewer.liveAt = performance.now();
    renderStage();
  }
}

const cannotOpen = e => {
  closeItem();
  dialog('This can’t be shown', `<p>${esc(cap(e.message))}</p>`, [['Close', 1]]);
};

// What runs in a frame may say how far down it is and that someone pressed Escape. After a click it may also fill in a
// change request, which only the person can send. Nothing else it says counts.
addEventListener('message', event => {
  const frame = $('.view .layer:last-child iframe');
  if (!frame || event.source !== frame.contentWindow || !isArtifact(ui.open) || !event.data) return;
  if (typeof event.data.lynkAt === 'number' && event.data.lynkAt >= 0) viewer.at = Math.min(1, event.data.lynkAt);
  else if (event.data.lynkKey === 'Escape') escapeViewer();
  else if (typeof event.data.lynkAsk === 'string' && event.data.lynkAsk.trim()) {
    if (!viewer.artifact?.may_ask || $('dialog[open]') || !navigator.userActivation?.isActive) return;
    // The click that opened the page here still counts as one for 5 seconds. Focus can't tell them apart: a page can take it.
    if (performance.now() - viewer.liveAt < 5000) return;
    const tell = state => event.source.postMessage({ lynkAsk: state }, '*');
    askForChange(event.data.lynkAsk.trim().slice(0, 4000), () => tell('sent'));
    tell('open');
  }
});

export function viewerClick(data, button) {
  if ('reload' in data) location.reload();
  else if ('panel' in data) togglePanel(data.panel);
  else if (data.tabto) {
    if (viewer.panel !== data.tabto) togglePanel(data.tabto);
  } else if ('change' in data) askForChange();
  else if (data.choose) {
    if (viewer.panel !== 'history') {
      viewer.panel = viewer.last = 'history';
      viewer.marks = true;
    }
    chooseVersion(+data.choose, +data.from || 0);
  } else if (data.mark) {
    viewer.marks = true;
    chooseVersion(+data.of, +data.of === viewer.version ? viewer.since : 0, +data.mark);
  } else if ('file' in data) {
    const version = +data.of || viewer.version;
    if (version !== viewer.version) viewer.version = version;
    openFile(data.file);
  } else if ('marks' in data) {
    viewer.marks = !viewer.marks;
    draw();
    renderStage();
  } else if (data.step) stepChange(+data.step);
  else if (data.back) restoreVersion(+data.back);
  else if (data.update) requestUpdate(data.update, +data.of);
  else if (data.again)
    storeRequest(`/asks/${data.again}/again`, {}).then(
      () => {
        toast('Passed on again');
        refreshWaiting();
      },
      e => toast(cap(e.message))
    );
  else if (data.since)
    menu(
      button,
      viewer.artifact.versions
        .filter(release => release.version < +data.since && !release.purged_at)
        .slice(0, 12)
        .map(release => ({
          label: `Version ${release.version}`,
          detail: brief(release.created_at),
          action: () =>
            chooseVersion(
              +data.since,
              release.version === comparisonFor(+data.since)?.before ? 0 : release.version
            ),
        })),
      'left'
    );
  else if (data.v) {
    if (!String(getSelection()) && (+data.v !== (viewer.aim || viewer.version) || !comparisonFor(+data.v)))
      chooseVersion(+data.v);
  } else return false;
  return true;
}

export function escapeViewer() {
  if (viewer.panel === 'history' || (viewer.panel && phone.matches)) togglePanel(viewer.panel);
  else closeItem(1);
}

document.addEventListener('input', event => {
  if (event.target.matches('[data-cut]'))
    event.target.parentNode.style.setProperty('--cut', event.target.value + '%');
});

document.addEventListener('keydown', event => {
  if (
    !isArtifact(ui.open) ||
    !viewer.artifact ||
    event.metaKey ||
    event.ctrlKey ||
    event.altKey ||
    $('dialog[open],.menu') ||
    event.target.matches('input,textarea')
  )
    return;
  if (
    viewer.artifact.stage.how === 'view' &&
    !viewer.panel &&
    /^(Arrow|Page|Home|End| $)/.test(event.key) &&
    !event.target.closest('button,a')
  ) {
    $('.view .layer:last-child iframe')?.contentWindow.postMessage({ lynkKey: event.key }, '*');
    return event.preventDefault();
  } // slides turn also when nobody clicked on them
  if (event.key === 'h') togglePanel('history');
  else if (event.key === 'c' && viewer.artifact.may_ask) {
    event.preventDefault();
    askForChange();
  } else if (viewer.panel === 'history' && ['ArrowUp', 'ArrowDown'].includes(event.key)) {
    event.preventDefault();
    stepVersion(event.key === 'ArrowUp' ? 1 : -1);
  } else if (viewer.panel === 'history' && ['n', 'p'].includes(event.key)) stepChange(event.key === 'n' ? 1 : -1);
});
// Ignore the click after dragging the phone panel. Keyboard clicks still toggle its height.
let pull = null;
let pulled = false;
const setSheetHeight = h => app.style.setProperty('--sheet', h + 'px');

function stretch() {
  viewer.tall = !viewer.tall;
  if (viewer.tall) setSheetHeight($('.view .split').clientHeight - ($('.view .steps') ? 72 : 12));
  else app.style.removeProperty('--sheet');
  draw();
}

document.addEventListener('pointerdown', event => {
  const h = event.target.closest?.('.grip,.ph');
  pulled = false;
  if (!h || !phone.matches || event.target.closest('.ph button')) return;
  pull = { y: event.clientY };
  h.setPointerCapture(event.pointerId);
});

document.addEventListener('pointermove', event => {
  if (!pull) return;
  pulled ||= Math.abs(event.clientY - pull.y) > 4;
  if (pulled) {
    app.classList.add('pulls');
    setSheetHeight(Math.min($('.view .split').clientHeight, innerHeight - event.clientY + 10));
  }
});
for (const k of ['pointerup', 'pointercancel'])
  document.addEventListener(k, event => {
    if (!pull) return;
    pull = null;
    app.classList.remove('pulls');
    if (pulled && innerHeight - event.clientY < innerHeight * 0.25) {
      viewer.low = true;
      togglePanel(viewer.panel);
    }
  });

document.addEventListener('click', event => {
  if (event.target.closest?.('.grip') && !(event.detail && pulled)) stretch();
});
