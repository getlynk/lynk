export const readSetting = (k, d) => {
  try {
    return JSON.parse(localStorage[k]) ?? d;
  } catch {
    return d;
  }
};

export const saveSetting = (k, value) => {
  try {
    localStorage[k] = JSON.stringify(value);
  } catch {}
};

// Each event replaces the server snapshot. Local choices survive the next event.
export let snapshot = null;
export const ui = {
  at: 'home',
  trash: null,
  open: null,
  tab: { sites: 'All', artifacts: 'All', servers: 'All' },
  view: readSetting('view', { sites: 'list', artifacts: 'grid' }),

  shown: {}, // what stands beside each list
  recent: readSetting('recent', []),
  busy: {},

  turn: 0,
};

// Times and labels
export const DAY = 864e5;
const day = time => new Date(time).setHours(0, 0, 0, 0);
const clock = time => new Date(time).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
export const date = time => new Date(time).toLocaleDateString([], { month: 'short', day: 'numeric' });
export const ago = time => {
  const d = (day(Date.now()) - day(time)) / DAY;
  return Date.now() - time < 6e4
    ? 'just now'
    : Date.now() - time < 36e5
      ? `${Math.round((Date.now() - time) / 6e4)} min ago`
      : d < 0.5
        ? `today at ${clock(time)}`
        : d < 1.5
          ? `yesterday at ${clock(time)}`
          : date(time);
};

/** When something is due: today, tomorrow or on a day. */
export const due = time => {
  const d = (day(time) - day(Date.now())) / DAY;
  return `${d < 0.5 ? 'today' : d < 1.5 ? 'tomorrow' : date(time)} at ${clock(time)}`;
};

export const diskSize = b =>
  b <= 0 ? '0 GB' : b >= 1e9 ? `${(b / 1e9).toFixed(1)} GB` : b >= 1e6 ? `${Math.round(b / 1e6)} MB` : `${Math.max(1, Math.round(b / 1e3))} KB`;
export const size = b =>
  b >= 1000 * 2 ** 20
    ? `${(b / 2 ** 30).toFixed(1)} GB`
    : b >= 1e6
      ? `${Math.round(b / 2 ** 20)} MB`
      : `${Math.max(1, Math.round(b / 1024))} KB`;
export const cap = s => s[0].toUpperCase() + s.slice(1);
export const many = (n, w) => `${n} ${w}${n === 1 ? '' : 's'}`;

// Items and machines
export const thing = id => snapshot.resources[id] || snapshot.machines.find(host => host.id === id);
export const idsOf = (type, f = () => true) =>
  Object.keys(snapshot.resources).filter(k => snapshot.resources[k].type === type && f(snapshot.resources[k]));
export const machine = id => snapshot.machines.find(host => host.id === id);
export const machineName = id => machine(id)?.name || id;
export const typeOf = id => snapshot.resources[id]?.type || 'machine';
export const doing = id => (ui.busy[id] ? 'Working…' : '');
export const sorted = ids => ids.sort((a, b) => Date.parse(thing(b).updated) - Date.parse(thing(a).updated));
export const expiring = item => {
  if (!item.expires) return false;
  const end = Date.parse(item.expires);
  const days = end - Date.parse(item.updated) <= 7 * DAY ? 2 : 7;
  return end - Date.now() < days * DAY;
};
export const expiryText = item =>
  item.expires
    ? 'Expires on ' +
      new Date(item.expires).toLocaleDateString('en-GB', { day: 'numeric', month: 'long', timeZone: 'UTC' })
    : 'Never expires';

// The current viewer and its version comparisons
export const viewer = {};

export const resetViewer = () => {
  for (const k in viewer) delete viewer[k];
  Object.assign(viewer, {
    panel: '',
    turn: 0,
    version: 0,
    file: '',
    since: 0,
    marks: true,
    mark: 0,
    seen: 0,
    at: 0,
    live: false,
    liveAt: 0,
  });
};
export let waiting = { news: [], asks: [], outdated: [], may_ask: false }; // what waits for whoever looks
export const comparisons = new Map(); // what versions changed
export const artifactId = () => ui.open.slice(4);
export const isArtifact = id => id?.startsWith('art:');
export const newsFor = id => waiting.news.find(n => 'art:' + n.id === id);

