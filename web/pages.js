import {
  ago,
  date,
  expiring,
  expiryText,
  idsOf,
  isArtifact,
  machine,
  many,
  newsFor,
  snapshot,
  sorted,
  thing,
  ui,
  waiting,
} from './data.js';
import { LOGO, icon } from './icons.js';
import { $, TICK, esc, morph } from './dom.js';
import { mark } from './rail.js';
import {
  KINDS,
  asks,
  card,
  formatOf,
  gridOrList,
  keepButton,
  nothing,
  noticeRows,
  pageHeading,
  section,
  stale,
  tabs,
} from './parts.js';

const bars = host => {
  const usage = host.usage;
  const low = host.flag?.[0];
  return [
    [
      'Processor',
      Math.max(usage.busy, Math.min(1, usage.load / usage.cores / 2.5)),
      low === 'Overloaded',
      `${Math.round(usage.busy * 100)}% busy`,
      `${usage.cores} cores`,
    ],
    [
      'Memory',
      1 - usage.memory_free_gb / usage.memory_gb,
      low === 'Out of memory',
      `${usage.memory_free_gb} GB free`,
      `of ${usage.memory_gb} GB`,
    ],
    [
      'Disk',
      1 - usage.disk_free_gb / usage.disk_gb,
      !!host.diskHot,
      `${usage.disk_free_gb} GB free`,
      `of ${usage.disk_gb} GB`,
    ],
  ];
};
export const meter = (fraction, w, minimum = 2) =>
  `<span class="bar-t">
      <i class="${w ? 'hot' : ''}" style="width:${Math.max(minimum, Math.min(100, fraction * 100)).toFixed(2)}%"></i>
    </span>`;
export const awake = host => (host.online ? host.flag?.[0] || 'Ready' : 'Away');
export function activity(host) {
  if (!host.online) return host.seen ? `Last seen ${ago(host.seen * 1e3)}` : 'Not heard from yet';
  const agents = host.threads.length ? `${many(host.threads.length, 'agent')} working` : 'No agents working';
  const running = type => idsOf(type, item => item.machine === host.name && !item.stopped).length;
  return (
    [host.threads.length && agents, ...['server', 'simulator'].map(type => running(type) && many(running(type), type))].filter(Boolean).join(', ') ||
    'Idle'
  );
}

const tile = host => `<button class="mt ${host.online ? '' : 'away'}" data-go="${host.id}" data-k="${host.id}">
      <span class="top">
        ${icon(host.always ? 'server' : 'laptop')}
        <b class="cut">${esc(host.name)}</b>
        <em class="${host.flag ? 'warn' : ''}">${esc(awake(host))}</em>
      </span>
      ${
        host.usage
          ? bars(host)
              .map(([l, fraction, w]) => `<span class="mb"><small>${l}</small>${meter(fraction, w)}</span>`)
              .join('')
          : ''
      }
      <span class="sub">
        ${esc(activity(host))}
      </span>
    </button>`;

function usageMeters(host) {
  if (!host.usage) return '';
  const meters = bars(host).map(
    ([label, fraction, warn, summary, description]) => `
    <div>
      <span><b>${label}</b><em>${summary}</em></span>
      ${meter(fraction, warn)}
      <small>${description}</small>
    </div>`
  );
  return `<div class="meters">${meters.join('')}</div>`;
}

