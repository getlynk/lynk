// How far down somebody was. Every entry of the browser's history keeps the places of its lists,
// and a list finds its place again when the phone is turned or folded.
import { $$, box, main } from './dom.js';
import { ui } from './data.js';

const MEMORY = 'places';
const places = new Map(read()); // the key of a history entry -> { page: place }
const latest = {}; // page -> place, whichever entry it was in
const rows = '.resource[data-k],.it[data-k],.row[data-k],.issue[data-k]';
let timer;

function read() {
  try {
    return JSON.parse(sessionStorage[MEMORY]);
  } catch {
    return [];
  }
}

/** What scrolls now, and the page it shows. */
const scrollers = () => {
  const panes = $$('.pane', box);
  return panes.length ? panes.map(pane => [pane.dataset.page, pane]) : [[ui.at, main]];
};

/** The first row in sight and how far from the top it is: that stays true when the rows get another height. */
function place(el) {
  if (!el.scrollTop) return { top: 0 };
  const edge = el.getBoundingClientRect().top;
  const row = $$(rows, el).find(x => x.getBoundingClientRect().bottom > edge);
  return { top: el.scrollTop, row: row?.dataset.k, by: row && row.getBoundingClientRect().top - edge };
}

function put(el, { top, row, by }) {
  el.scrollTop = top;
  const at = row && top && $$(rows, el).find(x => x.dataset.k === row);
  if (at) el.scrollTop += at.getBoundingClientRect().top - el.getBoundingClientRect().top - by;
}

const key = () => history.state?.key;
export function savePlaces() {
  clearTimeout(timer);
  timer = 0;
  if (!key()) return;
  const own = places.get(key()) || {};
  for (const [page, el] of scrollers()) own[page] = latest[page] = place(el);
  places.delete(key());
  places.set(key(), own); // the newest last
  if (places.size > 50) places.delete(places.keys().next().value);
}

/** Puts every list where it was in this entry of the history, or with `any` where it was last. */
export function restorePlaces(any) {
  const own = places.get(key()) || {};
  for (const [page, el] of scrollers()) {
    const was = own[page] || (any && latest[page]);
    if (was) put(el, was);
  }
}

document.addEventListener('scroll', () => (timer ||= setTimeout(savePlaces, 120)), { capture: true, passive: true });
// The window has its new size already. What was noted before still says which row was on top.
let width = innerWidth;
addEventListener('resize', () => {
  if (width === innerWidth) return;
  width = innerWidth;
  clearTimeout(timer);
  timer = 0;
  requestAnimationFrame(() => restorePlaces(true));
});
addEventListener('pagehide', () => {
  savePlaces();
  try {
    sessionStorage[MEMORY] = JSON.stringify([...places]);
  } catch {}
});
