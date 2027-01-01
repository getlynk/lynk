import { snapshot as s, ui, machine, thing, idsOf, sorted, ago, bytes, diskSize, many, newsFor, cap } from './data.js';
import { activity, awake, tile, meter, usageMeters } from './pages.js';
import { section, pageHeading, card, asks, nothing, overflow, tabs } from './parts.js';
import { $, $$, TICK, esc as e, split, toast, trouble, copyBox } from './dom.js';
import { icon } from './icons.js';
import { badDisk, hubCopy, issues, issueMarkup, failureAgent, failure, lasted, lastWords, stopped } from './issues.js';
import { simulators } from './simulators.js';
import { button, run, execute, line, group, time, files, route, address, markdown, words, link } from './controls.js';

const join = list => list.join('');
const go = (label, id) => `<button class="sb" data-go="${e(id)}">${e(label)}</button>`;
const head = pageHeading;
const owner = name => s.machines.find(m => m.name === name);
const away = name => (owner(name)?.online ? '' : ' · Away');
const opens = (attrs, title, more, end = '', bad = false) =>
  `<button class="resource" ${attrs}><span><b>${e(title)}</b><small>${e(more)}</small></span><span class="end ${bad ? 'warn' : ''} ${end.length > 14 ? 'long' : ''}">${e(end)}</span>${icon('chevron-right')}</button>`;
export const row = (id, ...rest) => opens(`data-go="${e(id)}" data-k="${e(id)}"`, ...rest);
const empty = nothing;
const create = (label, action) => button(label, action, '', 'btn k');
const alone = what =>
  s.machines.some(m => m.always) ? '' : `${what} need a machine that is always on.`;
const spent = t => {
  const ms = t.start && t.end ? Date.parse(t.end) - Date.parse(t.start) : NaN;
  return isNaN(ms) ? '' : ms < 1000 ? ms + ' ms' : (ms / 1000).toFixed(1) + ' s';
};
const siteRows = items =>
  join(
    items.map(x =>
      row(
        'site:' + x.name,
        x.name,
        address(x) + ' · ' + access(x) + ' · ' + (x.until ? 'Expires ' + time(x.until) : 'No expiry'),
        (x.state.disk_error ? 'Needs a look' : x.stopped ? 'Stopped' : cap(x.state.state || 'waiting')) + away(x.on),
        x.state.disk_error || (!x.stopped && ['failed', 'unhealthy'].includes(x.state.state))
      )
    )
  );
const access = x => (s.passwords[x.name] ? 'Password' : x.public ? 'Public' : 'Private');
const outcome = r => (r?.exit || r?.why ? 'Failed' : 'Done');
const reason = r => cap(r?.why || (r?.exit ? 'Error code ' + r.exit : 'done'));
const cronRows = items =>
  join(
    items.map(x => {
      const last = x.state.last?.[0];
      return row(
        'cron:' + x.name,
        x.name,
        (!x.paused && x.state.next ? 'Next ' + time(x.state.next) : words(x.when)) +
          ' · ' +
          x.on +
          away(x.on),
        x.state.problem ? 'Needs a look' : x.state.running ? 'Running' : x.paused ? 'Paused' : last ? outcome(last) + ' · ' + time(last.start) : 'No runs yet',
        !!x.state.problem || (!x.paused && !x.state.running && last && outcome(last) === 'Failed')
      );
    })
  );
const hookAccess = x => x.via === 'funnel' ? 'Public via Tailscale Funnel' : x.via ? 'Public' : 'Only the network';
const hookState = x => x.paused ? 'Stopped' : x.state.running ? 'Running' : x.state.waiting == null ? 'No report' : 'Ready';
const hookRows = items =>
  join(
    items.map(x => {
      const last = x.state.last?.[0];
      return row(
        'hook:' + x.name,
        x.name,
        [hookAccess(x), x.on + away(x.on), x.state.waiting > 0 && x.state.waiting + ' waiting'].filter(Boolean).join(' · '),
        x.problem ? 'Needs a look' : [hookState(x), last ? outcome(last) + ' · ' + time(last.start) : x.state.waiting != null && 'No runs yet'].filter(Boolean).join(' · '),
        !!x.problem || (!x.paused && last && outcome(last) === 'Failed')
      );
    })
  );
const jobState = j =>
  ({ succeeded: 'Done', failure: 'Failed', failed: 'Failed', cancelled: 'Stopped' })[j.result] ||
  (j.result ? cap(j.result) : 'Running');
// It can't take jobs, or one did not start.
const runnerProblem = x => {
  const failed = x.runs.find(r => r.state === 'failed' || r.problem);
  return x.state.problem || (!x.paused && failed ? failed.problem || 'It did not start on ' + failed.machine + '.' : '');
};
// Its state, and how many jobs it has.
const runnerNow = x => {
  const busy = x.runs.filter(r => r.state !== 'failed').length;
  const { listening, waiting } = x.state;
  const jobs = [busy && many(busy, 'job'), waiting && waiting + ' waiting'].filter(Boolean).join(' · ');
  return [runnerProblem(x) ? 'Needs a look' : x.paused ? 'Paused' : busy ? 'Running' : waiting ? 'Waiting' : listening ? 'Ready' : 'Connecting', jobs];
};
const runnerState = x => {
  const [state, jobs] = runnerNow(x);
  const last = x.state.jobs[0];
  if (state === 'Ready') return last ? jobState(last) + ' · ' + time(last.end) : 'No jobs yet';
  return state === 'Needs a look' || !jobs ? state : state === 'Waiting' ? many(x.state.waiting, 'job') + ' waiting' : state + ' · ' + jobs;
};
const runnerRows = items =>
  join(items.map(x => row('runner:' + x.name, x.name, x.repo + ' · runs-on: ' + x.label, runnerState(x), /^(Needs|Failed)/.test(runnerState(x)))));
const items = type => idsOf(type).map(thing);
// Apps of the computer, and what comes with a site or a project: nobody looks for them among the servers.
const beside = x =>
  /^(com\.apple|application)\./.test(x.name) ||
  x.name.startsWith('lynk-db-') ||
  s.sites.some(site => x.project === 'lynk-' + site.name) ||
  (x.kind === 'dev' && !x.project && /^\/(Users|home)\/[^/]+(\/\.t3\/device\/.*)?$/.test(x.dir));
const shortName = x => x.name.replace(/\.service$/, '').replace(/^application\.(.+?)(\.\d+)+$/, '$1');
const serverRow = x => {
  const ports = (x.ports || []).filter(p => !x.name.endsWith('-' + p));
  return row(
    `server:${x.machine}:${x.name}`,
    shortName(x),
    [x.machine, !x.name.includes(x.project) && x.project, ports.length && `Port${ports[1] ? 's' : ''} ${ports.join(', ')}`, !x.stopped && x.memory && bytes(x.memory)].filter(Boolean).join(' · '),
    !owner(x.machine)?.online ? 'Away' : x.stopped ? 'Stopped' : 'Running'
  );
};
function servers() {
  const all = items('server').sort((a, b) => (a.project || a.name).localeCompare(b.project || b.name) || a.name.localeCompare(b.name));
  const on = s.machines.map(m => m.name).filter(name => all.some(x => x.machine === name));
  if (!on.includes(ui.tab.servers)) ui.tab.servers = 'All';
  const here = all.filter(x => ui.tab.servers === 'All' || x.machine === ui.tab.servers);
  const main = here.filter(x => !beside(x));
  const rest = here.filter(beside);
  const kinds = [['Dev servers', 'dev'], ['Services', 'service'], ['Containers', 'container']];
  return (
    head('Servers') +
    (on.length > 1 ? tabs('servers', ['All', ...on]) : '') +
    join(kinds.map(([title, kind]) => section(title, join(main.filter(x => x.kind === kind && !x.stopped).map(serverRow))))) +
    section('Stopped', join(main.filter(x => x.stopped).map(serverRow))) +
    (rest.length ? `<details data-k="beside"><summary>Apps, databases and parts of sites (${rest.length})</summary>${join(rest.map(serverRow))}</details>` : '') +
    (here.length ? '' : empty('server', 'No servers', 'Servers appear here when they start.'))
  );
}
const move = (x, look) => button('Move', 'move', { type: x.type, name: x.name, machine: x.on || x.machine }, look);
const openLink = (url, label = 'Open') => link(url, label).replace('class="sb"', 'class="btn"');
const restMenu = (normal, destructive = []) => {
  const a = normal.filter(Boolean),
    b = destructive.filter(Boolean);
  return b.length ? (a.length ? [...a, '<hr>', ...b] : b) : a;
};
const remove = (noun, x) =>
  run('Remove', [noun, 'rm', x.name, ...(['cron', 'hook', 'site'].includes(noun) && !owner(x.on)?.online ? ['--gone'] : [])]);
