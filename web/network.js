import { snapshot as s, ui, machine, thing, idsOf, sorted, ago, bytes, many, newsFor, cap } from './data.js';
import { tile, usageMeters } from './pages.js';
import { section, pageHeading, card, asks, nothing } from './parts.js';
import { esc as e } from './dom.js';
import { button, run, follow, line, group, time, files, route, address, markdown, words, link } from './controls.js';

const join = list => list.join('');
const go = (label, id) => `<button class="sb" data-go="${e(id)}">${e(label)}</button>`;
const head = (title, actions = '') => pageHeading(title, 'Search', actions);
const owner = name => s.machines.find(m => m.name === name);
const away = name => (owner(name)?.online ? '' : ' · Away');
const row = (id, title, more, end = '') =>
  `<button class="resource" data-go="${e(id)}" data-k="${e(id)}"><span><b>${e(title)}</b><small>${e(more)}</small></span><span>${e(end)}</span></button>`;
const empty = (label, text) => nothing('list', label, text);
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
        (x.stopped ? 'Stopped' : (x.state.state === 'live' ? 'Live' : x.state.state) || 'Waiting') + away(x.on)
      )
    )
  );
const access = x => (s.passwords[x.name] ? 'Password' : x.public ? 'Public' : 'Private');
const outcome = r => r?.why || (r?.exit ? 'Exit ' + r.exit : 'Passed');
const cronRows = items =>
  join(
    items.map(x => {
      const last = x.state.last?.[0];
      return row(
        'cron:' + x.name,
        x.name,
        (x.paused ? 'Paused' : x.state.next ? 'Next ' + time(x.state.next) : words(x.when)) +
          ' · ' +
          x.on +
          away(x.on),
        x.state.problem ||
          (x.state.running ? 'Running' : last ? outcome(last) + ' · ' + time(last.start) : 'No runs yet')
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
        [hookAccess(x), x.on + away(x.on), x.state.waiting != null && x.state.waiting + ' waiting'].filter(Boolean).join(' · '),
        [x.problem || hookState(x), last ? outcome(last) + ' · ' + time(last.start) : x.state.waiting != null && 'No runs yet'].filter(Boolean).join(' · ')
      );
    })
  );
const runnerState = x => {
  const { problem, listening, waiting, jobs } = x.state;
  const busy = x.runs.filter(r => r.state !== 'failed').length;
  if (problem) return 'Needs a look';
  if (busy || waiting)
    return [busy && busy + ' running', waiting && waiting + ' waiting'].filter(Boolean).join(' · ');
  if (x.paused) return 'Paused';
  if (!listening) return 'Connecting';
  return jobs[0] ? jobs[0].result + ' · ' + time(jobs[0].end) : 'No jobs yet';
};
const runnerRows = items =>
  join(items.map(x => row('runner:' + x.name, x.name, x.repo + ' · runs-on: ' + x.label, runnerState(x))));
const items = type => idsOf(type).map(thing);
const servers = () =>
  join(
    items('server').map(x =>
      row(
        `server:${x.machine}:${x.name}`,
        x.name,
        [x.machine, x.kind, ...(x.ports || [])].join(' · '),
        [x.stopped ? 'Stopped' : x.memory ? bytes(x.memory) : '', owner(x.machine)?.online ? '' : 'Away']
          .filter(Boolean)
          .join(' · ')
      )
    )
  );
const move = x => button('Move', 'move', { type: x.type, name: x.name, machine: x.on || x.machine });
const separate = (...buttons) => '<div class="separate">' + group(...buttons) + '</div>';
const remove = (noun, x) =>
  run('Remove', [noun, 'rm', x.name, ...(['cron', 'hook', 'site'].includes(noun) && !owner(x.on)?.online ? ['--gone'] : [])]);
const detail = (type, x) => go('All ' + type, type) + head(x.name);
const history = () => button('Change history', 'history');
const commandRows = () =>
  join(
    [...s.jobs]
      .reverse()
      .map(j =>
        line(
          'lynk ' + j.command,
          j.machine + ' · ' + time(j.started),
          button(j.exit == null ? 'Running' : j.exit ? 'Exit ' + j.exit : 'Done', 'replay', j.id)
        )
      )
  );

const pending = m =>
  (m.facts.steps || []).filter(
    (step, i, steps) => !step.done && steps.findIndex(t => !t.done && t.name === step.name) === i
  );
const problems = m =>
  (m.facts.problems || []).filter(p => !tasks(m).some(t => t.name === p.what || (t.do && t.do === p.do)));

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
        return `<div class="entry"><div><b>${e(step.name)}</b><small>${e(why)}</small>
          <code>${e(step.command)}</code></div>
          <button class="sb" data-copy="${e(step.command)}" aria-label="Copy ${e(step.name)} instructions">Copy</button></div>`;
      })
    ) +
      (m.online && todo.some(step => step.unattended)
        ? run('Run automatic steps', ['machine', 'setup', '--yes'], m.name)
        : '')
  );
}

