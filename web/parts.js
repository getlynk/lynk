import {
  ago,
  cap,
  doing,
  expiring,
  expiryText,
  isArtifact,
  newsFor,
  snapshot,
  thing,
  ui,
  waiting,
} from './data.js';
import { $, TICK, app, esc, phone } from './dom.js';
import { icon } from './icons.js';

export const pictureUrl = (id, k) => {
  const item = thing(id);
  if (item.thumbnail) return esc(item.thumbnail);
  return `/picture/${item.picture}${k}.webp?${Math.round(item.at || 1)}`;
};
export const pagePicture = id => pictureUrl(id, phone.matches ? '.m' : '');
const ICON = {
  simulator: 'smartphone',
  project: 'app-window',
  site: 'globe',
  watch: 'calendar-clock',
  art: 'file-text',
};

export const symbol = id => {
  const item = thing(id);
  return ICON[item.type] || (item.type === 'server' ? 'server' : undefined);
};
const thumb = id =>
  thing(id).picture
    ? `<span class="th"><img src="${pictureUrl(id, '.p')}" alt="" loading="lazy">
      </span>`
    : `<span class="th ico">${icon(symbol(id))}</span>`;
export const dots = id =>
  `<button class="ib" data-menu="${esc(id)}" aria-label="More for ${esc(thing(id).name)}" aria-haspopup="menu">
      ${icon('ellipsis')}
    </button>`;

const subtitle = id => {
  const item = thing(id);
  if (doing(id)) return doing(id);
  if (item.type === 'art') {
    if (expiring(item)) return expiryText(item);
    const n = newsFor(id);
    return n?.ask ? n.ask.how : n?.note || cap(ago(new Date(item.updated)));
  }
};
/* What an artifact is: how its format is written, the word on its card, and the tab it is under. */
export const KINDS = [
  [/html/, 'Web page', 'Web pages'],
  [/pdf/, 'PDF', 'PDF'],
  [/wordprocessing|ms-?word/, 'Word', 'Word'],
  [/opendocument\.text|rtf/, 'Document', 'Word'],
  [/spreadsheetml|ms-excel/, 'Excel', 'Tables'],
  [/csv|tab-separated|opendocument\.spreadsheet/, 'Table', 'Tables'],
  [/presentation|powerpoint/, 'Slides', 'Slides'],
  [/^image/, 'Image', 'Images'],
  [/mermaid/, 'Diagram', 'Images'],
  [/markdown|text\/plain/, 'Text', 'Text'],
  [/^video/, 'Video', 'Other'],
  [/^audio/, 'Sound', 'Other'],
  [/epub/, 'Book', 'Other'],
  [/ipynb/, 'Notebook', 'Other'],
  [/zip|tar|7z/, 'Archive', 'Other'],
  [/^text|json|javascript|xml|yaml|toml/, 'Code', 'Other'],
  [/./, 'File', 'Other'],
];
const CODE = /\.(py|js|mjs|ts|tsx|jsx|go|rs|sh|sql|css|rb|java|swift|kt|c|h|cpp|php|lua|toml|ya?ml|json)$/i;
export const formatOf = item =>
  KINDS.find(k =>
    k[0].test(CODE.test(item.name) && /^text\/plain/.test(item.format) ? 'text/x' : item.format || 'file')
  );
const badge = id => (isArtifact(id) ? `<em class="kind">${formatOf(thing(id))[1]}</em>` : '');
export const card = id =>
  `<div class="it ${newsFor(id) ? 'fresh' : ''}" data-k="${esc(id)}">
      <button class="tray" data-open="${esc(id)}" tabindex="-1" aria-hidden="true">
        ${
          thing(id).picture
            ? `<span class="pg"><img src="${pictureUrl(id, '.p')}" alt="" loading="lazy">
            </span>`
            : `<span class="none">${icon(symbol(id))}</span>`
        }
      </button>
      <div class="cap">
        <button data-open="${esc(id)}">
          <b class="cut" title="${esc(thing(id).name)}">${esc(thing(id).name)}</b>
          <span class="sub ">
            ${badge(id)}${esc(subtitle(id))}
          </span>
        </button>
        ${dots(id)}
      </div>
    </div>`;

function row(id) {
  const item = thing(id);
  return `<div class="row ${newsFor(id) ? 'fresh' : ''}" data-k="${esc(id)}"><div class="line">
 <button class="go" data-open="${esc(id)}">${thumb(id)}<span><b class="cut">${esc(item.name)}</b><span class="sub cut">${badge(id)}${esc(subtitle(id))} · Version ${item.version}</span></span>${icon('chevron-right')}</button>
 ${dots(id)}</div></div>`;
}
export const fact = (label, value) => (value ? `<dt>${label}</dt><dd>${value}</dd>` : '');

export const section = (title, body, to, first) =>
  body
    ? `<div class="sec ${first ? 'first' : ''}">
        <h2>${title}</h2>
        ${to ? `<button class="more" data-go="${to}">See all</button>` : ''}
      </div>
      ${body}`
    : '';
export const pageHeading = (title, actions = '') =>
  `<div class="head"><h1>${esc(title)}</h1>${actions}</div>`;
/** The rest of the actions, behind one button. They stay in the page, so that a menu item presses the real button. */
export const overflow = (...actions) =>
  `<button class="ib" data-more aria-label="More" aria-haspopup="menu">${icon('ellipsis')}</button><div hidden>${actions.join('')}</div>`;