/** The way back: to where one came from, or after a direct link to `page`. */
const back = page => {
  const { from, chosen } = history.state || {};
  if (split.matches && (!from || chosen || from === page || ui.at === page)) return ''; // the list is beside it
  const to = (!chosen && from) || page;
  return `<button class="back" data-back="${e(page)}">${icon('arrow-left')}<span class="cut">${e(thing(to)?.name || cap(to.split(':').pop()))}</span></button>`;
};
/** The top of every detail page: the way back, the name, at most two main actions, and the rest behind one button. */
const detail = (type, x, main = '', rest = []) =>
  back(type) +
  head(x.name, main + (rest.some(Boolean) ? overflow(...rest.filter(Boolean)) : ''));
const status = (state, text = '', warn = false) =>
  `<p class="status"><b class="${warn ? 'warn' : ''}">${e(state)}</b>${text ? `<span>${e(text)}</span>` : ''}</p>`;
const agentLine = x => {
  const agent = failureAgent(x.type + '/' + x.name);
  return agent ? line(agent.title, agent.why || [], agent.act) : '';
};
const toggle = (label, on, onArgv, offArgv) =>
  `<button type="button" class="sw" role="switch" aria-checked="${!!on}" aria-label="${e(label)}" data-toggle="${e(JSON.stringify({ on: onArgv, off: offArgv }))}">${TICK}</button>`;
const runRow = (outputArgs, state, bad, meta, more = '', end = '', actions = '') => {
  const body = `<button type="button" class="resource" data-action="output" data-value="${e(JSON.stringify(outputArgs))}"><span><b class="${bad ? 'warn' : ''}">${e(state)}</b><small>${e(meta)}</small>${more ? `<small>${e(more)}</small>` : ''}</span><span class="end">${e(end)}</span>${icon('chevron-right')}</button>`;
  return actions ? `<div class="run">${body}${actions}</div>` : body;
};
const changes = look => button('Change history', 'history', '', look);

document.addEventListener('click', async event => {
  const b = event.target.closest('button.sw[data-toggle]');
  if (!b || b.disabled) return;
  const was = b.getAttribute('aria-checked') === 'true';
  const next = !was;
  const { on, off } = JSON.parse(b.dataset.toggle);
  b.setAttribute('aria-checked', String(next));
  b.disabled = true;
  const result = await execute({ argv: next ? on : off });
  b.disabled = false;
  if (!result.ok) {
    b.setAttribute('aria-checked', String(was));
    trouble(b.getAttribute('aria-label') || 'Setting', result.text);
  } else toast('Saved');
});
const commandRows = () =>
  join(
    [...s.jobs]
      .reverse()
      .map(j =>
        opens(
          `data-action="replay" data-value="${e(JSON.stringify(j.id))}"`,
          'lynk ' + j.command,
          j.machine + ' · ' + time(j.started, undefined, true),
          j.exit == null ? 'Running' : j.exit ? 'Failed' : 'Done',
          !!j.exit
        )
      )
  );

const pending = m =>
  (m.facts.steps || []).filter(
    (step, i, steps) => !step.done && steps.findIndex(t => !t.done && t.name === step.name) === i
  );
const problems = m =>
  (m.facts.problems || []).filter(p =>
    !(m.disk && (p.what === 'disk' || p.what === 'temporary folder' || p.what.startsWith('disk '))) &&
    !tasks(m).some(t => t.name === p.what || (t.do && t.do === p.do))
  );

const needs = w => {
  const failed = (w.down || []).filter(v => v.service).length;
  const reported = (w.down || []).length - failed;
  if (w.ok) return `${w.running} of ${w.count} services running, nothing down`;
  return [failed && `${failed} of ${w.count} services down`, reported && `${reported} reported by the project`]
    .filter(Boolean)
    .join(', ');
};
const tasks = m => pending(m).filter(step => step.name !== 'always-on machine');

function guide(m) {
  const todo = tasks(m);
  if (!todo.length) return '';
  return section(
    'Finish setup on ' + e(m.name) + away(m.name),
    join(
      todo.map(step => {
        const why = [step.why, step.unattended ? 'Can run without prompting' : ''].filter(Boolean).join(' ');
        if (!step.command) return line(step.name, [why, step.do].filter(Boolean).join(' '));
        return `<div class="entry"><div><b>${e(step.name)}</b><small>${e(why)}</small>${copyBox(step.name + ' instructions', step.command)}</div></div>`;
      })
    ) +
      (m.online && todo.some(step => step.unattended)
        ? `<div class="tools">${run('Run automatic steps', ['machine', 'setup', '--yes'], m.name, undefined, 'btn')}</div>`
        : '')
  );
}

// A suggestion has a button when one can do it.
function suggestion(command) {
  const [, noun, verb, name] = command.split(' ');
  if (/ join \S+$/.test(command)) return go('Add a machine', 'add');
  if (noun === 'site' && verb === 'backup') return button('Set up', 'backup', name);
  if (noun === 'admin' && verb === 'notify') return button('Configure', 'notify');
  if (noun === 'machine') return join(s.machines.filter(m => m.online && !m.always).map(m => go('Open ' + m.name, m.id)));
  return '';
}
const upNext = () =>
  section('Next', join((s.next || []).map(n => {
    const does = suggestion(n.command);
    // The machines that could stay on are the ones behind the buttons.
    if (does && / machine set \S+ --always-on /.test(n.command)) return line('Turn on “Always on” for a machine that can stay awake', [], does);
    return line(does ? n.why.replace('Run this on another', 'Add another') : n.why, does ? [] : n.command, does);
  })));

function home() {
  // Only a network that can't work yet, or is new, starts with setup. What is unfinished later is one line among the rest.
  const unused = !['site', 'cron', 'hook'].some(kind => idsOf(kind).length);
  const missing = !s.machines.some(m => m.always) || (s.machines.length < 2 && unused && s.machines.some(m => tasks(m).length));
  const found = issues();
  const told = found.length ? `<div class="issues">${join(found.map(issueMarkup))}</div>` : '';
  if (missing) return firstStep() + setup() + told + upNext();
  const arts = sorted(idsOf('art')),
    fresh = arts.filter(newsFor);
  return (
    head(!found.length ? 'Everything is running well' : found.length === 1 ? 'One thing needs a look' : found.length + ' things need a look') +
    told +
    upNext() +
    `<div class="tiles">${join(s.machines.map(tile))}</div>` +
    section('Being worked on', asks()) +
    section(
      fresh.length ? 'New for you' : 'Latest artifacts',
      arts.length ? `<div class="grid">${join((fresh.length ? fresh : arts).slice(0, 3).map(card))}</div>` : '',
      'artifacts'
    ) +
    section('Sites', siteRows(items('site').slice(0, 5)), 'sites') +
    section('Crons', cronRows(items('cron').slice(0, 5)), 'crons') +
    section('Hooks', hookRows(items('hook').slice(0, 5)), 'hooks')
  );
}

const needsLink = m => !m.t3 || !m.facts.t3?.running || m.facts.problems?.some(p => p.what?.startsWith('T3 link'));
const t3Rows = () =>
  join(
    s.machines.map(m =>
      m.online && needsLink(m)
        ? `<div class="entry"><div><b>${e(m.name)}</b><small class="warn">Needs a look · Check T3 Code connection</small></div>${group(run('Check ' + m.name, ['machine', 'doctor', m.name, '--fix']))}</div>`
        : row(m.id, m.name, m.online ? 'T3 Code linked' : 'Not answering', awake(m), !!m.flag)
    )
  );
const notifyChannels = n =>
  [n.notify.t3 !== false && 'T3 Code', s.channels?.ntfy && 'ntfy', s.channels?.webhook && 'Webhook']
    .filter(Boolean)
    .join(' · ') || 'No channels set';
const telemetryRow = n =>
  line(
    'Anonymous counts',
    'Share anonymous daily counts. Names, commands and files stay private.',
    toggle('Anonymous counts', n.telemetry !== false, ['admin', 'telemetry', 'on'], ['admin', 'telemetry', 'off'])
  );
const failureAgentRow = n =>
  line(
    'Failure agent',
    'Investigate failures automatically.',
    toggle('Failure agent', !n.agents.off, ['admin', 'notify', '--agent', 'default'], ['admin', 'notify', '--agent', 'none'])
  );