export { tile, usageMeters };
export const pages = {
  artifacts() {
    const has = new Set(idsOf('art').map(k => formatOf(snapshot.resources[k])[2]));
    const own = [...new Set(KINDS.map(k => k[2]))].filter(k => has.has(k));
    if (!['All', 'Trash', ...own].includes(ui.tab.artifacts)) ui.tab.artifacts = 'All';
    const tab = ui.tab.artifacts;
    const all = sorted(idsOf('art', a => tab === 'All' || formatOf(a)[2] === tab));
    const fresh = all.filter(newsFor);
    const rest = all.filter(k => !newsFor(k));
    const top = tab === 'All' && [fresh.length, waiting.asks.length, waiting.outdated.length].some(Boolean);
    const due =
      tab === 'All' &&
      noticeRows(
        all.filter(id => expiring(thing(id)) && waiting.recent?.includes(thing(id).key)),
        id => [id, thing(id).name, expiryText(thing(id)), '', keepButton(thing(id))]
      );
    const body =
      tab === 'Trash'
        ? trash()
        : !top
          ? gridOrList('artifacts', all)
          : (fresh.length
              ? `<div class="sec first">
                  <h2>New for you</h2>
                  <button class="more" data-seen>Mark all as seen</button>
                </div>
                ${gridOrList('artifacts', fresh, '-new')}`
              : '') +
            section('Being worked on', asks(), '', !fresh.length) +
            section('Out of date', stale(), '', !fresh.length && !asks()) +
            section(fresh.length ? 'Earlier' : 'Everything', gridOrList('artifacts', rest));
    return `<div class="page">
        ${pageHeading('Artifacts')}
        ${tabs('artifacts', ['All', ...(own.length > 1 ? own : []), 'Trash'])}
        ${due ? section('Expires soon', due, '', true) : ''}
        ${body || nothing('file-text', 'Nothing here yet', 'What agents publish shows up here.')}
      </div>`;
  },
};
function trashSummary(entry) {
  const remaining = many(entry.remaining_versions, 'version');
  return entry.delete_at ? remaining + ', deleted by ' + date(entry.delete_at) : remaining;
}

const trashPolicy = 'Artifacts stay here for up to 30 days. If space runs low, LYNK deletes the oldest first.';

const trash = () =>
  !ui.trash
    ? ''
    : !ui.trash.length
      ? nothing('trash-2', 'The trash is empty', trashPolicy)
      : `<div class="sec first">
          <h2>${many(ui.trash.length, 'artifact')}</h2>
          <button class="more" data-empty>Empty the trash</button>
        </div>
        <p class="sub">${trashPolicy}</p>
        <div class="rows">
          ${ui.trash
            .map(
              entry => `<div class="row" data-k="t-${entry.id}">
                <div class="line">
                  <div class="go">
                    <span class="th ico">${icon('file-text')}</span>
                    <span>
                      <b class="cut">${esc(entry.title)}</b>
                      <span class="sub cut">
                        ${trashSummary(entry)}
                      </span>
                    </span>
                  </div>
                  <button class="sb" data-restore="${entry.id}">Restore</button>
                  <button class="ib" aria-label="More for ${esc(entry.title)}" data-trash-menu="${entry.id}">
                    ${icon('ellipsis')}
                  </button>
                </div>
              </div>`
            )
            .join('')}
        </div>`;

