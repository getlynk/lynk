// The simulators of every machine: what each one shows now, for whom it is and until when.
import { bytes, idsOf, machine, many, snapshot as s, thing } from './data.js';
import { $$, esc as e } from './dom.js';
import { icon } from './icons.js';
import { button, link, run } from './controls.js';
import { row } from './network.js';
import { nothing, overflow, pageHeading, section } from './parts.js';

// What a machine can run, iOS and Android, as one list of devices by system.
export const systems = m => ({ ...m.parts.simulators?.systems, ...m.parts.simulators?.android });
export const macs = () => s.machines.filter(m => Object.keys(systems(m)).length);
export const waiting = () => machine('machine:' + s.network.hub)?.parts.simulators?.waiting || [];
const place = x => new URLSearchParams({ on: x.machine, name: x.name });

// Each picture asks for the next one a while after it came, as long as somebody looks.
const asked = {}; // how many of each simulator
const came = {}; // whether the last picture of each came
const timers = {};
const source = id => `/api/simulator/${encodeURIComponent(thing(id).machine)}/${encodeURIComponent(thing(id).name)}?${asked[id] || 0}`;
function again(img) {
  const id = img.dataset.live;
  if (!img.isConnected || document.hidden || !thing(id)) return;
  asked[id] = (asked[id] || 0) + 1;
  img.src = source(id);
}
for (const [event, pause] of [['load', 2000], ['error', 10000]])
  document.addEventListener(event, ({ target: img }) => {
    const id = img.dataset?.live;
    if (!id) return;
    came[id] = event === 'load';
    img.className = look(id);
    clearTimeout(timers[id]);
    timers[id] = setTimeout(again, pause, img);
  }, true);
const look = id => ({ true: 'seen', false: 'failed' })[came[id]] || '';
document.addEventListener('visibilitychange', () => $$('img[data-live]').forEach(again));

const left = until => {
  const minutes = Math.max(1, Math.round((Date.parse(until) - Date.now()) / 6e4));
  return (minutes < 90 ? minutes + '\u00a0min' : Math.round(minutes / 60) + '\u00a0h') + '\u00a0left';
};
const card = (key, screen, name, facts, actions, at) => {
  const text = `<b class="cut" title="${e(name)}">${e(name)}</b>${facts.filter(Boolean).map(x => `<span class="sub">${e(x)}</span>`).join('')}`;
  const to = at && `href="/simulator/?${e(at)}"`;
  return `<div class="it sim" data-k="${e(key)}">
    ${to ? `<a class="tray" ${to} tabindex="-1" aria-hidden="true">${screen}</a>` : `<div class="tray">${screen}</div>`}
    <div class="cap">${to ? `<a ${to}>${text}</a>` : `<div>${text}</div>`}${actions.length ? overflow(...actions) : ''}</div>
  </div>`;
};
const blank = (...says) => `<span class="none">${says.join('')}</span>`;
// A phone whose screen is still dark, where its picture will be.
const dark = (device, ...says) => blank(`<span class="dark${device?.startsWith('iPad') ? ' wide' : ''}">${says.join('')}</span>`);
const turning = '<i class="turning"></i>';

const waits = w =>
  card(
    'waits:' + w.name,
    dark(w.device, turning),
    w.name,
    [w.thread?.title, 'Waits for a machine', w.why],
    [link(w.thread?.link, 'Open its thread'), run('Stop waiting', ['simulator', 'rm', w.name], s.network.hub)]
  );

// From the moment it has a machine it is one card, first with what the hub knows and then with what the machine tells.
const starting = () => Object.fromEntries(waiting().filter(w => w.machine).map(w => [`simulator:${w.machine}:${w.name}`, w]));
const starts = x => !!x.held?.starting;
const opens = x => machine('machine:' + x.machine)?.online && !x.stopped && !!x.can?.includes('open');
function simulator(id, ask) {
  const known = thing(id);
  const x = ask ? { name: ask.name, machine: ask.machine, ...known, held: { ...ask, ...known?.held, starting: true } } : known;
  const { held, can = [] } = x;
  const away = !machine('machine:' + x.machine)?.online;
  if (starts(x) && !away)
    return card(
      id,
      dark(held.device, turning),
      x.name,
      [held.thread?.title || 'Added by hand', `Starting on ${x.machine}`],
      [link(held.thread?.link, 'Open its thread'), ask ? run('Stop waiting', ['simulator', 'rm', x.name], s.network.hub) : run('Remove', ['simulator', 'rm', x.name])],
      place(x)
    );
  const usable = opens(x);
  const start = held ? ['simulator', 'add', x.name, '--share', '--hours', '1', ...(held.system?.startsWith('Android') ? ['--android'] : [])] : ['server', 'start', x.name];
  return card(
    id,
    usable
      ? dark(held?.device, '<span>No picture yet</span>') + `<img src="${e(source(id))}" data-live="${e(id)}" class="${look(id)}" alt="" loading="lazy">`
      : blank(icon('smartphone'), away ? 'Away' : x.stopped ? 'Off' : x.note === 'protected' ? 'Protected' : 'Android emulator', !away && x.stopped ? run('Turn on', start, held ? undefined : x.machine) : ''),
    x.name,
    [held ? held.thread?.title || 'Added by hand' : 'Not from LYNK', [held?.device, x.machine, held && left(held.until)].filter(Boolean).join(' · ')],
    [
      link(held?.thread?.link, 'Open its thread'),
      usable ? `<button data-copy="${e(location.origin + '/simulator/?' + place(x))}">Copy link</button>` : '',
      held ? button('Keep longer', 'keep', x.name) : '',
      can.includes('stop') ? run('Turn off', ['server', 'stop', x.name], x.machine) : '',
      held ? run('Remove', ['simulator', 'rm', x.name]) : can.includes('rm') ? run('Forget', ['server', 'rm', x.name], x.machine) : '',
    ].filter(Boolean),
    usable && place(x)
  );
}

const mac = m => {
  const n = idsOf('simulator', x => x.machine === m.name && !x.stopped).length;
  const newest = (all, word) =>
    word + Object.keys(all || {}).map(v => v.replace(word, '')).sort((a, b) => b.localeCompare(a, undefined, { numeric: true })).join(' and ');
  const { systems: ios, android } = m.parts.simulators;
  return row(
    m.id,
    m.name,
    [ios && newest(ios, 'iOS '), android && newest(android, 'Android '), m.facts.memory && bytes(m.facts.mem_free) + ' of memory free', m.facts.memory && Math.round(m.facts.busy * 100) + '% busy'].filter(Boolean).join(' · '),
    !m.online ? 'Away' : n ? many(n, 'simulator') : 'Free'
  );
};

export function simulators() {
  const asks = starting();
  const first = id => !!asks[id] || starts(thing(id)) || !!opens(thing(id)); // it keeps its place once it runs
  const name = id => (asks[id] || thing(id)).name;
  const all = [...new Set([...Object.keys(asks), ...idsOf('simulator')])].sort((a, b) => first(b) - first(a) || name(a).localeCompare(name(b)));
  const cards = [...waiting().filter(w => !w.machine).map(waits), ...all.map(id => simulator(id, asks[id]))].join('');
  return (
    pageHeading('Simulators', macs().length ? button('Add a simulator', 'simulator', '', 'btn k') : '') +
    (cards ? `<div class="grid">${cards}</div>` : nothing('smartphone', 'No simulators', macs().length ? 'Add one and use it right here. Agents get their own.' : 'They need a Mac with Xcode, or Linux with x86Sim or the Android tools.')) +
    section('Machines', macs().map(mac).join(''))
  );
}