// What a new network has to do first, and the button for it.
function firstStep() {
  const n = s.network;
  const missing = s.machines.filter(m => m.online && needsLink(m));
  const awake = s.machines.some(m => m.always);
  const target = !awake
    ? owner(n.hub)
    : s.machines.find(m => m.online && pending(m).length) || missing[0] || s.machines.find(m => !m.t3);
  const next = !awake
    ? 'Choose a machine that stays awake so scheduled work can run.'
    : 'Finish the checks below.';
  return (
    head('Set up ' + n.name, target ? `<button class="btn k" data-go="${e(target.id)}">Open ${e(target.name)}</button>` : '') +
    '<p>' + next + '</p>' +
    join(s.machines.map(guide))
  );
}
function setup() {
  const n = s.network;
  return (
    section('T3 Code', t3Rows()) +
    section(
      'Preferences',
      line('Notifications', notifyChannels(n), button('Configure', 'notify') + run('Send a test', ['admin', 'notify', '--test'])) +
        line('Public domain', n.domain || 'Optional. Give public sites and hooks an address.', button('Set up', 'domain')) +
        telemetryRow(n) +
        failureAgentRow(n)
    )
  );
}

function settings() {
  const n = s.network;
  return (
    head('Settings', changes('btn')) +
    section(
      'Network',
      line('Network name', n.name + ' · ' + (n.zone || 'Local time'), run('Network status', ['admin', 'status'])) +
        line('Hub', 'Runs on ' + n.hub, button('Move hub', 'hub')) +
        line(
          'Backup',
          n.backup ? [n.backup, hubCopy().why].filter(Boolean) : ('None yet. ' + hubCopy().why).trim(),
          hubCopy().act + (s.machines.length > 1 ? run('Backup status', ['admin', 'backup', '--status']) : '')
        ) +
        line('Public domain', n.domain || 'Optional. Give public sites and hooks an address.', button(n.domain ? 'Change' : 'Set up', 'domain')) +
        line('Machines', many(s.machines.length, 'machine'), go('Add a machine', 'add'))
    ) +
    section('T3 Code', t3Rows()) +
    section(
      'Notifications',
      line('Channels', notifyChannels(n), button('Configure', 'notify') + run('Send a test', ['admin', 'notify', '--test']))
    ) +
    section(
      'Agents',
      failureAgentRow(n) +
        line(
          'Models',
          [n.agents.diagnose, n.agents.repair, n.agents.notice].filter(Boolean).join(' · ') || 'Use the defaults',
          button('Choose models', 'agent') + run('Check agents', ['admin', 'agents', '--check'])
        )
    ) +
    section(
      'PostHog',
      join(s.posthog.map(p =>
        `<div id="posthog:${e(p.name)}">` +
        line(p.name, p.host + ' · Project ' + p.project, run('Check', ['posthog', 'show', p.name]) + overflow(remove('posthog', p))) +
        '</div>'
      )) +
        line('Connect a project', 'Ask PostHog from any machine in this network.', button('Add connection', 'posthog'))
    ) +
    section('Privacy', telemetryRow(n)) +
    // Only Safari on an iPhone or iPad has `standalone`, and it is true in the app itself.
    (navigator.maxTouchPoints && navigator.standalone === false
      ? section('This device', line('LYNK on the Home Screen', 'In Safari, open the menu beside the address, tap Share, then Add to Home Screen. LYNK then opens without Safari’s bars.'))
      : '') +
    section(
      'Updates',
      line(
        'LYNK',
        owner(n.hub)?.version,
        run('Update all', ['admin', 'update', '--all']) + button('Go back', 'run', { argv: ['admin', 'update', '--all', '--back'], title: 'to the LYNK before this one' })
      )
    )
  );
}
function add() {
  // From GitHub, not from here: a new computer may not be on the tailnet yet, and the setup brings it there.
  const cmd =
    'curl -fsSL https://github.com/getlynk/lynk/releases/latest/download/install | sh -s -- join ' +
    new URL(s.origin).hostname;
  return (
    head('Add a machine') +
    `<p>Run this in a terminal on the new Mac or Linux machine. It installs LYNK and asks you to sign in to Tailscale and T3 Code if needed.</p>
 ${copyBox('command', cmd)}
 <p role="status" id="joining" data-keep>Waiting for a new machine…</p><div id="join-steps" data-keep></div>` +
    section(
      'Connected machines',
      join(
        s.machines.map(m =>
          row(
            m.id,
            m.name,
            m.online ? (m.t3 ? 'T3 Code linked' : 'Waiting for T3 Code') : 'Waiting for a report',
            awake(m),
            !!m.flag
          )
        )
      )
    )
  );
}