let shown; // the page whose item was brought into view
export function drawSidebar() {
  const cur = x =>
    ((ui.at === x || ui.at.startsWith(x.replace(/s$/, '') + ':')) && !ui.open) ||
    (ui.open && x === (isArtifact(ui.open) ? 'artifacts' : 'sites'))
      ? 'aria-current="page"'
      : '';
  const trouble = snapshot.machines.some(host => host.flag);
  const nav = (key, i, label, at = '') =>
    `<button class="nav ${at}" ${key === 'find' ? 'data-find' : `data-go="${key}" ${cur(key)}`} title="${label}">
        ${icon(i)}
        <span class="cut">${label}</span>
      </button>`;
  morph(
    $('.side'),
    `<header>
        ${LOGO}
        <button class="ib" data-slim aria-label="Fold the sidebar">${icon('panel-left')}</button>
      </header>
      <div class="mid">
        <nav>
          ${nav('home', 'house', 'Home')}
          ${nav('find', 'search', 'Search', 'wide')}
          ${nav('sites', 'globe', 'Sites')}
          ${nav('artifacts', 'file-text', 'Artifacts', waiting.news.length ? 'fresh' : '')}
          ${nav('crons', 'calendar-clock', 'Crons')}
          ${nav('hooks', 'webhook', 'Hooks')}
          ${nav('tasks', 'list', 'Tasks')}
          ${nav('work', 'message-square', 'Work')}
          ${nav('runners', 'workflow', 'Runners')}
          ${nav('projects', 'app-window', 'Projects')}
          ${snapshot.machines.some(host => host.parts.simulators?.systems || host.parts.simulators?.android) ? nav('simulators', 'smartphone', 'Simulators') : ''}
          ${nav('servers', 'server', 'Servers')}
          ${nav('disks', 'hard-drive', 'Disks')}
          ${nav('commands', 'history', 'Commands')}
        </nav>
        <div class="nav-title">Machines</div>
        <nav class="mach">
          <button
              class="nav only ${trouble ? 'bad' : ''}"
              data-mach
              aria-haspopup="menu"
              aria-label="Machines"
              title="Machines"
              ${machine(ui.at) && !ui.open ? 'aria-current="page"' : ''}>
            ${icon('server')}
          </button>
          ${snapshot.machines
            .map(
              host => `<button class="nav ${host.online ? '' : 'dim'}" data-go="${host.id}" ${cur(host.id)}>
                ${icon(host.always ? 'server' : 'laptop')}
                <span class="cut">${esc(host.name)}</span>
                ${host.online && !host.flag ? '' : `<em class="${host.flag ? 'bad' : ''}">${esc(awake(host))}</em>`}
              </button>`
            )
            .join('')}
          ${nav('add', 'link', 'Add a machine')}
        </nav>
        <div class="rec">
          ${
            ui.recent.filter(key => snapshot.resources[key]).length
              ? `<div class="nav-title">Recents</div>
              <nav>
                ${ui.recent
                  .filter(key => snapshot.resources[key])
                  .slice(0, 6)
                  .map(
                    key =>
                      `<button class="nav" data-open="${esc(key)}" ${ui.open === key ? 'aria-current="page"' : ''}>
                      <span class="cut">${esc(thing(key).name)}</span>
                    </button>`
                  )
                  .join('')}
              </nav>`
              : ''
          }
        </div>
      </div>
      <div class="foot">
        ${nav('settings', 'sliders', 'Settings')}
      </div>`
  );
  const shows = name => snapshot.machines.some(host => host.parts.simulators?.[name]);
  const tab = (key, i, label, more = '') =>
    `<button class="${more}" ${key === 'find' ? 'data-find' : key === 'more' ? 'data-drawer' : `data-go="${key}" ${cur(key)}`}>
        ${icon(i)}<span>${label}</span>${TICK}
      </button>`;
  const sections = [
    tab('home', 'house', 'Home'),
    tab('sites', 'globe', 'Sites'),
    tab('artifacts', 'file-text', 'Artifacts', waiting.news.length ? 'fresh' : ''),
    shows('systems') || shows('android') ? tab('simulators', 'smartphone', 'Simulators') : tab('crons', 'calendar-clock', 'Crons'),
    tab('machines', 'server', 'Machines', trouble ? 'bad' : ''),
  ];
  const known = sections.some(x => x.includes('aria-current'));
  const more = tab('more', 'menu', 'More').replace('data-drawer', known ? 'data-drawer' : 'data-drawer aria-current="page"');
  morph($('.rail'), `<div class="dock"><i></i>${sections.join('')}${more}</div>` + tab('find', 'search', 'Search'));
  mark();
  morph(
    $('.bar'),
    `<button class="ib" data-drawer aria-label="Menu">
        ${icon('menu')}
        ${trouble ? '<span class="dot"></span>' : ''}
      </button>
      <b>${LOGO}</b>
      <button class="ib" data-find aria-label="Search">${icon('search')}</button>`
  );
  // A short window can hide the item of the new page.
  const here = ui.open || ui.at;
  if (here === shown) return;
  shown = here;
  const list = $('.side .mid');
  const item = $('[aria-current]', list);
  if (!item) return;
  const [box, own] = [list.getBoundingClientRect(), item.getBoundingClientRect()];
  if (own.top < box.top) list.scrollTop -= box.top - own.top + 8;
  else if (own.bottom > box.bottom) list.scrollTop += own.bottom - box.bottom + 8;
}