export async function storeRequest(path, body) {
  const response = await fetch(
    '/api' + path,
    body && {
      method: 'POST',
      headers: { 'X-Lynk': '1', 'X-Lynk-Client': 'lynk', 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    }
  );
  // A read needs the complete JSON response. Some writes succeed without a response body.
  if (response.ok && !body) return response.json();
  const result = await response.json().catch(() => ({}));
  if (!response.ok) {
    throw Object.assign(new Error(result.error || 'LYNK did not answer'), { code: response.status });
  }
  return result;
}

export const bytes = n => (n < 1000 ? many(n, 'byte') : size(n));
export const artifactLink = (version, file, at = '/a/') =>
  `${at}${artifactId()}${version ? '/v/' + version : ''}${file ? '?' + new URLSearchParams({ file }) : ''}`;
export function fetchView(version, look, file = viewer.file) {
  const path = version ? '/versions/' + version : '';
  const query = new URLSearchParams({ ...(look && { look: 1 }), ...(file && { file }) });
  return storeRequest(`/artifacts/${artifactId()}${path}/view?${query}`);
}

export const comparisonKey = (version, since = 0, file = viewer.file) =>
  `${artifactId()} ${version} ${since} ${file}`;
export const comparisonFor = version =>
  comparisons.get(comparisonKey(version, version === viewer.version ? viewer.since : 0));

export const markedStage = () => {
  const c = viewer.panel === 'history' && viewer.marks && comparisonFor(viewer.version);
  return c && c.marked;
};
export const marksOf = c =>
  [...(c?.what?.edits || []), ...(c?.what?.pictures || [])]
    .map(e => e.mark)
    .filter(Boolean)
    .sort((a, b) => a - b);

export async function loadComparison(version, since = 0, file = viewer.file) {
  const key = comparisonKey(version, since, file);
  if (!comparisons.has(key)) {
    const query = new URLSearchParams({ ...(since && { since }), ...(file && { file }) });
    const result = await storeRequest(`/artifacts/${artifactId()}/versions/${version}/changes?${query}`);
    comparisons.set(key, result);
  }
  return comparisons.get(key);
}

export const brief = at => {
  const time = new Date(at);
  const d = (day(Date.now()) - day(time)) / DAY;
  return Date.now() - time < 6e4
    ? 'just now'
    : Date.now() - time < 36e5
      ? `${Math.round((Date.now() - time) / 6e4)} min ago`
      : d < 0.5
        ? clock(time)
        : d < 1.5
          ? 'Yesterday'
          : date(time);
};

// Navigation
// One entry for each page. Its state has a key, under which places.js keeps how far down one was, the page one came
// from, and how many steps back that is. A dialog has an entry of its own, which the next page takes over.
let made = 0;
const entry = more => ({ key: Date.now().toString(36) + '-' + ++made, ...more });
export const ensureEntry = () => history.state?.key || history.replaceState(entry(), '');
// Going back takes a moment. What is to be done then waits in `ui.closing`, and a new address takes its place. What runs
// in a frame can have made entries of its own, which use the steps up without a word: then it goes on by itself.
let arriving;
export function stepBack(steps, then) {
  ui.closing = then;
  history.go(-steps);
  arriving = setTimeout(arrive, 700);
}
export function arrive() {
  clearTimeout(arriving);
  const then = ui.closing;
  ui.closing = null;
  then?.();
}
/** Puts what is shown into the address. `same` changes the entry instead of making one. With `from` null the new entry
 * has nothing to go back to. */
export const writeAddress = (same, fromHistory, from) => {
  if (ui.closing) return void (ui.closing = () => writeAddress(same, fromHistory, from));
  const to = isArtifact(ui.open)
    ? artifactLink(viewer.artifact && viewer.version === viewer.artifact.latest ? 0 : viewer.version, viewer.file)
    : '/#' + (ui.open ? 'open=' + encodeURIComponent(ui.open) : ui.at);
  document.title = ui.open ? `${thing(ui.open).name} – LYNK` : 'LYNK';
  if (fromHistory || location.pathname + location.search + location.hash === to) return;
  const { dialog, ...state } = history.state || {};
  if (same && dialog) stepBack(1, () => writeAddress(same, fromHistory, from));
  else if (same) history.replaceState({ ...state, ...same }, '', to);
  else
    history[dialog ? 'replaceState' : 'pushState'](
      entry(from ? { from, steps: 1 } : from !== null && state.from && { from: state.from, steps: state.steps + 1 }),
      '',
      to
    );
};
export function readAddress() {
  const path = /^\/a\/([^/]+)(?:\/v\/(\d+))?\/?$/.exec(location.pathname);
  let hash;
  try {
    hash = decodeURIComponent(location.hash.slice(1));
  } catch {
    hash = '';
  }
  if (path) {
    return {
      open: 'art:' + path[1],
      version: +path[2] || 0,
      file: new URLSearchParams(location.search).get('file') || '',
    };
  }
  if (hash.startsWith('open=')) return { open: hash.slice(5), version: 0, file: '' };
  return { at: hash || 'home' };
}

export async function loadWaiting() {
  waiting = await storeRequest('/waiting');
}

// This module starts first, so the stream and the rest of the UI can load in parallel.
// Every message is a complete snapshot. If one arrived early, draw it as soon as the UI is ready.
let source, retry, initialVersion;
let lost;
let notify;

export function onSnapshot(render) {
  notify = render;
  if (snapshot) notify(null);
}

function listen() {
  clearTimeout(retry);
  if (document.hidden || (source && source.readyState !== EventSource.CLOSED)) return;
  const connection = document.getElementById('connection');
  source = new EventSource('/api/events');
  source.onmessage = event => {
    clearTimeout(lost);
    lost = 0;
    connection.textContent = '';
    const previous = snapshot;
    snapshot = prepare(JSON.parse(event.data));
    const version = snapshot.looks[snapshot.network.hub]?.version;
    initialVersion ||= version;
    if (version && version !== initialVersion) document.getElementById('updated').hidden = false;
    refreshArtifacts();
    notify?.(previous);
  };
  source.onerror = () => {
    lost ||= setTimeout(() => (connection.textContent = 'Connection lost. Trying again…'), 4000);
    if (source.readyState === EventSource.CLOSED) retry = setTimeout(listen, 5000);
  };
}

document.addEventListener('visibilitychange', () => {
  if (document.hidden) {
    clearTimeout(retry);
    source?.close();
  } else listen();
});

listen();

// Machine names can also be page names. Give each resource its own URL prefix.
let artifacts = {};
let revision;
let fetching = false;
function prepare(data) {
  const resources = { ...artifacts };
  const dgb = bytes => +(bytes / 1e9).toFixed(1);
  const gb = bytes => +(bytes / 2 ** 30).toFixed(1);
  for (const key of ['projects', 'sites', 'crons', 'hooks', 'tasks', 'posthog', 'runners', 'jobs', 'machines']) data[key] ||= [];
  for (const m of data.machines) {
    const look = data.looks[m.name];
    const parts = look?.parts || {};
    const facts = parts.machine || {};
    const watched = parts.watched || [];
    const down = watched.find(w => !w.ok && !w.hidden);
    const isDiskProblem = p => p.what === 'disk' || p.what === 'temporary folder' || p.what.startsWith('disk ');
    const shownProblems = parts.disk ? (facts.problems || []).filter(p => !isDiskProblem(p)) : (facts.problems || []);
    const problem = shownProblems[0] || (down && { what: down.name });
    const diskHot = Boolean(
      parts.disk?.disks?.some((d, i) =>
        d.level === 'emergency' ||
        d.level === 'tight' ||
        (d.mount !== '/tmp' && d.growth?.days_left != null && d.growth.days_left < (i > 0 ? 14 : 7))
      ) ||
      (!parts.disk && ((facts.disk > 0 && facts.disk_free <= Math.min(facts.disk / 10, 20e9)) || facts.problems?.some(p => p.what === 'disk')))
    );
    // prepare can run again on the same snapshot. Keep the policy separate from the report.
    if (!('diskSettings' in m)) m.diskSettings = m.disk || {};
    Object.assign(m, {
      disk: parts.disk || null,
      diskHot,
      id: 'machine:' + m.name,
      online: !!look && !look.away,
      always: m.always_on,
      parts,
      facts,
      watched,
      seen: Math.max(0, Date.parse(look?.at) / 1000) || 0, // year 1 is never
      version: look?.version,
      flag: (problem || diskHot) && ['Needs a look', problem ? problem.what : 'disk'],
      threads: facts.threads || [],
      usage: facts.memory && {
        busy: facts.busy,
        load: 0,
        cores: facts.cores,
        memory_gb: gb(facts.memory),
        memory_free_gb: gb(facts.mem_free),
        disk_gb: dgb(facts.disk),
        disk_free_gb: dgb(facts.disk_free),
      },
    });
    // Those that LYNK made are there also when they are off.
    for (const held of parts.simulators?.held || []) {
      const on = held.starting || held.x86sim || (held.adb && !held.off); // a Mac tells about its own below
      resources[`simulator:${m.name}:${held.name}`] = { name: held.name, type: 'simulator', machine: m.name, stopped: !on, can: on ? ['open'] : [], held };
    }
    for (const kind of ['running', 'stopped'])
      for (const server of parts.servers?.[kind] || []) {
        const type = server.kind === 'simulator' ? 'simulator' : 'server';
        const id = `${type}:${m.name}:${server.name}`;
        resources[id] = { ...resources[id], ...server, can: server.can || [], type, machine: m.name, stopped: kind === 'stopped' };
      }
  }
  for (const type of ['site', 'cron', 'hook', 'task', 'project'])
    for (const entry of data[type + 's']) {
      const state = data.looks[entry.on]?.parts?.[type + 's']?.[entry.name] || {};
      resources[type + ':' + entry.name] = { ...entry, type, state, machine: entry.on };
    }
  for (const h of data.hooks) {
    const x = resources['hook:' + h.name];
    const gateway = h.via && (h.via === 'domain' ? data.network.gateway : data.network.funnel?.on);
    const at = data.machines.find(m => m.name === gateway);
    x.problem = [
      x.state.problem,
      data.looks[h.on]?.parts?.['hook-gateway']?.private,
      gateway && (!at?.online ? `The gateway ${gateway} does not answer` :
        !('hook-gateway' in at.parts) ? `The gateway ${gateway} has not reported yet. It needs a LYNK with hooks` :
          at.parts['hook-gateway']?.[h.via]),
    ].filter(Boolean).join(' · ');
    x.received = data.machines.map(m => m.parts.received?.[h.id]).filter(Boolean);
    x.counted = data.machines.some(m => m.name === (gateway || h.on) && m.parts.received);
  }
  for (const w of data.looks[data.network.hub]?.parts?.work || [])
    resources['work:' + w.key] = { ...w, name: w.key, type: 'work' };
  for (const p of data.posthog) resources['posthog:' + p.name] = { ...p, type: 'posthog' };
  // The hub knows the jobs, each machine what runs there.
  const told = data.looks[data.network.hub]?.parts?.runners?.states || {};
  for (const { runner, dockerfile } of data.runners)
    resources['runner:' + runner.name] = {
      ...runner,
      dockerfile,
      type: 'runner',
      state: { ...told[runner.name], jobs: told[runner.name]?.jobs || [] },
      runs: data.machines.flatMap(m =>
        m.online ? (m.parts.runners?.runs || []).filter(r => r.runner === runner.name) : []
      ),
    };
  return { ...data, resources, doing: {}, now: revision };
}

async function refreshArtifacts() {
  if (fetching || !snapshot || document.hidden) return;
  fetching = true;
  try {
    const { now } = await storeRequest('/now');
    if (now === revision) return;
    const items = [];
    for (;;) {
      const result = await storeRequest('/artifacts?stage=1&limit=1000&offset=' + items.length);
      items.push(...result.artifacts);
      if (!result.artifacts.length || items.length >= result.total) break;
    }
    artifacts = {};
    for (const a of items) {
      const thumbnail = a.stage?.thumb || (a.stage?.how === 'image' && a.stage.src);
      artifacts['art:' + a.id] = {
        ...a,
        key: a.id,
        name: a.title,
        address: a.link,
        format: a.type,
        type: 'art',
        created: a.created_at,
        updated: a.updated_at,
        expires: a.expires_at,
        thumbnail,
        picture: !!thumbnail,
      };
    }
    revision = now;
    const previous = snapshot;
    snapshot = prepare(snapshot);
    notify?.(previous);
  } catch {
    // A store restart need not interrupt machine updates.
  } finally {
    fetching = false;
  }
}
setInterval(refreshArtifacts, 4000);