const groups = {
  sites: 'Sites',
  crons: 'Crons and hooks',
  databases: 'Databases',
  runners: 'GitHub jobs',
  heavy: 'Heavy work',
  ios: 'iOS builds',
  android: 'Android builds and simulators',
  backup: 'Backup',
};
// Short description for each use. Automatic rules are explained once above the list.
const purposes = {
  sites: 'Websites and apps',
  crons: 'Scheduled and triggered commands',
  databases: 'Local database copies',
  runners: 'GitHub Actions jobs',
  heavy: 'Long builds, installs and tests',
  ios: 'Macs with Xcode',
  android: 'The Android tools',
  backup: 'Second copy of hub data',
};
const policies = { auto: 'Automatic', allow: 'Allow', prefer: 'Prefer', deny: 'Never' };
function placement(fit, set) {
  if (!fit) return 'Waiting for a report';
  if (fit.use) return { allow: 'On · Allowed', prefer: 'On · First choice' }[set] || 'On';
  if (set === 'deny') return 'Off · Never';
  const missing = {
    'needs docker': 'Docker missing',
    'needs xcode': 'Xcode missing',
    'needs simulators': 'No simulators',
    'needs android': 'Android tools missing',
  }[fit.why.split('.')[0]];
  return 'Off · ' + (missing || 'Not always on');
}
const facts = list =>
  `<dl class="facts">${Object.entries(list)
    .filter(([, v]) => v)
    .map(([k, v]) => `<div${/^https?:\/\//.test(v) ? ' class="full"' : ''}><dt>${e(k)}</dt><dd>${e(v)}</dd></div>`)
    .join('')}</dl>`;
function usedFor(f) {
  if (!f.groups) return 'This machine has not reported yet.';
  const on = s.groups.filter(g => f.groups[g]?.use).map(g => (/^(android|runners)$/.test(g) ? groups[g] : (groups[g] || g).replace(/^[A-Z](?![A-Z])/, x => x.toLowerCase())));
  return on.length ? 'Now on for ' + on.join(', ').replace(/, ([^,]*)$/, ' and $1') + '.' : 'Now it gets no work by itself.';
}
const primaryDisk = m => m.disk?.disks?.[0] || { total: m.facts.disk, free: m.facts.disk_free };
const diskSummary = m => {
  const { total, free } = primaryDisk(m);
  return total && free != null ? `${diskSize(free)} free of ${diskSize(total)}` : 'No measurement yet';
};
const diskTime = t => t && !t.startsWith('0001') ? time(t) : '—';
const hot = level => level === 'emergency' || level === 'tight';
const diskStatus = m => {
  if (!m.online) return 'Away';
  const level = ['emergency', 'tight', 'watch'].find(l => m.disk?.disks?.some(d => d.level === l));
  return level ? cap(level) : m.diskHot ? 'Tight' : m.disk?.warning ? 'Watch' : 'Ready';
};
function disks() {
  return head('Disks') + (join(s.machines.map(m => {
    const days = m.disk?.growth?.days_left;
    const info = [primaryDisk(m).mount, diskSummary(m), days != null && many(days, 'day') + ' to floor',
      'Last clean ' + diskTime(m.disk?.last)].filter(Boolean).join(' · ');
    return row('disk:' + m.name, m.name, info, diskStatus(m), m.diskHot);
  })) || empty('hard-drive', 'No disks', 'Disk reports appear when machines connect.'));
}
const change = n => (n < 0 ? '−' : n > 0 ? '+' : '') + diskSize(Math.abs(n));
function freeHistory(daily) {
  if (!(daily?.length > 1)) return '';
  const values = daily.slice(-28);
  const min = Math.min(...values), max = Math.max(...values);
  const points = values.map((v, i) =>
    `${400 * i / (values.length - 1)},${max === min ? 40 : 76 - 72 * (v - min) / (max - min)}`
  ).join(' ');
  const range = `Low ${diskSize(min)} · High ${diskSize(max)}`;
  return section('Free space · last ' + many(values.length, 'day'),
    `<svg role="img" aria-label="Daily free space. ${range}. Latest ${diskSize(values.at(-1))}." viewBox="0 0 400 80" width="100%" height="96" preserveAspectRatio="none">
      <path d="M0 4H400M0 76H400" stroke="var(--line)" />
      <polyline fill="none" stroke="currentColor" stroke-width="2" vector-effect="non-scaling-stroke" points="${points}" />
    </svg><small>${range}</small>`);
}
const categoryName = key => ({
  'cannot-look-inside': 'Could not see', docker: 'Docker', xcode: 'Xcode',
})[key] || cap(key.replaceAll('-', ' '));
function breakdown(d, primary) {
  if (!d.breakdown?.length) return '';
  const rows = [...d.breakdown];
  const shared = primary.shared || 0;
  // Shared blocks appear in more than one category. A compact report can omit smaller categories.
  const measured = rows.reduce((n, c) => n + c.bytes, 0);
  const total = Math.max(measured, (primary.used || 0) + shared);
  if (total > measured) rows.push({ category: 'other', bytes: total - measured });
  const body = join(rows.map(c => line(categoryName(c.category), diskSize(c.bytes)) + meter(c.bytes / (total || 1), false, 0))) +
    (shared ? line('Shared copies', change(-shared) + ' · Counted more than once above') : '');
  return section('What uses space', body);
}
function diskSettings(m) {
  const d = m.diskSettings;
  const keep = m.keep || [];
  const auto = d.auto !== 'off' && !keep.includes('all');
  const limits = [
    d.floor_gb && 'Floor ' + d.floor_gb + ' GB',
    d.warn_gb && 'Warn below ' + d.warn_gb + ' GB',
    d.warm_days && 'Keep recent caches for ' + many(d.warm_days, 'day'),
    d.freeze?.length && 'Pause ' + d.freeze.join(', '),
    d.mounts?.length && 'Extra disks ' + d.mounts.join(', '),
  ].filter(Boolean);
  return section('Settings',
    line('Nightly cleanup', keep.includes('all') ? 'Remove “all” from kept items to allow cleanup.' : 'Remove safe items each night, and sooner if space gets tight. On shared machines without an owner, emergencies also include moderate items.',
      toggle('Nightly cleanup', auto, ['disk', 'set', m.name, '--auto', 'safe'], ['disk', 'set', m.name, '--auto', 'off'])) +
    line('Unused Docker images', 'Include unused tagged images in moderate cleanup.',
      toggle('Unused Docker images', m.all_images, ['disk', 'set', m.name, '--all-images', 'yes'], ['disk', 'set', m.name, '--all-images', 'no'])) +
    line('Kept items', keep.join(', ') || 'Default', button('Edit', 'diskSettings', m.name)) +
    (limits.length ? line('Limits and pauses', limits) : ''));
}
function diskPage(m) {
  const d = m.disk;
  const primary = primaryDisk(m);
  const actions = run('Preview', ['disk', 'clean', '--dry-run'], m.name, undefined, 'btn') +
    run('Clean up', ['disk', 'clean'], m.name, undefined, 'btn') +
    button('Configure', 'diskSettings', m.name, 'btn') +
    overflow(
      run('Measure now', ['disk', 'show', m.name, '--scan']),
      run('Moderate preview', ['disk', 'clean', '--tier', 'moderate', '--dry-run'], m.name),
      run('Send an agent', ['disk', 'fix', m.name])
    );
  const top = back('disks') +
    head(m.name + ' · Disk', d ? actions : '') +
    status(diskStatus(m), d?.warning, m.diskHot || !!d?.warning);
  if (!d) return top + line(diskSummary(m), 'Update LYNK on ' + m.name + ' to see the disk report.', go('Machine', m.id));
  const g = d.growth;
  return top + facts({
    Free: primary.free != null ? diskSize(primary.free) : '—',
    Total: primary.total ? diskSize(primary.total) : '—',
    Reserved: primary.reserved != null ? diskSize(primary.reserved) : '—',
    '7-day growth': g?.d7 != null ? change(g.d7) + '/day' : '—',
    '1-day growth': g?.d1 != null ? change(g.d1) + '/day' : '—',
    'Days to floor': g?.days_left != null ? String(g.days_left) : '—',
    'Last clean': diskTime(d.last),
    'Next clean': diskTime(d.next),
  }) +
    section('Disks', join((d.disks || []).map((x, i) => {
      const days = x.mount !== '/tmp' ? x.growth?.days_left : null;
      const limit = i > 0 ? 14 : 7;
      const warn = hot(x.level) || (days != null && days < limit);
      const detail = [
        `${diskSize(x.free)} free of ${diskSize(x.total)}`,
        `${diskSize(x.reserved || 0)} reserved`,
        i > 0 && days != null && `${days} days to floor`,
        cap(x.level || 'unknown'),
      ].filter(Boolean).join(' · ');
      return line(x.mount, detail, '', warn) +
        meter(x.total ? 1 - x.free / x.total : 0, warn);
    }))) +
    freeHistory(d.daily) +
    breakdown(d, primary) +
    section('Growing lately', join((d.growers || []).map(c => line(categoryName(c.category), change(c.delta))))) +
    diskSettings(m);
}
function machinePage(m) {
  const f = m.facts;
  const probs = problems(m);
  const todo = tasks(m);
  const downWatched = m.watched.some(w => !w.ok);
  const state = !m.online
    ? status('Away', m.seen ? 'Last seen ' + ago(m.seen * 1000) : 'Not heard from yet', !!m.always)
    : m.flag || probs.length || todo.length
      ? status(
          'Needs a look',
          probs[0]?.what ||
            (downWatched ? 'A watched service needs attention below.' : m.flag?.[1] || many(todo.length, 'setup step') + ' left'),
          true
        )
      : status('Ready');
  const watchedSection = section(
    'Watched services',
    join(
      m.watched.flatMap(w => {
        const agent = !w.ok && failureAgent('watch/' + m.name + '/' + w.name);
        const state = agent && [agent.title, agent.why].filter(Boolean).join(' · ');
        const mute = w.hidden
          ? run('Unmute', ['machine', 'watch', 'unhide', w.name], m.name)
          : run('Mute', ['machine', 'watch', 'hide', w.name], m.name);
        return [
          line(w.name, [needs(w), state].filter(Boolean), w.ok ? '' : (agent?.act || '') + mute),
          ...(w.down || []).map(v =>
            line(
              v.name,
              [stopped(v.what), v.detail, 'Since ' + time(v.since)].filter(Boolean).join(' · '),
              v.service
                ? run('Logs', ['machine', 'watch', 'logs', v.name], m.name) +
                    run('Run again', ['machine', 'watch', 'run', v.name], m.name)
                : '',
              true
            )
          ),
        ];
      })
    )
  );
  const mainActions =
    run('Check', ['machine', 'doctor', m.name], undefined, undefined, 'btn') +
    button('Configure', 'machineSettings', m.name, 'btn');
  const moreActions = restMenu(
    [
      run('Update', ['admin', 'update'], m.name),
    ],
    [m.name !== s.network.hub ? remove('machine', m) : '']
  );
  return (
    back('machines') +
    head(m.name, mainActions + (moreActions.length ? overflow(...moreActions) : '')) +
    state +
    facts({
      Computer: [f.model, f.processor || f.arch].filter(Boolean).join(', '),
      System: f.system,
      Power: f.battery ? (f.unplugged ? 'On battery' : 'Plugged in') : '',
      'Running since': f.since ? time(f.since) : '',
      Address: m.host,
    }) +
    usageMeters(m) +
    guide(m) +
    section(
      'Needs a look',
      join(
        probs.map(p => line(p.what, p.do, p.fix ? run('Fix', ['machine', 'doctor', m.name, '--fix']) : ''))
      )
    ) +
    (downWatched ? watchedSection : '') +
    section(
      'Settings',
      line(
        'Always on',
        m.always
          ? 'Relied on day and night; notifies you when it goes away.'
          : 'May sleep; Automatic skips work that must not wait.',
        toggle('Always on', m.always, ['machine', 'set', m.name, '--always-on', 'on'], ['machine', 'set', m.name, '--always-on', 'off'])
      ) +
        line('Disk space', diskSummary(m), go('Disk', 'disk:' + m.name)) +
        line('Note for agents', m.about || 'No note', button('Edit', 'note', m.name))
    ) +
    section(
      'What it is used for',
      `<p>${e(usedFor(f))} Automatic picks machines that are always on and have the tools. Allow and Prefer also use one that sleeps. Never keeps new work away.</p>` +
        join(
          s.groups.map(g => {
            const fit = f.groups?.[g],
              v = m.groups?.[g] || fit?.set || 'auto';
            return line(
              groups[g] || g,
              [purposes[g], placement(fit, v)].filter(Boolean).join(' · '),
              `<select aria-label="${e(groups[g] || g)}" data-group="${e(g)}" data-machine="${e(m.name)}">${join(Object.entries(policies).map(([k, title]) => `<option value="${k}" ${k === v ? 'selected' : ''}>${title}</option>`))}</select>`
            );
          })
        )
    ) +
    (!downWatched ? watchedSection : '') +
    section('Threads', join(m.threads.map(t => line(t.title, time(t.since), link(t.link))))) +
    section('Checks', join(Object.entries(f.checks || {}).map(([k, v]) => line(k, v.text || time(v.last))))) +
    section(
      'Programs',
      join((f.programs || []).map(x => line(x.name, bytes(x.memory) + ' · ' + Math.round(x.busy * 100) + '% CPU')))
    ) +
    section(
      'Tools',
      join(
        Object.entries(f.tools || {}).map(([k, v]) =>
          line(k, v.ok ? v.version || 'Installed' : cap(v.why || 'Missing'))
        )
      )
    ) +
    section('LYNK', line(m.version || 'Unknown version', m.address))
  );
}
function runnerPage(x) {
  const c = (label, verb, ...a) => run(label, ['runner', verb, x.name, ...a]);
  const { why, jobs } = x.state;
  const [now, counts] = runnerNow(x);
  const size = [x.cores && x.cores + ' cores', x.memory && x.memory + ' GB memory'].filter(Boolean).join(', ');
  const took = j => (j.start && j.end ? Math.round((Date.parse(j.end) - Date.parse(j.start)) / 1000) + ' s' : '');
  const state =
    now === 'Needs a look'
      ? status(now, runnerProblem(x), true)
      : now === 'Connecting'
        ? status(now, 'GitHub has not answered yet.')
        : now === 'Ready'
          ? status(now, jobs[0] ? 'Last job ' + jobState(jobs[0]).toLowerCase() + ' ' + time(jobs[0].end) : 'No jobs yet.')
          : status(now, [now === 'Waiting' ? many(x.state.waiting, 'job') : counts, / is the limit$/.test(why) ? '' : why].filter(Boolean).join(' · '));
  return (
    detail(
      'runners',
      x,
      button('Edit', 'runner', x.name, 'btn'),
      restMenu(
        [
          c(x.paused ? 'Resume' : 'Pause', x.paused ? 'start' : 'stop'),
          link('https://github.com/' + x.repo, 'Open on GitHub'),
          changes(),
        ],
        [c('Remove', 'rm')]
      )
    ) +
    state +
    agentLine(x) +
    facts({
      Repository: x.repo,
      Machines: x.on?.join(', ') || 'Any machine with room',
      Limit: 'At most ' + x.most + ' at once',
    }) +
    section(
      'Jobs',
      join([
        // A runner that prepares, or did not start, has no job yet.
        ...x.runs
          .filter(r => !jobs.some(j => j.run === r.id))
          .map(r => {
            const st = r.state === 'failed' ? 'Failed' : r.state === 'preparing' ? 'Waiting' : 'Running';
            const detailText = r.problem || (r.state === 'preparing' ? 'Preparing' : 'Waiting for its job');
            return `<div class="entry"><div><b class="${r.state === 'failed' ? 'warn' : ''}">${e(st)}</b><small>${e([r.machine, time(r.since), detailText].filter(Boolean).join(' · '))}</small></div></div>`;
          }),
        ...jobs.map(j => {
          const st = jobState(j);
          const bad = st === 'Failed';
          const meta = [time(j.start), took(j)].filter(Boolean).join(' · ');
          const more = [j.workflow, j.name, x.repo === j.repo ? '' : j.repo].filter(Boolean).join(' · ');
          if (j.run && j.machine) {
            return runRow(
              ['runner', x.name, j.run],
              st,
              bad,
              meta,
              more,
              j.machine,
              j.link ? overflow(link(j.link, 'Open on GitHub')) : ''
            );
          }
          return `<div class="entry"><div><b class="${bad ? 'warn' : ''}">${e(st)}</b><small>${e(meta)}</small>${more ? `<small>${e(more)}</small>` : ''}</div>${j.link ? group(link(j.link, 'Open on GitHub')) : ''}</div>`;
        }),
      ]) || line('No jobs yet', 'They appear here when a workflow asks for ' + x.label + '.')
    ) +
    section(
      'Use it',
      line(
        'runs-on: ' + x.label,
        'Write this in a workflow, .github/workflows/NAME.yml, in ' +
          (x.repo.includes('/') ? 'this repository.' : 'any private repository of ' + x.repo + '.')
      )
    ) +
    section(
      'Settings',
      facts({
        Environment: x.system === 'mac' ? 'Right on a Mac, as you' : 'Fresh Linux container for every job',
        Architecture: x.arch,
        Size: x.system === 'mac' ? '' : size,
        Docker: x.system !== 'mac' && (x.no_docker || x.public) ? 'Disabled' : '',
        'Public repos': x.public ? 'Allowed' : '',
      })
    ) +
    (x.dockerfile ? section('Its own tools', '<pre class="output">' + e(x.dockerfile) + '</pre>') : '')
  );
}
function cronPage(x) {
  const c = (label, verb, look) => run(label, ['cron', verb, x.name], undefined, undefined, look);
  const last = x.state.last?.[0];
  const state = x.state.problem
    ? status('Needs a look', x.state.problem, true)
    : x.paused
      ? status('Paused')
      : x.state.running
        ? status('Running', 'Started ' + time(x.state.running.start))
        : !owner(x.on)?.online
          ? status('Away', x.on + ' does not answer.', true)
          : last && outcome(last) === 'Failed'
            ? status('Needs a look', 'The last run failed. ' + failure(last), true)
            : status('Ready');
  return (
    detail(
      'crons',
      x,
      c('Run now', 'run', 'btn') + button('Edit', 'cron', x.name, 'btn'),
      restMenu(
        [
          c(x.paused ? 'Resume' : 'Pause', x.paused ? 'start' : 'stop'),
          button('Duplicate', 'duplicate', x.name),
          move(x),
          changes(),
        ],
        [remove('cron', x)]
      )
    ) +
    state +
    agentLine(x) +
    facts({
      Schedule: words(x.when),
      'Next run': x.paused ? 'Paused' : x.state.next ? time(x.state.next) : '',
      'Time zone': x.zone,
      Machine: x.on + away(x.on),
      Project: x.project,
      Folder: x.dir,
    }) +
    section(
      'Runs',
      join(
        [x.state.running, ...(x.state.last || [])]
          .filter(Boolean)
          .map(r => {
            const st = r.end ? outcome(r) : 'Running';
            const bad = !!r.end && st === 'Failed';
            const dur = r.duration ? lasted(r.duration) : '';
            const meta = [time(r.start), dur, bad ? reason(r) : ''].filter(Boolean).join(' · ');
            const agent = owner(x.on)?.parts.agents?.find(a => a.key === 'cron/' + x.name && a.run === r.id);
            return runRow(
              ['cron', x.name, r.id], st, bad, meta, bad ? lastWords(r) : r.tail || '', r.by ? cap(r.by) : '',
              agent?.link ? overflow(link(agent.link, 'Open in T3')) : ''
            );
          })
      ) || line('No runs yet', 'Output will appear here.')
    ) +
    section('Command', `<pre>${e(x.command)}</pre>`) +
    (x.readme ? section('Readme', markdown(x.readme)) : '') +
    section(
      'Settings',
      facts({
        'Time limit': x.timeout,
        'Missed runs': x.missed === 'run' ? 'Run once when back' : 'Skip',
        'On failure': { nothing: 'Do nothing', fix: 'Let an agent fix it' }[x.on_fail] || 'Let an agent explain it',
      })
    )
  );
}

function received(x) {
  if (!x.counted && !x.received.length) return line('Waiting', 'The machine that answers for this hook has not told what it refused.');
  // The private listener and the public gateway may be on different machines.
  const latest = key => x.received.filter(r => r[key]).sort((a, b) => Date.parse(b[key]) - Date.parse(a[key]))[0];
  const count = (key, label) => {
    const n = x.received.reduce((sum, r) => sum + r[key], 0);
    const last = latest('Last' + key);
    return line(n + ' ' + label, last ? time(last['Last' + key]) + ' · ' + last['Why' + key] : '');
  };
  const ping = latest('LastPing')?.LastPing;
  return count('Refused', 'refused') + count('Left', 'left out') +
    (ping || x.verify === 'github' ? line('Last ping', time(ping) || 'No ping yet') : '');
}

function hookPage(x) {
  const c = (label, verb, ...args) => run(label, ['hook', verb, x.name, ...args]);
  const url = s.hookAddresses[x.name];
  const { waiting, running, last } = x.state;
  const state = x.problem
    ? status('Needs a look', x.problem, true)
    : x.paused
      ? status('Stopped', 'Start to accept deliveries and run what waits.')
      : running
        ? status('Running', waiting ? waiting + ' waiting' : '')
        : waiting == null
          ? status('Waiting', x.on + ' has not reported yet.')
          : !owner(x.on)?.online
            ? status('Away', x.on + ' does not answer.', true)
            : status('Ready', waiting ? waiting + ' waiting' : '');
  const mainActions =
    (x.paused
      ? run('Start', ['hook', 'start', x.name], undefined, undefined, 'btn')
      : button('Run now', 'hookRun', x.name, 'btn')) + button('Edit', 'hook', x.name, 'btn');
  return (
    detail(
      'hooks',
      x,
      mainActions,
      restMenu(
        [
          `<button type="button" class="sb" data-copy="${e(url)}">Copy address</button>`,
          !x.paused && x.state.problem ? c('Start', 'start') : '',
          !x.paused ? c('Stop', 'stop') : '',
          x.via ? c('Make private', 'private') : c('Make public', 'public'),
          x.via === 'funnel' && s.network.domain ? c('Use domain', 'public') : '',
          move(x),
          button('New secret', 'hookSecret', x.name),
          changes(),
        ],
        [remove('hook', x)]
      )
    ) +
    state +
    agentLine(x) +
    facts({
      Address: url,
      Access: hookAccess(x),
      Verification: s.proofs[x.verify],
      Machine: x.on + away(x.on),
      Queue: x.queue === 'latest' ? 'Keep only the newest waiting' : 'Run every delivery',
      Waiting: waiting != null ? String(waiting) : '',
    }) +
    section(
      'Runs',
      join(
        [running, ...(last || [])]
          .filter(Boolean)
          .map(r => {
            const st = r.end ? outcome(r) : 'Running';
            const bad = !!r.end && st === 'Failed';
            const meta = [time(r.start), spent(r), bad ? reason(r) : ''].filter(Boolean).join(' · ');
            const end = [r.via ? cap(r.via) : 'Network', r.try > 1 && 'Try ' + r.try].filter(Boolean).join(' · ');
            const actions = overflow(
              button('What arrived', 'delivery', [x.name, r.id]),
              x.paused ? '' : c('Repeat', 'run', '--id', r.id)
            );
            return runRow(['hook', x.name, r.id], st, bad, meta, r.delivery || '', end, actions);
          })
      ) || (waiting == null ? line('Waiting', x.on + ' has not told about its runs.') : line('No runs yet', 'Deliveries and output will appear here.'))
    ) +
    section('Command', `<pre>${e(x.command)}</pre>` + (x.only?.length ? line('Filters', x.only) : '')) +
    (x.readme ? section('Readme', markdown(x.readme)) : '') +
    section(
      'Settings',
      facts({
        Project: x.project,
        Folder: x.dir,
        'Time limit': x.timeout,
        'On failure': x.on_fail === 'nothing' ? 'Do nothing' : 'Notify me',
      })
    ) +
    section('At the gateway, since it started', received(x))
  );
}

const taskProblem = x => (s.fixes || []).some(f => f.code === 'task_problem' && f.command.split(' ').at(-1) === x.name);
const taskRows = items =>
  join(items.map(x =>
    row('task:' + x.name, x.name, [x.kind === 'agent' ? 'Full agent' : 'Locked text', ...(x.sites || [])].join(' · '),
      x.paused ? 'Stopped' : taskProblem(x) ? 'Needs a look' : 'Ready', !x.paused && taskProblem(x))
  ));

function taskPage(x) {
  const recent = (s.looks[s.network.hub]?.parts?.tasks || []).filter(r => r.task === x.name);
  const mainActions =
    (x.paused
      ? run('Start', ['task', 'start', x.name], undefined, undefined, 'btn')
      : button('Try it out', 'taskRun', x.name, 'btn')) + button('Edit', 'task', x.name, 'btn');
  return (
    detail(
      'tasks',
      x,
      mainActions,
      restMenu([!x.paused ? run('Stop', ['task', 'stop', x.name]) : ''], [remove('task', x)])
    ) +
    (x.paused ? status('Stopped') : taskProblem(x) ? status('Needs a look', 'A request below is without an answer.', true) : status('Ready')) +
    facts({
      Kind: x.kind === 'agent' ? 'Full agent' : 'Locked text',
      Project: x.kind === 'agent' ? x.project : '',
      Sites: x.sites?.join(', ') || 'Only commands',
      Limit: (x.a_day || 50) + ' in 24 hours',
      Timeout: x.timeout || (x.kind === 'agent' ? '4h' : '20m'),
      Model: x.model || 'Default',
    }) +
    section(
      'Recent requests',
      join(
        recent.map(r => {
          const st = workState(r);
          const bad = ['failed', 'unconfirmed'].includes(r.status);
          return `<div class="entry"><div><b class="${bad ? 'warn' : ''}">${e(st)}</b><small>${e([r.key, r.site || r.by, r.machine, time(r.made)].filter(Boolean).join(' · '))}</small>${r.problem ? `<small class="warn">${e(r.problem)}</small>` : ''}</div>${r.link ? group(link(r.link, 'Open in T3')) : ''}</div>`;
        })
      ) || line('No recent requests', 'Try the task or ask from an app.')
    ) +
    section('Instructions', markdown(x.prompt)) +
    section('Technical details', files({ 'Answer shape': x.shape || '{"text":"…"}' }))
  );
}

const workState = w => ({ completed: 'Done', unconfirmed: 'Needs a look' })[w.status] || cap(w.status);
const workRows = items =>
  join(items.map(w =>
    row(
      'work:' + w.key,
      w.key,
      [w.project, w.machine + away(w.machine), time(w.made)].filter(Boolean).join(' · '),
      workState(w),
      ['failed', 'unconfirmed'].includes(w.status)
    )
  ));

function workPage(w) {
  const bad = ['failed', 'unconfirmed'].includes(w.status);
  const why = w.problem || (w.status === 'unconfirmed' ? 'Check T3 Code. The agent may already have started.' : '');
  return (
    detail(
      'work',
      w,
      openLink(w.link, 'Open in T3'),
      restMenu([button('Show attempts', 'attempts', w.key), run('Retry', ['work', 'retry', w.key])], [remove('work', w)])
    ) +
    status(workState(w), why, bad) +
    facts({
      Project: w.project,
      Machine: w.machine + away(w.machine),
      Started: time(w.made),
      Ended: time(w.ended),
      'Started by': w.by,
      Attempts: w.attempt ? String(w.attempt) : '',
    }) +
    section(
      'Details',
      facts({
        Folder: w.dir,
        Repository: w.isolated ? 'Isolated' : 'Project worktree',
        Base: w.base,
        Commit: w.commit,
        Model: w.model,
        'When it ends': w.then,
      })
    )
  );
}

function sitePage(x) {
  const st = x.state,
    cmd = (label, verb, ...a) => run(label, ['site', verb, x.name, ...a]);
  const gateway = x.public ? s.network.gateway : x.on;
  const entry = !x.public ? 'Tailscale certificate' : s.network.route === 'tunnel' ? 'Cloudflare tunnel' : 'HTTPS';
  const certDate = st.cert
    ? 'Valid until ' + new Date(st.cert).toLocaleDateString([], { day: 'numeric', month: 'short', year: 'numeric' })
    : '';
  const steps = st.steps || [];
  const hops = [
    { what: 'Address', name: address(x).replace(/^https:\/\//, ''), text: access(x) },
    {
      what: gateway === x.on ? 'Gateway and machine' : 'Gateway',
      name: 'LYNK on ' + gateway,
      text: entry + ' · Port ' + (x.public ? 443 : x.port),
    },
  ];
  if (gateway !== x.on) hops.push({ what: 'Machine', name: x.on, text: 'Tailscale · Port ' + x.port });
  const live = st.versions?.find(v => v.n === x.version);
  const folder = x.kind === 'static';
  const target =
    x.to ||
    (folder
      ? x.dir || x.project || 'Static files'
      : (x.service || st.containers?.[0]?.service || x.kind) + (x.inner_port ? ':' + x.inner_port : ''));
  const checked = st.checked && !st.checked.startsWith('0001');
  const result =
    st.state === 'live'
      ? st.answer
        ? 'HTTP ' + st.answer
        : 'Live'
      : st.state === 'unhealthy'
        ? st.text || 'Failed'
        : st.state
          ? cap(st.state)
          : 'Waiting';
  hops.push({
    what: folder ? 'Folder' : x.to ? 'Dev server' : 'Container',
    name: target,
    text: [x.health || (folder ? 'index.html' : '/'), checked ? result : 'Waiting', checked && st.took_ms ? st.took_ms + ' ms' : '']
      .filter(Boolean)
      .join(' · '),
  });
  // The machine that receives the data tells how far it is, and that can be another one.
  const copying = s.machines
    .map(m => [m.name, m.online && m.parts.sites?.[x.name]?.progress])
    .filter(([, progress]) => progress);
  const done = p =>
    `${p.files.toLocaleString()} of ${many(p.total_files, 'file')} · ${bytes(p.bytes)} of ${bytes(p.total_bytes)}`;
  const schedule = st.schedule?.trim().split(/\s+/) || [];
  const when = schedule.length === 6 ? schedule.slice(1).join(' ') : x.backup?.when;
  const stateLine = st.disk_error
    ? status('Needs a look', badDisk(x).text, true)
    : !x.stopped && ['failed', 'unhealthy'].includes(st.state)
      ? status(
          'Needs a look',
          [st.text, st.failures ? many(st.failures, 'failed check') : ''].filter(Boolean).join(' · ') || 'Check the logs or publish again.',
          true
        )
      : !owner(x.on)?.online
        ? status('Away', x.on + ' does not answer.', true)
        : x.stopped
          ? status('Stopped')
          : st.state === 'live'
            ? status('Live', st.failures ? many(st.failures, 'failed check') : '')
            : status('Waiting', st.text || '');
  const publishSteps = steps.length
    ? `<ol class="route stages">${steps
        .map(t => {
          const failed = t.state === 'failed';
          const name = t.state === 'done' ? spent(t) || 'Done' : failed ? 'Failed' : 'Running';
          const text = t.state === 'done' ? '' : t.text || '';
          return `<li><small>${e(t.name)}</small><b class="${failed ? 'warn' : ''}">${e(name)}</b>${text ? `<small>${e(text)}</small>` : ''}</li>`;
        })
        .join('')}</ol>` + (steps.some(t => t.state === 'failed') ? `<div class="tools">${cmd('View log', 'logs')}</div>` : '')
    : '';
  return (
    detail(
      'sites',
      x,
      openLink(address(x), 'Open') + button('Edit', 'siteSettings', x.name, 'btn'),
      restMenu(
        [
          cmd('Publish again', 'publish'),
          cmd('Logs', 'logs'),
          x.stopped || (st.state === 'waiting' && !st.undo) ? cmd('Start', 'start') : '',
          x.stopped ? '' : cmd('Stop', 'stop'),
          cmd(x.public ? 'Make private' : 'Make public', x.public ? 'private' : 'public'),
          button(s.passwords[x.name] ? 'Change password' : 'Password', 'password', x.name),
          s.passwords[x.name] ? cmd('Remove password', 'set', '--no-password') : '',
          x.until ? cmd('Keep', 'keep') : button('Set expiry', 'expiry', x.name),
          move(x),
          st.undo ? cmd('Undo the restore', 'restore', '--undo') : '',
        ],
        [remove('site', x)]
      )
    ) +
    stateLine +
    agentLine(x) +
    facts({
      Address: address(x),
      Access: access(x),
      Machine: x.on + away(x.on),
      Expires: x.until ? time(x.until) : 'No expiry',
      Certificate: certDate,
      Repository: x.repo ? [x.repo + '#' + (x.ref || 'HEAD'), x.dir].filter(Boolean).join(' · ') : '',
      Source: !x.repo && x.source_folder && !x.to ? x.source_folder + ' on ' + x.source_machine : '',
      'Live commit': live?.repo ? [live.repo + '#' + live.ref, live.dir, live.commit].filter(Boolean).join(' · ') : '',
    }) +
    section(
      'In progress',
      join(copying.map(([on, p]) => line(p.action + ' on ' + on + (p.resumed ? ', went on where it was' : ''), done(p))))
    ) +
    section('Last publish', publishSteps) +
    section(
      'Versions',
      join(
        (st.versions || []).map(v => {
          const primary = [v.commit, v.dirty ? 'Local changes' : '', time(v.at)].filter(Boolean).join(' · ');
          const extra = [v.by, v.note, v.copy && 'Backup before upgrade ' + v.copy].filter(Boolean).join(' · ');
          return line(
            'Version ' + v.n,
            extra ? [primary, extra] : primary,
            v.n === x.version ? '<span class="sub">Live</span>' : button('Go back', 'run', { argv: ['site', 'rollback', x.name, String(v.n)], title: `to version ${v.n} of ${x.name}` })
          );
        })
      )
    ) +
    section('Route', route(hops)) +
    section(
      'Storage',
      line(
        st.data_size ? 'Data · ' + bytes(st.data_size) : 'Data and backups',
        [
          [x.backup?.to, when ? words(when) + ' ' + (schedule[0] || s.network.zone || '') : ''].filter(Boolean).join(' · '),
          [st.next_backup ? 'Next backup ' + time(st.next_backup) : '', st.last_backup ? 'Last backup ' + time(st.last_backup) : 'No backup reported']
            .filter(Boolean)
            .join(' · '),
        ].filter(Boolean),
        button('Configure', 'backup', x.name) +
          (x.backup?.to ? cmd('Back up', 'backup') + button('Restore', 'restore', x.name) : '')
      ) +
        join((x.data || []).map(f => line(f.host, f.inside))) +
        join((st.left || []).map(f => line('Left on disk · ' + f.name, f.host + ' · Previously at ' + f.inside))) +
        opens(
          `data-action="saved" data-value="${e(JSON.stringify(x.name))}"`,
          'Backups and saved copies',
          (st.before || []).length
            ? 'A restore or a move kept the files it replaced'
            : 'What backups, restores and moves kept, on every machine'
        )
    ) +
    section(
      'Environment',
      line('Keys', (st.env || []).join(', ') || 'No keys', button('Set keys', 'siteKey', x.name)) +
        join((st.keys || []).filter(k => !k.set).map(k => line(k.name, ['Missing · ' + k.need, k.why].filter(Boolean), '', k.need === 'required')))
    ) +
    section(
      'Containers',
      join(
        (st.containers || []).map(c => {
          const bad = c.health === 'unhealthy' ? 'Its health check fails' : { restarting: 'It keeps restarting', dead: 'It stopped' }[c.state];
          const state = bad ? 'Needs a look · ' + bad : c.state ? cap(c.state) : c.health === 'healthy' ? 'Ready' : '';
          return line(
            c.service,
            [
              [state, c.memory ? bytes(c.memory) : '', ...(c.ports || [])].filter(Boolean).join(' · '),
              c.image,
            ].filter(Boolean),
            cmd('Service logs', 'logs', c.service),
            !!bad
          );
        })
      )
    ) +
    section(
      'Generated files',
      files(st.files) +
        line(x.compose || x.docker || x.dir || cap(x.kind), x.project, button('View files', 'files', x.name))
    )
  );
}

// The machine whose folder of this project can't be used.
const brokenOn = name => s.machines.find(m => m.online && m.parts.projects?.[name]?.problem);

function projectPage(x) {
  const hasCheckout = m => {
    const co = m.parts.projects?.[x.name];
    return co && co.problem !== 'missing or different repository';
  };
  const checkouts = s.machines.filter(hasCheckout);
  const missing = s.machines.filter(m => !hasCheckout(m));
  const broken = brokenOn(x.name);
  const absent = missing.filter(m => m.online && m.parts.projects?.[x.name]);
  const state = broken
    ? status('Needs a look', absent.includes(broken) ? `The folder on ${broken.name} is missing or holds another repository.` : broken.name + ': ' + broken.parts.projects[x.name].problem, true)
    : x.live
      ? status('Live', 'Its services run from the main checkout. Use a worktree for changes.')
      : status('Ready', many(checkouts.length, 'checkout'));
  return (
    detail(
      'projects',
      x,
      button('Edit', 'editProject', x.name, 'btn'),
      restMenu([run('Show', ['project', 'show', x.name])], [remove('project', x)])
    ) +
    state +
    facts({
      Repository: x.repo,
      Folder: x.dir,
      Database: x.database?.image,
    }) +
    join(
      checkouts.map(m => {
        const co = m.parts.projects?.[x.name],
          env = m.parts.env?.[x.name],
          copies = m.parts.databases?.[x.name] || [];
        const gitChanges = [
          co.ahead && co.ahead + ' ahead',
          co.behind && co.behind + ' behind',
          co.changed && co.changed + ' changed',
        ]
          .filter(Boolean)
          .join(' · ');
        const keyParts = env
          ? [
              env.shared + ' shared',
              ...['missing', 'differs', 'waiting'].map(k => (env[k]?.length ? cap(k) + ' ' + env[k].join(', ') : '')),
            ].filter(Boolean)
          : ['No shared keys'];
        return section(
          e(m.name) + away(m.name),
          line(
            co.dir,
            co.problem
              ? co.problem
              : [[co.branch, many(co.worktrees, 'worktree')].join(' · '), gitChanges || 'Clean'],
            run('Sync', ['project', 'sync', '--here'], m.name) +
              (!co.problem ? run('Prepare', ['project', 'ready'], m.name, x.name) : '')
          ) +
            line(
              'Keys',
              [
                keyParts.slice(0, 2).join(' · '),
                keyParts.slice(2).join(' · '),
                x.live ? 'Use a worktree to change keys on a live project.' : '',
              ].filter(Boolean),
              button('Manage keys', 'keys', [m.name, x.name]),
              !!env?.missing?.length
            ) +
            line(
              'Databases',
              x.database?.image || 'Local copies',
              !x.database
                ? ''
                : button('Add copy', 'db', [m.name, x.name]) +
                    (x.live ? '' : run('Start', ['db', 'start'], m.name, x.name)) +
                    run('Refresh', ['db', 'refresh'], m.name, x.name)
            ) +
            join(
              copies.map(c => {
                const named = c.name.startsWith('lynk_named_');
                const name = named ? c.name.slice(11).replaceAll('_', '-') : c.for || 'Shared template';
                const allowed = named || (c.dir && !(x.live && (c.main || c.for === co.dir)));
                return line(
                  name,
                  [bytes(c.size), time(c.from), c.until ? 'Until ' + time(c.until) : '']
                    .filter(Boolean)
                    .join(' · '),
                  allowed
                    ? overflow(
                        ...['reset', 'rm'].map(v =>
                          button(v === 'rm' ? 'Remove' : 'Reset', 'run', {
                            machine: m.name,
                            project: x.name,
                            copy: named ? undefined : c.name,
                            argv: ['db', v, ...(named ? [name] : [])],
                            title: name,
                            what: `The database copy ${name} of ${x.name} on ${m.name}`,
                          })
                        )
                      )
                    : ''
                );
              })
            )
        );
      })
    ) +
    section(
      'Services',
      join(
        (x.services || []).map(service =>
          line(service.name, [service.port ? 'Port ' + service.port : '', service.env].filter(Boolean).join(' · '))
        )
      )
    ) +
    (missing.length
      ? section(
          'Other machines',
          line(
            'Not on ' + missing.map(m => m.name).join(', '),
            absent.length
              ? `Look at ${x.dir} on ${absent.map(m => m.name).join(', ')} first. Sync clones all projects that are missing there.`
              : 'Sync brings all eligible repositories to the machine.',
            join(
              missing
                .filter(m => m.online && !x.not_on?.includes(m.name))
                .map(m => run('Sync to ' + m.name, ['project', 'sync', '--here'], m.name))
            )
          )
        )
      : '')
  );
}
function serverPage(x) {
  const act = (v, look) =>
    v === 'move'
      ? move(x, look)
      : run(v === 'rm' ? 'Remove' : cap(v), ['server', v, x.name], x.machine, undefined, look);
  const can = x.can || [];
  const mainVerb = ['start', 'logs'].find(v => can.includes(v)) || '';
  const last = ['stop', 'rm'];
  const normal = can.filter(v => v !== mainVerb && !last.includes(v)).map(v => act(v));
  const destructive = last.filter(v => can.includes(v)).map(v => act(v));
  const state = !owner(x.machine)?.online
    ? status('Away', x.machine + ' does not answer.', true)
    : x.stopped
      ? status('Stopped')
      : status('Running');
  return (
    detail('servers', x, mainVerb ? act(mainVerb, 'btn') : '', restMenu(normal, destructive)) +
    state +
    facts({
      Kind: x.kind ? cap(x.kind) : '',
      Machine: x.machine + away(x.machine),
      Memory: x.memory ? bytes(x.memory) : '',
      Ports: x.ports?.join(', '),
      Folder: x.dir,
    }) +
    section('Command', `<pre>${e(x.command)}</pre>` + (x.note ? `<p class="sub">${e(x.note)}</p>` : ''))
  );
}
const pages = {
  disks,
  home,
  settings,
  add,
  projects: () =>
    head('Projects', create('Add a project', 'project')) +
    join(items('project').map(x => row('project:' + x.name, x.name, x.repo, brokenOn(x.name) ? 'Needs a look' : x.live ? 'Live' : 'Ready', !!brokenOn(x.name)))) +
    (s.projects.length ? '' : empty('app-window', 'No projects', 'Add a Git repository to get started.')),
  simulators,
  machines: () =>
    head('Machines', `<button class="btn k" data-go="add">Add a machine</button>`) +
    join(s.machines.map(m => row(m.id, m.name, activity(m), awake(m), !!m.flag))),
  servers,
  sites: () =>
    head('Sites', create('Create a site', 'site')) +
    (siteRows(items('site')) || empty('globe', 'No sites', alone('Sites') || 'Publish a folder, a repository, a project or a server.')),
  crons: () =>
    head('Crons', create('Create a cron', 'cron')) +
    (cronRows(items('cron')) || empty('calendar-clock', 'No crons', alone('Crons') || 'Schedule a command to run here.')),
  hooks: () =>
    head('Hooks', create('Create a hook', 'hook')) +
    (hookRows(items('hook')) || empty('webhook', 'No hooks', alone('Hooks') || 'Run a command when something arrives.')),
  tasks: () =>
    head('Tasks', create('Create a task', 'task')) +
    (taskRows(items('task')) || empty('list', 'No tasks', 'Give an app a question it can ask an agent.')),
  work: () =>
    head('Work') +
    (workRows(items('work')) || empty('message-square', 'No work', 'Tasks started with lynk work add will appear here.')),
  runners: () =>
    head('Runners', create('Add a runner', 'runner')) +
    (runnerRows(items('runner')) ||
      empty('workflow', 'No runners', 'Run the GitHub Actions jobs of your repositories on your own machines.')),
  commands: () =>
    head('Commands') +
    (commandRows() || empty('history', 'No commands', 'Commands started here will appear as they run.')),
};
const details = { cron: cronPage, hook: hookPage, task: taskPage, work: workPage, runner: runnerPage, site: sitePage, project: projectPage, server: serverPage };
const diskMachine = k => k.startsWith('disk:') && machine('machine:' + k.slice(5));
export const validPage = k =>
  Object.hasOwn(pages, k) || !!machine(k) || !!diskMachine(k) || Object.hasOwn(details, s.resources[k]?.type);
// The lists that stand beside what they open when there is room. The others have nothing to open, or need all of it.
const PAIRED = ['sites', 'crons', 'hooks', 'tasks', 'work', 'runners', 'projects', 'servers', 'disks', 'machines'];
/** The list that `k` is in, or `k` itself. */
export const listOf = k => {
  if (Object.hasOwn(pages, k)) return k;
  const type = machine(k) ? 'machine' : k.split(':')[0];
  return PAIRED.find(list => list === type || list === type + 's') || k;
};
export const paired = k => split.matches && PAIRED.includes(listOf(k));
const pane = (kind, k, html) =>
  `<section class="pane ${kind}" data-k="${kind}-${e(k)}" data-page="${e(k)}">${html}</section>`;

export function networkPage() {
  const k = ui.at;
  if (k === 'artifacts') return '';
  if (!paired(k)) return page(k);
  const list = listOf(k);
  const left = document.createElement('template');
  left.innerHTML = page(list);
  // Nothing chosen yet: show the first with a problem, or else the first, and stay with it.
  const rows = $$('.resource[data-go]', left.content).filter(x => listOf(x.dataset.go) === list);
  const at = id => rows.find(x => x.dataset.go === id);
  const row = at(k) || (k === list && (at(ui.shown[list]) || rows.find(x => $('.end.warn', x)) || rows[0]));
  if (k === list && !row) return page(k);
  ui.shown[list] = row ? row.dataset.go : k;
  row?.setAttribute('aria-current', 'true');
  return pane('list', list, left.innerHTML) + pane('detail', ui.shown[list], page(ui.shown[list]));
}
function page(k) {
  const disk = diskMachine(k),
    m = machine(k),
    x = thing(k);
  const body = disk ? diskPage(disk) : m ? machinePage(m) : x && Object.hasOwn(details, x.type) ? details[x.type](x) : pages[k]();
  return `<div class="page network ${m ? 'machine' : ''}">${body}</div>`;
}