export const tabs = (k, items) =>
  `<div class="tabs">
      ${items.map(x => `<button class="tab" data-tab="${x}" aria-pressed="${ui.tab[k] === x}">${x}</button>`).join('')}
      <i></i>
      ${(ui.tab[k] === 'Trash' || !ui.view[k] ? [] : [
        ['grid', 'layout-grid', 'Previews'],
        ['list', 'list', 'List'],
      ])
        .map(
          ([layout, name, label]) =>
            `<button class="ib" data-as="${layout}" aria-pressed="${ui.view[k] === layout}"
              aria-label="${label}">${icon(name)}</button>`
        )
        .join('')}
    </div>`;
export const asks = () =>
  noticeRows(waiting.asks, request => [
    'art:' + request.item,
    request.title,
    `“${request.text}” ${request.how}`,
    request.stuck ? '' : '<i class="pulse"></i>',
  ]);
export const stale = () =>
  noticeRows(waiting.outdated, artifact => [
    'art:' + artifact.id,
    thing('art:' + artifact.id)?.name,
    artifact.why ? `${artifact.why} changed` : 'Something it was made from changed',
    '',
    waiting.may_ask &&
      `<button class="sb" data-update="${artifact.id}" data-of="${thing('art:' + artifact.id)?.version}">Update</button>`,
  ]);

export const noticeRows = (items, f) => {
  items = items.map(f).filter(x => snapshot.resources[x[0]]);
  return items.length
    ? `<div class="rows">
        ${items
          .map(
            ([id, name, more, mark, does]) => `<div class="row" data-k="w-${id}">
              <div class="line">
                <button class="go" data-open="${esc(id)}">
                  ${thumb(id)}
                  <span>
                    <b class="cut">${esc(name)}</b>
                    <span class="sub cut">${esc(more)}</span>
                  </span>
                </button>
                ${mark || ''}
                ${does || ''}
              </div>
            </div>`
          )
          .join('')}
      </div>`
    : '';
};
export const gridOrList = (k, ids, n = '') =>
  !ids.length
    ? ''
    : ui.view[k] === 'grid'
      ? `<div class="grid" data-k="as-grid${n}">${ids.map(card).join('')}</div>`
      : `<div class="rows" data-k="as-list${n}">${ids.map(x => row(x)).join('')}</div>`;
export const keepButton = item => `<button class="sb" data-retain="${item.key}">Keep</button>`;
export const expiryControls = item =>
  `<div class="expiry">
      <span>${expiryText(item)}</span>
      ${item.expires ? keepButton(item) : ''}
      <button class="sb" data-expiry="${item.key}">${item.expires ? 'Change' : 'Set date'}</button>
    </div>`;
export const nothing = (i, item, s) => `<div class="void">${icon(i)}<b>${item}</b>${s}</div>`;

let menuButton;

export const closeMenu = (back = false) => {
  const popup = $('.menu');
  if (!popup) return;
  popup.remove();
  app.classList.remove('sheet');
  menuButton?.setAttribute('aria-expanded', 'false');
  if (back === true) menuButton?.focus({ preventScroll: true });
  menuButton = null;
};

export function menu(btn, items, side, id) {
  const was = menuButton === btn;
  closeMenu();
  if (was) return;
  const destructive = items.filter(x => x.last || x.icon === 'trash-2' || /^(Remove|Delete|Forget|Reset|Clean up|Stop)\b/.test(x.label));
  if (destructive.length) {
    items = items.filter(x => !destructive.includes(x));
    while (items.at(-1) === '-') items.pop();
    items.push(...(items.length ? ['-'] : []), ...destructive);
  }
  menuButton = btn;
  btn.setAttribute('aria-expanded', 'true');
  const popup = document.createElement('div');
  popup.className = 'menu';
  popup.setAttribute('role', 'menu');
  popup.innerHTML =
    (id
      ? `<header>
          ${isArtifact(id) ? thumb(id) : ''}
          <b class="cut">${esc(thing(id).name)}</b>
        </header>`
      : '') +
    items
      .map((x, n) =>
        x === '-'
          ? '<hr>'
          : typeof x === 'string'
            ? `<p>${esc(x)}</p>`
            : `<button role="menuitem" data-n="${n}">
                ${x.icon ? icon(x.icon) : ''}
                <span>${esc(x.label)}</span>
                ${x.detail ? `<small>${esc(x.detail)}</small>` : ''}${TICK}
              </button>`
      )
      .join('');
  document.body.append(popup);
  const bounds = btn.getBoundingClientRect();
  const width = popup.offsetWidth;
  const height = popup.offsetHeight;
  const by = side === 'by';
  const up = !by && bounds.bottom + height + 12 > innerHeight;
  const left = by ? bounds.right + 10 : bounds.right - width;
  app.classList.add('sheet');
  popup.style.left = Math.max(8, Math.min(left, innerWidth - width - 8)) + 'px';
  const top = up ? bounds.top - height - 8 : by ? bounds.top : bounds.bottom + 8;
  popup.style.top = Math.max(8, Math.min(top, innerHeight - height - 8)) + 'px';
  popup.style.setProperty('--o', (up ? 'bottom ' : 'top ') + (side ? 'left' : 'right'));
  popup.onclick = e => {
    const b = e.target.closest('[data-n]');
    if (b) {
      const f = items[b.dataset.n].action;
      closeMenu();
      f && f();
    }
  };
  $('button', popup)?.focus({ preventScroll: true });
}