// Where the page explains what a command is about.
function place(command) {
  const [, noun, , name, ...rest] = command.split(' ');
  const id = noun + ':' + name;
  if (['site', 'cron', 'hook', 'runner', 'work', 'task'].includes(noun) && thing(id)) return go('Details', id);
  const on = rest.includes('--on') ? rest[rest.indexOf('--on') + 1] : name;
  const m = noun === 'machine' && s.machines.find(m => m.name === on);
  return m ? go(m.name, m.id) : '';
}

const upNext = () =>
  s.next?.length
    ? section('Next', join(s.next.map(n => {
        const joins = / join \S+$/.test(n.command);
        return line(n.why, joins ? '' : n.command, joins ? go('Add a machine', 'add') : '');
      })))
    : '';

function home() {
  // Only a network that can't work yet, or is new, starts with setup. What is unfinished later is one line among the rest.
  const unused = !['site', 'cron', 'hook'].some(kind => idsOf(kind).length);
  const missing = !s.machines.some(m => m.always) || (s.machines.length < 2 && unused && s.machines.some(m => tasks(m).length));
  const issues = (s.fixes || []).map(fix => {
    const where = place(fix.command);
    // The page of a thing already says what `show` prints.
    if (where && /^lynk [a-z]+ show /.test(fix.command)) return line(fix.what, fix.about, where);
    return line(fix.what, fix.about, where + (follow(fix) || `<code>${e(fix.command)}</code>`));
  });
  if (missing) return head('Set up ' + s.network.name) + setup(true) + join(issues) + upNext();
  const arts = sorted(idsOf('art')),
    fresh = arts.filter(newsFor);
  return (
    head(issues.length ? 'Needs a look' : 'Everything is running well') +
    join(issues) +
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
function setup(first = false) {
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
    (first ? '<p>' + next + '</p>' : '') +
    (first
      ? target
        ? `<button class="btn k" data-go="${e(target.id)}">${awake ? 'Check' : 'Review always-on setting on'} ${e(target.name)}</button>`
        : ''
      : line('Machines', many(s.machines.length, 'machine'), go('Add a machine', 'add'))) +
    (first ? join(s.machines.map(guide)) : '') +
    line(
      'T3 Code',
      s.machines
        .map(m => m.name + ' — ' + (!m.online ? 'away' : needsLink(m) ? 'check connection' : 'connected'))
        .join(' · '),
      join(missing.map(m => run('Check ' + m.name, ['machine', 'doctor', m.name, '--fix'])))
    ) +
    (first ? '<div class="sec"><h2>Preferences</h2></div>' : '') +
    line(
      'Notifications',
      [n.notify.t3 !== false && 'T3 Code', s.channels?.ntfy && 'ntfy', s.channels?.webhook && 'Webhook']
        .filter(Boolean)
        .join(' · ') || 'No channels set',
      button('Configure', 'notify') + run('Send a test', ['admin', 'notify', '--test'])
    ) +
    line('Public domain', n.domain || 'Optional. Give public sites and hooks an address.', button('Set up', 'domain')) +
    line(
      'Anonymous counts',
      (n.telemetry === false ? 'Off' : 'On') +
        ' · Share anonymous daily counts. Names, commands and files stay private.',
      run(n.telemetry === false ? 'Turn on' : 'Turn off', [
        'admin',
        'telemetry',
        n.telemetry === false ? 'on' : 'off',
      ])
    ) +
    line(
      'Failure agent',
      (n.agents.off ? 'Off' : 'On') + ' · Investigate failures automatically.',
      n.agents.off
        ? run('Turn on', ['admin', 'notify', '--agent', 'default'])
        : run('Turn off', ['admin', 'notify', '--agent', 'none'])
    )
  );
}

function settings() {
  const n = s.network;
  return (
    head('Settings', history()) +
    section(
      'Network',
      line('Network name', n.name + ' · ' + (n.zone || 'Local time'), run('Network status', ['admin', 'status'])) +
        line('Hub', 'Runs on ' + n.hub, button('Move hub', 'hub')) +
        line(
          'Backup',
          n.backup || (s.machines.length < 2 ? 'None yet. It needs a second machine.' : 'Keep a copy on another machine.'),
          s.machines.length < 2
            ? go('Add a machine', 'add')
            : button('Back up', 'hubBackup') + run('Backup status', ['admin', 'backup', '--status'])
        )
    ) +
    section('Preferences', setup()) +
    section(
      'PostHog',
      join(s.posthog.map(p =>
        `<div id="posthog:${e(p.name)}">` +
        line(p.name, p.host + ' · Project ' + p.project, run('Check', ['posthog', 'show', p.name]) + remove('posthog', p)) +
        '</div>'
      )) +
        line('Connect a project', 'Ask PostHog from any machine in this network.', button('Add connection', 'posthog'))
    ) +
    section(
      'Agents',
      line(
        'Models',
        [n.agents.diagnose, n.agents.repair, n.agents.notice].filter(Boolean).join(' · ') || 'Use the defaults',
        button('Choose models', 'agent') + run('Check agents', ['admin', 'agents', '--check'])
      )
    ) +
    section(
      'Updates',
      line(
        'LYNK',
        owner(n.hub)?.version,
        run('Update all', ['admin', 'update', '--all']) + run('Go back', ['admin', 'update', '--all', '--back'])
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
    head('Add a machine', ' ') +
    `<p>Run this in a terminal on the new Mac or Linux machine.</p>
 <div class="copyline"><code>${e(cmd)}</code><button class="sb" data-copy="${e(cmd)}">Copy</button></div>
 <ol class="instructions"><li>The command installs LYNK on macOS or Linux.</li><li>Sign in to Tailscale and T3 Code in your browser if asked.</li><li>The new machine appears here as it connects.</li></ol><p role="status" id="joining" data-keep>Waiting for a new machine…</p><div id="join-steps" data-keep></div>` +
    section(
      'Connected machines',
      join(
        s.machines.map(m =>
          line(
            m.name,
            m.online ? (m.t3 ? 'T3 Code linked' : 'Waiting for T3 Code') : 'Waiting for a report',
            go('Details', m.id)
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
  android: 'Android builds',
  backup: 'Backup',
};
// What each is for, and which machines Automatic picks for it.
const purposes = {
  sites: ['Runs the websites and apps you publish', 'machines that are always on and have Docker'],
  crons: ['Runs commands on a schedule or when something arrives', 'machines that are always on'],
  databases: ['Gets fresh copies of project databases for development', 'machines that are always on and have Docker'],
  runners: ['Runs GitHub Actions jobs of the repositories you choose', 'machines that are always on and have Docker'],
  heavy: ['Agents send long builds, installs and test runs here', 'machines that are always on'],
  ios: ['Agents build and try iPhone apps here', 'Macs with Xcode'],
  android: ['Agents build and try Android apps here', 'machines with the Android tools'],
  backup: ['Keeps the second copy of your settings, keys and artifacts', 'machines that are always on'],
};
const policies = { auto: 'Automatic', allow: 'Allow', prefer: 'Prefer', deny: 'Never' };
function placement(fit, set) {
  if (!fit) return 'Waiting for a report';
  if (fit.use) return { allow: 'On: you allowed it', prefer: 'On: first choice' }[set] || 'On';
  if (set === 'deny') return 'Off: you chose Never';
  const missing = {
    'needs docker': 'Docker is missing or not running',
    'needs xcode': 'Xcode is missing',
    'needs simulators': 'Xcode has no simulators',
    'needs android': 'the Android tools are missing',
  }[fit.why.split('.')[0]];
  return 'Off: ' + (missing || 'this machine is not always on');
}
const facts = list =>
  `<dl class="facts">${Object.entries(list)
    .filter(([, v]) => v)
    .map(([k, v]) => `<div><dt>${e(k)}</dt><dd>${e(v)}</dd></div>`)
    .join('')}</dl>`;
function usedFor(f) {
  if (!f.groups) return 'This machine has not reported yet.';
  const on = s.groups.filter(g => f.groups[g]?.use).map(g => (g === 'android' ? groups[g] : (groups[g] || g).replace(/^[A-Z](?![A-Z])/, x => x.toLowerCase())));
  return on.length ? 'Now on for ' + on.join(', ').replace(/, ([^,]*)$/, ' and $1') + '.' : 'Now it gets no work by itself.';
}
function machinePage(m) {
  const f = m.facts,
    set = (label, ...args) => run(label, ['machine', 'set', m.name, ...args]);
  return (
    head(m.name, run('Check', ['machine', 'doctor', m.name])) +
    facts({
      Status: m.online ? 'Online' : m.seen ? 'Away, last seen ' + ago(m.seen * 1000) : 'Not heard from yet',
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
        problems(m).map(p => line(p.what, p.do, p.fix ? run('Fix', ['machine', 'doctor', m.name, '--fix']) : ''))
      )
    ) +
    section(
      'Settings',
      line(
        'Always on',
        m.always
          ? 'Yes. LYNK relies on it day and night, and tells you when it goes away'
          : 'No. It may sleep, so Automatic below gives it no work that must not wait',
        set(m.always ? 'Turn off' : 'Turn on', '--always-on', m.always ? 'off' : 'on')
      ) +
        line(
          'Unused Docker images',
          m.all_images ? 'The nightly cleaning removes all of them' : 'The nightly cleaning removes only leftovers and those of LYNK',
          set(m.all_images ? 'Keep my own' : 'Remove all', '--all-images', m.all_images ? 'no' : 'yes')
        ) +
        line(
          'Machine settings',
          'Address, watched services, checks, process labels and cleanup',
          button('Configure machine', 'machineSettings', m.name) +
            (m.name !== s.network.hub ? remove('machine', m) : '')
        ) +
        line('Note for agents', m.about || 'No note', button('Edit', 'note', m.name))
    ) +
    section(
      'What it is used for',
      `<p>${e(usedFor(f))} When work needs a machine, LYNK takes the one with the most room among those that are on for it.</p>
 <ul class="instructions"><li><b>Automatic</b> follows the rule below each use.</li><li><b>Allow</b> also uses it when it isn’t always on.</li><li><b>Prefer</b> is like Allow, and picks it first when others have similar room.</li><li><b>Never</b> sends nothing new here. What runs already stays.</li></ul>` +
        join(
          s.groups.map(g => {
            const fit = f.groups?.[g],
              v = m.groups?.[g] || fit?.set || 'auto';
            return line(
              groups[g] || g,
              [purposes[g] ? `${purposes[g][0]}. Automatic picks ${purposes[g][1]}.` : '', placement(fit, v)],
              `<select aria-label="${e(groups[g] || g)}" data-group="${e(g)}" data-machine="${e(m.name)}">${join(Object.entries(policies).map(([k, title]) => `<option value="${k}" ${k === v ? 'selected' : ''}>${title}</option>`))}</select>`
            );
          })
        )
    ) +
    section(
      'Watched services',
      join(
        m.watched.flatMap(w => [
          line(
            w.name,
            needs(w),
            w.ok
              ? ''
              : run('Start an agent', ['machine', 'watch', 'fix', w.name], m.name) +
                  (w.hidden
                    ? run('Show again', ['machine', 'watch', 'unhide', w.name], m.name)
                    : run('Hide', ['machine', 'watch', 'hide', w.name], m.name))
          ),
          ...(w.down || []).map(v =>
            line(
              v.name,
              [v.what, v.detail, 'since ' + time(v.since)].filter(Boolean).join(' · '),
              v.service
                ? run('Logs', ['machine', 'watch', 'logs', v.name], m.name) +
                    run('Run again', ['machine', 'watch', 'run', v.name], m.name)
                : ''
            )
          ),
        ])
      )
    ) +
    section('Checks', join(Object.entries(f.checks || {}).map(([k, v]) => line(k, v.text || time(v.last))))) +
    section('Threads', join(m.threads.map(t => line(t.title, time(t.since), link(t.link))))) +
    section(
      'Programs',
      join((f.programs || []).map(x => line(x.name, bytes(x.memory) + ' · ' + Math.round(x.busy * 100) + '% CPU')))
    ) +
    section(
      'Tools',
      join(
        Object.entries(f.tools || {}).map(([k, v]) =>
          line(k, v.ok ? v.version || 'Installed' : v.why || 'Missing')
        )
      )
    ) +
    section(
      'LYNK',
      line(
        m.version || 'Unknown version',
        m.address,
        run('Update', ['admin', 'update'], m.name) +
          run('Preview cleanup', ['machine', 'clean', '--dry-run'], m.name) +
          run('Clean up', ['machine', 'clean'], m.name)
      )
    )
  );
}
const badDisk = 'Its disk reported errors. Back it up now. If that fails, move it to another machine.';
function runnerPage(x) {
  const c = (label, verb, ...a) => run(label, ['runner', verb, x.name, ...a]);
  const { problem, waiting, why, jobs } = x.state;
  const size = [x.cores && x.cores + ' cores', x.memory && x.memory + ' GB memory'].filter(Boolean).join(', ');
  const took = j => (j.start && j.end ? Math.round((Date.parse(j.end) - Date.parse(j.start)) / 1000) + ' s' : '');
  return (
    detail('runners', x) +
    line(
      x.repo,
      runnerState(x),
      c(x.paused ? 'Resume' : 'Pause', x.paused ? 'start' : 'stop') + link('https://github.com/' + x.repo)
    ) +
    (problem ? line('Needs a look', problem) : '') +
    (waiting ? line(waiting + ' waiting', why) : '') +
    group(button('Edit', 'runner', x.name), history()) +
    section(
      'Jobs',
      join([
        // A runner that prepares, or did not start, has no job yet.
        ...x.runs
          .filter(r => !jobs.some(j => j.run === r.id))
          .map(r =>
            line(
              { preparing: 'Preparing', running: 'Waiting for its job', failed: 'Did not start' }[r.state],
              [r.machine, time(r.since), r.problem].filter(Boolean).join(' · ')
            )
          ),
        ...jobs.map(j =>
          line(
            j.workflow + ' · ' + j.name,
            [x.repo === j.repo ? '' : j.repo, j.machine, j.result ? j.result[0].toUpperCase() + j.result.slice(1) : 'Running', time(j.start), took(j)]
              .filter(Boolean)
              .join(' · '),
            (j.run && j.machine ? button('Output', 'output', ['runner', x.name, j.run]) : '') + link(j.link)
          )
        ),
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
      'Where',
      line(
        x.on?.join(', ') || 'Any machine with room',
        [
          x.system === 'mac' ? 'Right on a Mac, as you' : 'A fresh Linux container for every job',
          x.arch,
          'At most ' + x.most + ' at once',
          x.system === 'mac' ? '' : size,
          x.system !== 'mac' && (x.no_docker || x.public) ? 'Without Docker' : '',
          x.public ? 'Public repository allowed' : '',
        ]
          .filter(Boolean)
          .join(' · ')
      )
    ) +
    (x.dockerfile ? section('Its own tools', '<pre class="output">' + e(x.dockerfile) + '</pre>') : '') +
    separate(c('Remove', 'rm'))
  );
}
function cronPage(x) {
  const c = (label, verb, ...a) => run(label, ['cron', verb, x.name, ...a]);
  return (
    detail('crons', x) +
    line(
      words(x.when),
      [
        x.zone,
        x.on + away(x.on),
        x.paused ? 'Paused' : x.state.next ? 'Next ' + time(x.state.next) : x.state.problem,
      ]
        .filter(Boolean)
        .join(' · '),
      c('Run now', 'run') + c(x.paused ? 'Resume' : 'Pause', x.paused ? 'start' : 'stop')
    ) +
    group(button('Edit', 'cron', x.name), button('Duplicate', 'duplicate', x.name), move(x), history()) +
    section(
      'Command',
      line(
        x.command,
        [
          x.project,
          x.dir,
          x.timeout,
          'Missed runs · ' + (x.missed === 'run' ? 'Run once when back' : 'Skip'),
          'On failure · ' + ({ nothing: 'Do nothing', fix: 'Start an agent' }[x.on_fail] || 'Notify me'),
        ]
          .filter(Boolean)
          .join(' · ')
      )
    ) +
    section(
      'Runs',
      join(
        [x.state.running, ...(x.state.last || [])]
          .filter(Boolean)
          .map(r =>
            line(
              time(r.start),
              [
                r.by,
                r.end ? outcome(r) : 'Running',
                r.duration ? Math.round(r.duration / 1e6) + ' ms' : '',
                r.tail,
              ]
                .filter(Boolean)
                .join(' · '),
              button('Output', 'output', ['cron', x.name, r.id])
            )
          )
      ) || line('No runs yet', 'Output will appear here.')
    ) +
    section('Readme', markdown(x.readme)) +
    separate(remove('cron', x))
  );
}

function received(x) {
  if (!x.counted && !x.received.length) return line('No report', 'The machine that answers for this hook has not told what it refused.');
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
  return (
    detail('hooks', x) +
    line(
      url,
      [hookAccess(x), s.proofs[x.verify]],
      `<button class="sb" data-copy="${e(url)}">Copy address</button>` +
        (x.via ? c('Make private', 'private') : c('Make public', 'public')) +
        (x.via === 'funnel' && s.network.domain ? c('Use domain', 'public') : '')
    ) +
    line(
      hookState(x) + ' · ' + x.on + away(x.on),
      [
        waiting != null && waiting + ' waiting',
        x.paused ? 'Start to accept deliveries and run what waits' :
          x.queue === 'latest' ? 'Keep only the newest waiting' : 'Run every delivery',
      ].filter(Boolean).join(' · '),
      (x.paused || x.state.problem ? c('Start', 'start') : '') +
        (x.paused ? '' : button('Run now', 'hookRun', x.name) + c('Stop', 'stop'))
    ) +
    (x.problem ? line('Needs a look', x.problem) : '') +
    group(button('Edit', 'hook', x.name), move(x), button('New secret', 'hookSecret', x.name), history()) +
    section(
      'Command',
      line(x.command, [x.project, x.dir, x.timeout, x.on_fail === 'nothing' ? 'No notifications' : 'Notify me on failure'].filter(Boolean).join(' · ')) +
        line('Filters', x.only?.length ? x.only : 'All deliveries')
    ) +
    section('Runs', join([running, ...(last || [])].filter(Boolean).map(r =>
      line(
        time(r.start) + ' · ' + (r.end ? outcome(r) : 'Running'),
        [r.delivery, [r.via || 'Network', spent(r), r.try > 1 && 'Try ' + r.try].filter(Boolean).join(' · ')],
        button('Output', 'output', ['hook', x.name, r.id]) +
          button('What arrived', 'delivery', [x.name, r.id]) +
          (x.paused ? '' : c('Repeat', 'run', '--id', r.id))
      )
    )) || (waiting == null ? line('No report', x.on + ' has not told about its runs.') : line('No runs yet', 'Deliveries and output will appear here.'))) +
    section('At the gateway, since it started', received(x)) +
    section('Readme', markdown(x.readme)) +
    separate(remove('hook', x))
  );
}

const taskRows = items =>
  join(items.map(x =>
    row('task:' + x.name, x.name, [x.kind || 'text', ...(x.sites || [])].join(' · '),
      x.paused ? 'Stopped' : (x.a_day || 50) + ' a day')
  ));

function taskPage(x) {
  const recent = (s.looks[s.network.hub]?.parts?.tasks || []).filter(r => r.task === x.name);
  return (
    detail('tasks', x) +
    line(x.kind === 'agent' ? 'Full agent · ' + x.project : 'Locked text', x.paused ? 'Stopped' : 'Ready',
      button('Edit', 'task', x.name) + (x.paused ? run('Start', ['task', 'start', x.name]) :
        button('Try it out', 'taskRun', x.name) + run('Stop', ['task', 'stop', x.name]))) +
    facts({
      Sites: x.sites?.join(', ') || 'Only commands',
      Limit: (x.a_day || 50) + ' in 24 hours',
      Timeout: x.timeout || (x.kind === 'agent' ? '4h' : '20m'),
      Model: x.model || 'Default',
    }) +
    section('Instructions', markdown(x.prompt)) +
    files({ 'Answer shape': x.shape || '{"text":"…"}' }) +
    section('Recent requests', join(recent.map(r =>
      line(r.key, [[r.site || r.by, time(r.made), cap(r.status), r.machine].filter(Boolean).join(' · '), r.problem].filter(Boolean),
        link(r.link, 'Open thread'))
    )) || line('No recent requests', 'Try the task or ask from an app.')) +
    separate(remove('task', x))
  );
}

const workRows = items =>
  join(items.map(w =>
    line(
      w.key,
      [cap(w.status), w.project, w.machine + away(w.machine), w.commit?.slice(0, 12)].filter(Boolean).join(' · '),
      go('Details', 'work:' + w.key) + link(w.link, 'Open thread')
    )
  ));

function workPage(w) {
  return (
    detail('work', w) +
    line(cap(w.status), [w.project, w.machine + away(w.machine), time(w.made)].join(' · '), link(w.link, 'Open thread')) +
    (w.problem || w.status === 'unconfirmed'
      ? line(w.status === 'unconfirmed' ? 'Check T3 Code' : 'Needs a look', w.problem || 'The agent may already have started.')
      : '') +
    facts({
      Folder: w.dir, Attempts: w.attempt, Base: w.base, Commit: w.commit, Model: w.model,
      'Started by': w.by, Ended: time(w.ended), Repository: w.isolated ? 'Isolated' : 'Project worktree',
      'When it ends': w.then,
    }) +
    group(button('Show attempts', 'attempts', w.key), run('Retry', ['work', 'retry', w.key])) +
    separate(remove('work', w))
  );
}

function sitePage(x) {
  const st = x.state,
    cmd = (label, verb, ...a) => run(label, ['site', verb, x.name, ...a]);
  const gateway = x.public ? s.network.gateway : x.on;
  const entry = !x.public ? 'Tailscale certificate' : s.network.route === 'tunnel' ? 'Cloudflare tunnel' : 'HTTPS';
  const cert = st.cert
    ? ' · Certificate valid until ' +
      new Date(st.cert).toLocaleDateString([], { day: 'numeric', month: 'short', year: 'numeric' })
    : '';
  const steps = st.steps || [];
  const hops = [
    { what: 'Address', name: address(x).replace(/^https:\/\//, ''), text: access(x) },
    {
      what: gateway === x.on ? 'Gateway and machine' : 'Gateway',
      name: 'LYNK on ' + gateway,
      text: entry + ' · Port ' + (x.public ? 443 : x.port) + cert,
    },
  ];
  if (gateway !== x.on) hops.push({ what: 'Machine', name: x.on, text: 'HTTPS over Tailscale on port ' + x.port });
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
        : 'Passed'
      : st.state === 'unhealthy'
        ? st.text || 'Failed'
        : st.state;
  hops.push({
    what: folder ? 'Folder' : x.to ? 'Dev server' : 'Container',
    name: target,
    text: [
      x.health || (folder ? 'index.html' : '/'),
      checked ? result + ' · ' + time(st.checked) : 'No check reported',
      checked && st.took_ms ? st.took_ms + ' ms' : '',
    ]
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
  return (
    detail('sites', x) +
    line(
      address(x),
      [
        access(x),
        st.state === 'live' ? 'Live' : st.state || 'Waiting',
        st.failures ? many(st.failures, 'failed check') : '',
        st.text,
        x.until ? 'Expires ' + time(x.until) : 'No expiry',
        st.disk_error ? badDisk : '',
      ]
        .filter(Boolean)
        .join(' · '),
      link(address(x)) + cmd('Logs', 'logs')
    ) +
    (x.repo
      ? line('Repository', [x.repo + '#' + (x.ref || 'HEAD'), x.dir].filter(Boolean))
      : x.source_folder && !x.to
        ? line('Source folder', x.source_folder + ' on ' + x.source_machine)
        : '') +
    (live?.repo ? line('Live commit', [live.repo + '#' + live.ref, live.dir, live.commit].filter(Boolean)) : '') +
    group(
      cmd('Publish again', 'publish'),
      button('Edit site', 'siteSettings', x.name),
      cmd(x.public ? 'Make private' : 'Make public', x.public ? 'private' : 'public'),
      button(s.passwords[x.name] ? 'Change password' : 'Password', 'password', x.name) +
        (s.passwords[x.name] ? cmd('Remove password', 'set', '--no-password') : ''),
      x.until ? cmd('Keep', 'keep') : button('Set expiry', 'expiry', x.name),
      move(x),
      st.undo ? cmd('Undo the restore', 'restore', '--undo') : '',
      x.stopped || (st.state === 'waiting' && !st.undo) ? cmd('Start', 'start') : ''
    ) +
    join(copying.map(([on, p]) => line(p.action + ' on ' + on + (p.resumed ? ', went on where it was' : ''), done(p)))) +
    section('Route', route(hops)) +
    section(
      'Last publish',
      steps.length
        ? route(
            steps.map(t => ({
              what: t.name,
              name: t.state === 'done' ? spent(t) || 'Done' : t.state === 'failed' ? 'Failed' : 'Now',
              text: t.state === 'done' ? '' : t.text,
            }))
          ) + (steps.some(t => t.state === 'failed') ? cmd('View log', 'logs') : '')
        : ''
    ) +
    section(
      'Containers',
      join(
        (st.containers || []).map(c =>
          line(
            c.service,
            [c.image, c.state, c.health, c.memory ? bytes(c.memory) : '', ...(c.ports || [])]
              .filter(Boolean)
              .join(' · '),
            cmd('Service logs', 'logs', c.service)
          )
        )
      )
    ) +
    section(
      'Versions',
      join(
        (st.versions || []).map(v =>
          line(
            'Version ' + v.n,
            [v.commit, v.dirty ? 'Local changes' : '', time(v.at), v.by, v.note, v.copy && 'Backup before upgrade ' + v.copy]
              .filter(Boolean)
              .join(' · '),
            v.n === x.version ? 'Live' : cmd('Go back', 'rollback', String(v.n))
          )
        )
      )
    ) +
    section(
      'Environment',
      line('Keys', (st.env || []).join(', ') || 'No keys', button('Set keys', 'siteKey', x.name)) +
        join((st.keys || []).filter(k => !k.set).map(k => line(k.name, ['Missing · ' + k.need, k.why].filter(Boolean).join(' · '))))
    ) +
    section(
      'Storage',
      line(
        bytes(st.data_size || 0),
        [
          x.backup?.to,
          when ? words(when) + ' ' + (schedule[0] || s.network.zone || '') : '',
          st.next_backup ? 'Next backup ' + time(st.next_backup) : '',
          st.last_backup ? 'Last backup ' + time(st.last_backup) : 'No backup reported',
        ]
          .filter(Boolean)
          .join(' · '),
        button('Configure', 'backup', x.name) +
          (x.backup?.to ? cmd('Back up', 'backup') + button('Restore', 'restore', x.name) : '')
      ) +
        join((x.data || []).map(f => line(f.host, f.inside))) +
        join((st.left || []).map(f => line('Left on disk · ' + f.name, f.host + ' · Previously at ' + f.inside))) +
        line(
          'Backups and saved copies',
          (st.before || []).length
            ? 'A restore or a move kept the files it replaced'
            : 'What backups, restores and moves kept, on every machine',
          button('View', 'saved', x.name)
        )
    ) +
    section(
      'Generated files',
      files(st.files) +
        line(x.compose || x.docker || x.dir || x.kind, x.project, button('View files', 'files', x.name))
    ) +
    separate(x.stopped ? '' : cmd('Stop', 'stop'), remove('site', x))
  );
}

function projectPage(x) {
  const hasCheckout = m => {
    const co = m.parts.projects?.[x.name];
    return co && co.problem !== 'missing or different repository';
  };
  const missing = s.machines.filter(m => !hasCheckout(m));
  return (
    detail('projects', x) +
    line(
      x.repo,
      [x.dir, x.live ? 'Live services use the main checkout. Use a worktree for changes.' : '']
        .filter(Boolean)
        .join(' · '),
      button('Edit', 'editProject', x.name) + run('Show', ['project', 'show', x.name])
    ) +
    section(
      'Services',
      join(
        (x.services || []).map(service =>
          line(service.name, [service.port ? 'Port ' + service.port : '', service.env].filter(Boolean).join(' · '))
        )
      )
    ) +
    join(
      s.machines.filter(hasCheckout).map(m => {
        const co = m.parts.projects?.[x.name],
          env = m.parts.env?.[x.name],
          copies = m.parts.databases?.[x.name] || [];
        return section(
          e(m.name) + away(m.name),
          line(
            co.dir,
            co.problem ||
              `${co.branch} · ${co.ahead} ahead · ${co.behind} behind · ${co.changed} changed · ${many(co.worktrees, 'worktree')}`,
            run('Sync', ['project', 'sync', '--here'], m.name) +
              (!co.problem ? run('Prepare', ['project', 'ready'], m.name, x.name) : '')
          ) +
            line(
              'Keys',
              env
                ? [
                    env.shared + ' shared',
                    ...['missing', 'differs', 'waiting'].map(k =>
                      env[k]?.length ? k + ' ' + env[k].join(', ') : ''
                    ),
                  ]
                    .filter(Boolean)
                    .join(' · ')
                : 'No shared keys',
              (x.live ? '<small>Use a worktree to change keys on a live project.</small>' : '') +
                button('Manage keys', 'keys', [m.name, x.name])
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
                    ? join(
                        ['reset', 'rm'].map(v =>
                          button(v === 'rm' ? 'Remove' : 'Reset', 'run', {
                            machine: m.name,
                            project: x.name,
                            copy: named ? undefined : c.name,
                            argv: ['db', v, ...(named ? [name] : [])],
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
    (missing.length
      ? line(
          'Not on ' + missing.map(m => m.name).join(', '),
          'Sync brings all eligible repositories to the machine.',
          join(
            missing
              .filter(m => m.online && !x.not_on?.includes(m.name))
              .map(m => run('Sync to ' + m.name, ['project', 'sync', '--here'], m.name))
          )
        )
      : '') +
    separate(remove('project', x))
  );
}
function serverPage(x) {
  return (
    detail('servers', x) +
    line(
      x.kind,
      [x.machine + away(x.machine), x.memory ? bytes(x.memory) : '', ...(x.ports || [])]
        .filter(Boolean)
        .join(' · ')
    ) +
    line(x.command, x.dir || x.note) +
    group(
      ...(x.can || []).map(v =>
        v === 'move'
          ? move(x)
          : run(v === 'rm' ? 'Remove' : v[0].toUpperCase() + v.slice(1), ['server', v, x.name], x.machine)
      )
    )
  );
}
const pages = {
  home,
  settings,
  add,
  projects: () =>
    head('Projects', button('Add a project', 'project')) +
    join(items('project').map(x => row('project:' + x.name, x.name, x.repo))) +
    (s.projects.length ? '' : empty('No projects', 'Add a Git repository to get started.')),
  servers: () => head('Servers') + (servers() || empty('No servers', 'Servers appear here when they start.')),
  sites: () =>
    head('Sites', group(button('Domain', 'domain'), button('Create a site', 'site'))) +
    (siteRows(items('site')) || empty('No sites', alone('Sites') || 'Publish a folder, a repository, a project or a server.')),
  crons: () =>
    head('Crons', button('Create a cron', 'cron')) +
    (cronRows(items('cron')) || empty('No crons', alone('Crons') || 'Schedule a command to run here.')),
  hooks: () =>
    head('Hooks', button('Create a hook', 'hook')) +
    (hookRows(items('hook')) || empty('No hooks', alone('Hooks') || 'Run a command when something arrives.')),
  tasks: () =>
    head('Tasks', button('Create a task', 'task')) +
    (taskRows(items('task')) || empty('No tasks yet', 'Give an app a question it can ask an agent.')),
  work: () =>
    head('Work') +
    (workRows(items('work')) || empty('No work yet', 'Tasks started with lynk work add will appear here.')),
  runners: () =>
    head('Runners', button('Add a runner', 'runner')) +
    (runnerRows(items('runner')) ||
      empty('No runners', 'Run the GitHub Actions jobs of your repositories on your own machines.')),
  commands: () =>
    head('Commands') +
    (commandRows() || empty('No commands yet', 'Commands started here will appear as they run.')),
};
const details = { cron: cronPage, hook: hookPage, task: taskPage, work: workPage, runner: runnerPage, site: sitePage, project: projectPage, server: serverPage };
export const validPage = k =>
  Object.hasOwn(pages, k) || !!machine(k) || Object.hasOwn(details, s.resources[k]?.type);
export function networkPage() {
  const k = ui.at;
  if (k === 'artifacts') return '';
  const m = machine(k),
    x = thing(k);
  const body = m ? machinePage(m) : x && Object.hasOwn(details, x.type) ? details[x.type](x) : pages[k]();
  return `<div class="page network ${m ? 'machine' : ''}">${body}</div>`;
}
