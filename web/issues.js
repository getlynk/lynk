// What needs a look, told so that a person knows what happened, what it means and what to do.
// The hub finds the problems (internal/status). Its reports have the rest of the story.
import { snapshot as s, ago, diskSize, cap, due, many, thing } from './data.js';
import { esc as e } from './dom.js';
import { icon } from './icons.js';
import { button, follow, link, names, run, time } from './controls.js';

const on = name => s.machines.find(m => m.name === name);
const since = at => (at && !String(at).startsWith('0001') ? cap(ago(new Date(at))) : '');
export const lasted = ns => (ns >= 6e10 ? Math.round(ns / 6e10) + '\u00a0min' : Math.max(1, Math.round(ns / 1e9)) + '\u00a0s');
const sentence = text => text && cap(text.trim()).replace(/([^.!?…])$/, '$1.');
/** Why a service or command stopped, without the words of systemd. */
export const stopped = why =>
  ({
    'exit-code': 'Stopped with an error',
    timeout: 'Took too long',
    'oom-kill': 'Ran out of memory',
    signal: 'Crashed',
    'core-dump': 'Crashed',
    watchdog: 'Stopped responding',
    'start-limit-hit': 'Failed too many times in a row',
  })[why] || cap(why || 'Stopped with an error');

// The lines of a failed run that say more than its exit code.
export const lastWords = run => (run?.tail || '').split('\n').filter(l => l.trim() && !/^exit status \d+$/.test(l.trim())).slice(-4).join('\n');
/** What went wrong in a run, in a sentence. */
export const failure = r => (r.why ? sentence(r.why) : `It stopped with an error (code ${r.exit})${r.duration ? ' after ' + lasted(r.duration) : ''}.`);

const copy = (name, host) => on(host)?.parts.projects?.[name] || {};
function copyState(name, host) {
  const x = copy(name, host);
  if (x.problem) return x.problem === 'missing or different repository' ? 'The folder is missing or holds another repository' : cap(x.problem);
  return cap(
    [x.changed && many(x.changed, 'edited file'), x.ahead && many(x.ahead, 'commit') + ' not pushed', x.behind && x.behind + ' behind GitHub']
      .filter(Boolean)
      .join(', ')
  );
}

/** Is there another machine online that can take something from this one? */
export const canTake = host => names().some(n => n !== host);
/** Why the hub can't be backed up now, and what to press. */
export function hubCopy() {
  if (canTake(s.network.hub)) return { why: '', act: button('Back up', 'hubBackup') };
  const others = s.machines.filter(m => m.name !== s.network.hub).map(m => m.name);
  return others.length
    ? { why: `Bring ${others.join(' or ')} back online first.`, act: '' }
    : { why: 'It needs a second machine.', act: '<button class="sb" data-go="add">Add a machine</button>' };
}

/** What to do about a site whose disk reports errors. Its data can only go to another machine that answers. */
export function badDisk(site) {
  const { name, on: host, backup } = site;
  const free = canTake(host);
  const disk = `The disk of ${host} reported errors`;
  const move = button('Move', 'move', { type: 'site', name, machine: host });
  if (names().includes(backup?.to))
    return {
      text: disk + '. Back the site up now. If that fails, move it to another machine.',
      acts: [run('Back up now', ['site', 'backup', name]), move],
    };
  if (backup?.to)
    return {
      text: `${disk}, and ${backup.to}, which keeps its backups, does not answer. ` + (free ? 'Choose another machine for them, or move the site.' : `Bring ${backup.to} back online first.`),
      acts: free ? [button('Change backup', 'backup', name), move] : [run('Check ' + backup.to, ['machine', 'doctor', backup.to])],
    };
  return {
    text: disk + ', and this site has no backup. ' + (free ? 'Choose a machine for one now, or move the site.' : 'No other machine is online to take its data. Bring one online or add one.'),
    acts: free
      ? [button('Set up backup', 'backup', name), move]
      : ['<button class="sb" data-go="add">Add a machine</button>'],
  };
}

// The hooks whose deliveries come through this machine that way.
function reached(host, route) {
  const list = s.hooks.filter(h =>
    route === 'private' ? h.on === host : h.via === route && (route === 'domain' ? s.network.gateway : s.network.funnel?.on) === host
  );
  return list.length && `Deliveries to ${list.length > 3 ? many(list.length, 'hook') : list.map(h => h.name).join(', ').replace(/, ([^,]+)$/, ' and $1')}`;
}

/* One story for each code. `to` is the page that has all of it. */
function freeSpace(host) {
  const m = on(host);
  const primary = m?.disk?.disks?.[0];
  const total = primary?.total ?? m?.facts.disk;
  const free = primary?.free ?? m?.facts.disk_free;
  return total && free != null ? `${diskSize(free)} of ${diskSize(total)} is free.` : '';
}
const previewDisk = host => run('See what can go', ['disk', 'clean', '--dry-run'], host);
const cleanDisk = host => run('Clean up', ['disk', 'clean'], host);

const stories = {
  cron_failed({ name }) {
    const x = thing('cron:' + name);
    const last = x?.state.last?.[0];
    if (!last || x.state.problem) return { title: name + ' can’t run', text: sentence(x?.state.problem) };
    return {
      title: name + ' failed',
      when: since(last.start),
      text: failure(last) + (x.state.next ? ` It runs again ${due(new Date(x.state.next))}.` : ''),
      proof: lastWords(last),
      acts: [button('Show output', 'output', ['cron', name, last.id]), run('Run again', ['cron', 'run', name])],
    };
  },
  cron_missed({ name }) {
    const x = thing('cron:' + name) || { state: {} };
    return {
      title: name + ' missed its run',
      when: since(x?.state.next),
      text: `It was due then and has not started. ${x.on || 'The machine'} may have been asleep or busy.`,
      acts: [run('Run now', ['cron', 'run', name])],
    };
  },
  hook_failed({ name }) {
    const x = thing('hook:' + name);
    const last = x?.state.last?.[0];
    if (!last || x.state.problem) return { title: name + ' can’t run', text: sentence(x?.state.problem) };
    return {
      title: name + ' failed',
      when: since(last.start),
      text: 'The command for its last delivery did not work. ' + failure(last),
      proof: lastWords(last),
      acts: [
        button('Show output', 'output', ['hook', name, last.id]),
        run('Repeat', ['hook', 'run', name, '--id', last.id]),
      ],
    };
  },
  service_down({ name, host }) {
    const group = on(host)?.watched.find(w => w.name === name);
    const down = group?.down || [];
    return {
      title: down.length === 1 ? `${down[0].name.replace(/\.service$/, '')} is down` : `${down.length || 'Some'} parts of ${name} are down`,
      when: since(down.map(d => d.since).sort()[0]),
      text: `${name} runs on ${host}.`,
      list: down.map(d => [d.name.replace(/\.service$/, ''), [stopped(d.what), d.detail].filter(Boolean).join(': '), since(d.since)]),
      acts: [
        run('Show logs', ['machine', 'watch', 'logs', name], host),
        run('Mute', ['machine', 'watch', 'hide', name], host),
      ],
      to: on(host)?.id,
    };
  },
  runner_problem({ name, fix }) {
    const x = thing('runner:' + name);
    const github = x?.repo ? link('https://github.com/' + x.repo, 'Open on GitHub') : '';
    const failed = !x?.state.problem && x?.runs.find(r => r.state === 'failed' || r.problem);
    if (!failed) return { title: `Runner ${name} can’t take jobs`, text: sentence(fix.about), acts: [github] };
    return {
      title: `Runner ${name} did not start`,
      when: since(failed.since),
      text: (sentence(failed.problem) || `It stopped on ${failed.machine} before it took a job.`) + ' LYNK tries again by itself.',
      acts: [button('Show output', 'output', ['runner', name, failed.id]), github],
    };
  },
  work_problem({ name }) {
    const w = thing('work:' + name) || {};
    return {
      title: name + ({ failed: ' failed', waiting: ' waits for an answer', unconfirmed: ' may not have started' }[w.status] || ' needs a look'),
      when: since(w.ended || w.made),
      text:
        w.status === 'unconfirmed'
          ? [sentence(w.problem), 'Check T3 Code first. The agent may be at work already.'].filter(Boolean).join(' ')
          : sentence(w.problem) || (w.status === 'waiting' ? 'The agent has a question. Answer it in its thread.' : 'Open the thread to see how far the agent got.'),
      acts: [link(w.link, 'Open in T3') || button('Show attempts', 'attempts', w.key), w.status === 'waiting' ? '' : run('Retry', ['work', 'retry', name])],
    };
  },
  task_problem({ name }) {
    const last = (s.looks[s.network.hub]?.parts?.tasks || []).find(r => r.task === name && ['failed', 'question', 'unconfirmed'].includes(r.status)) || {};
    return {
      title: name + (last.status === 'question' ? ' has a question' : last.status === 'failed' ? ' gave no answer' : ' may not have started'),
      when: since(last.made),
      text: [sentence(last.problem) || 'The app that asked is still without a result.', { failed: '', question: 'Answer it in its thread.' }[last.status] ?? 'Check T3 Code first. The agent may be at work already.'].filter(Boolean).join(' '),
      acts: [link(last.link, 'Open in T3')],
    };
  },
  site_disk: ({ name, site }) => ({
    title: `The data of ${name} can’t be read`,
    ...(site ? badDisk(site) : { text: 'Its disk reported errors.' }),
  }),
  site_problem: ({ name, site, fix }) => ({
    title: name + ({ failed: ' could not start', waiting: ' is not up yet' }[site?.state.state] || ' does not answer'),
    when: since(site?.state.checked),
    text: fix.about === site?.state.state ? 'Its log says more.' : sentence(fix.about),
    acts: [run('Show log', ['site', 'logs', name]), run('Publish again', ['site', 'publish', name])],
  }),
  site_move: ({ name, site }) => ({ title: name + ' waits for its move to finish', text: `It starts again once the machines agree where it runs. Both have to be online.`, acts: [run('Check ' + (site?.on || 'the machine'), ['machine', 'doctor', ...(site?.on ? [site.on] : [])])] }),
  restore_interrupted: ({ name }) => ({
    title: `Restoring ${name} was interrupted`,
    text: 'The site stays off until this is settled. Undo brings back the data from before the restore.',
    acts: [run('Undo the restore', ['site', 'restore', name, '--undo'])],
  }),
  keys_missing: ({ name, site }) => ({
    title: name + ' needs keys',
    text: `${(site?.state.keys || []).filter(k => k.need === 'required' && !k.set).map(k => k.name).join(', ') || 'Some'} must be set before the next version can start. The one that runs now keeps running.`,
    acts: [button('Set keys', 'siteKey', name)],
  }),
  certificate: ({ name, site }) => ({
    title: `The certificate of ${name} runs out`,
    text: `Browsers will warn visitors from ${time(site?.state.cert)}. LYNK renews it by itself when the address can be reached.`,
    acts: [site?.public ? button('Check domain', 'domain') : '', site?.on ? run('Check ' + site.on, ['machine', 'doctor', site.on]) : ''],
  }),
  site_backup: ({ name, site }) => ({
    title: name + ' has no fresh backup',
    text: site?.state.last_backup ? `The last one worked ${ago(new Date(site.state.last_backup))}.` : 'None has worked so far.',
    acts: [run('Back up now', ['site', 'backup', name])],
  }),
  machine_away: ({ host }) => ({
    title: host + ' does not answer',
    when: on(host)?.seen ? 'Last seen ' + ago(on(host).seen * 1e3) : '',
    text: 'It should always be on. What runs there is off or can’t be seen until it is back.',
    acts: [run('Check it', ['machine', 'doctor', host])],
  }),
  disk_full: ({ host, fix }) => {
    const primary = on(host)?.disk?.disks?.[0];
    const isHome = !primary || !fix.about?.includes(' is nearly full') || fix.about.startsWith(primary.mount + ' ');
    return {
      title: host + ' is almost full',
      to: 'disk:' + host,
      text: [sentence(fix.about), isHome ? freeSpace(host) : '', isHome ? 'Crons, sites and agents may fail.' : 'Automatic cleanup does not touch separate data disks.'].filter(Boolean).join(' '),
      acts: isHome ? [previewDisk(host), cleanDisk(host)] : [],
    };
  },
  disk_tmp_full: ({ host }) => ({
    title: host + ': temporary folder is nearly full',
    to: 'disk:' + host,
    text: '/tmp is nearly full. Jobs that need temporary files may fail.',
    acts: [previewDisk(host), cleanDisk(host)],
  }),
  disk_tight: ({ host, fix }) => ({
    title: host + ' is getting low on disk space',
    to: 'disk:' + host,
    text: sentence(fix.about) || freeSpace(host),
    acts: [previewDisk(host)],
  }),
  disk_regrowth: ({ host, fix }) => {
    const isPool = fix.about?.startsWith('/');
    return {
      title: host + ' is filling up quickly',
      to: 'disk:' + host,
      text: [sentence(fix.about), isPool ? 'Automatic cleanup does not touch separate data disks.' : ''].filter(Boolean).join(' '),
      acts: isPool ? [] : [previewDisk(host)],
    };
  },
  doctor: ({ host, fix }) => ({
    title: [host, fix.what.split(' · ').slice(1).join(' · ')].filter(Boolean).join(': '),
    text: sentence(fix.about),
    acts: [run(fix.command.includes('--fix') ? 'Repair' : 'Check again', fix.command.split(' ').slice(1))],
  }),
  hook_gateway: ({ host, fix, route = fix.what.split(' · ')[1] || 'its address' }) => ({
    // One for each way in, such as the domain and the private address.
    title: `Hooks can’t reach ${host} through ${{ private: 'its private address', domain: 'your domain', funnel: 'Tailscale Funnel' }[route] || route}`,
    icon: 'webhook',
    to: 'hooks',
    text: `${/^the private address does not answer$/i.test(fix.about) ? '' : sentence(fix.about) + ' '}${reached(host, route) || 'Deliveries that come this way'} fail until it works.`,
    acts: [run('Check ' + host, ['machine', 'doctor', host])],
  }),
  settings_behind: ({ host }) => ({
    title: host + ' works with old settings',
    text: 'It has not taken over the last changes from the hub.',
    acts: [run('Check it', ['machine', 'doctor', host])],
  }),
  versions_apart: () => ({
    title: 'The machines run different versions of LYNK',
    list: s.machines.filter(m => m.online).map(m => [m.name, m.version || 'Not known', '']),
    acts: [run('Update all', ['admin', 'update', '--all'])],
  }),
  // Recovering a hub is done in a terminal, never with a button here.
  hub_conflict: ({ fix }) => ({
    title: 'Two machines act as the hub',
    text: 'Each has its own settings, keys and artifacts, and changes can end up on either. Compare both before you recover one. What only the other one has may be lost.',
    proof: fix.command,
  }),
  hub_move: ({ fix }) => ({
    title: 'Moving the hub was interrupted',
    text: `Bring the new hub back online and the move goes on. Only if that machine is lost, run this on ${s.network.hub}. Changes made on the new hub since then may be lost.`,
    proof: fix.command,
  }),
  hub_paused: () => ({
    title: 'Changes wait while the hub moves',
    text: 'Settings, keys and artifacts can’t be changed until the move is done.',
    acts: [run('Check it', ['machine', 'doctor', s.network.hub])],
  }),
  hub_backup_missing: () => ({
    title: 'The hub has no backup',
    text: `Your settings, keys and artifacts exist only on ${s.network.hub}. If its disk breaks, they are gone. ${hubCopy().why}`.trim(),
    acts: [hubCopy().act],
    to: 'settings',
  }),
  hub_backup: ({ fix }) => ({
    title: 'The backup of the hub is late',
    text: [sentence(fix.about), hubCopy().why].filter(Boolean).join(' '),
    to: 'settings',
    acts: [hubCopy().act, run('Backup status', ['admin', 'backup', '--status'])],
  }),
};

// What a command is about: the thing, and the machine it is on.
function subject(fix) {
  const [, noun, verb, ...rest] = fix.command.split(' ');
  const i = rest.indexOf('--on');
  const name = (verb === 'watch' ? rest[1] : rest[0]?.startsWith('--') ? '' : rest[0]) || '';
  if (noun === 'disk') {
    const host = i >= 0 ? rest[i + 1] : name;
    return { fix, noun, host, name: name || host };
  }
  return { fix, noun, name, host: i >= 0 ? rest[i + 1] : noun === 'machine' ? name : '', site: noun === 'site' && thing('site:' + name) };
}

const ICONS = { disk: 'hard-drive', cron: 'calendar-clock', hook: 'webhook', site: 'globe', runner: 'workflow', work: 'message-square', task: 'list', project: 'app-window' };
const quiet = fix => fix.severity === 'warning';

export function failureAgent(key, fix = s.fixes?.find(f => f.key === key) || s.muted?.find(f => f.key === key)) {
  if (!key || !fix?.agent) return;
  const [noun, name, group] = key.split('/');
  let act = link(fix.link, 'Open in T3');
  if (fix.send) {
    const argv = noun === 'watch' ? ['machine', 'watch', 'fix', group] : [noun, 'fix', name];
    act += run('Send an agent', argv, noun === 'watch' ? name : undefined);
  }
  if (fix.agent === 'none') return { title: 'No agent was sent', why: sentence(fix.why), act };
  let title = fix.agent === 'working' ? 'An agent is on it' : 'An agent looked · ' + time(fix.at);
  if (noun === 'cron' && fix.agent === 'looked') {
    const x = thing('cron:' + name);
    const runs = x?.state.last || [];
    const a = on(x?.on)?.parts.agents?.find(a => a.key === key && !a.solved);
    if (a?.run && runs[0]?.exit && runs[0].id !== a.run)
      title = 'An agent looked at an earlier failure · ' + time(runs.find(r => r.id === a.run)?.start || a.since);
  }
  return { title, why: '', act };
}

function issue(fix) {
  const about = subject(fix);
  const { noun, name, host } = about;
  const story = stories[fix.code]?.(about) || {
    title: fix.what,
    text: sentence(fix.about),
    acts: [follow(fix, {}, 'Look into it') || `<code>${e(fix.command)}</code>`],
  };
  const agent = fix.agent && failureAgent(fix.key, fix);
  if (agent) {
    story.agent = [agent.title, agent.why].filter(Boolean).join(' · ');
    const acts = story.acts ||= [];
    if (fix.agent !== 'none') acts.unshift(agent.act);
    else if (fix.code === 'service_down') acts.splice(1, 0, agent.act);
    else acts.push(agent.act);
  }
  const id = noun + ':' + name;
  return { key: fix.code + ' ' + fix.what, icon: ICONS[noun] || (on(host)?.always === false ? 'laptop' : 'server'), quiet: quiet(fix), to: thing(id) ? id : on(host)?.id, ...story };
}

// The same trouble with many projects is one thing to understand.
function projects(fixes, broken) {
  return {
    key: 'projects ' + broken,
    icon: 'app-window',
    quiet: !broken,
    title: many(fixes.length, 'project folder') + (broken ? ' can’t be updated' : (fixes.length === 1 ? ' is' : ' are') + ' not up to date'),
    text: broken
      ? 'Look at the folder on that machine before you sync the project.'
      : (fixes.length === 1 ? 'It has' : 'They have') + ' changes that are not on GitHub, so LYNK does not touch the folder. Push what you want to keep. LYNK catches up by itself after that.',
    rows: fixes.map(({ name, host }) => ({ to: 'project:' + name, title: name, host, text: copyState(name, host) })),
  };
}

export function issues() {
  const fixes = s.fixes || [];
  const apart = fixes.filter(f => f.code === 'project_conflict');
  const groups = [true, false].map(broken => [apart.map(subject).filter(x => !!copy(x.name, x.host).problem === broken), broken]);
  return [...fixes.filter(f => !apart.includes(f)).map(issue), ...groups.filter(([list]) => list.length).map(g => projects(...g))];
}

const title = x =>
  x.to
    ? `<button class="told" data-go="${e(x.to)}"><b>${e(x.title)}</b>${icon('chevron-right')}</button>`
    : `<div class="told"><b>${e(x.title)}</b></div>`;

export const issueMarkup = x => `<article class="issue ${x.quiet ? 'quiet' : ''}" data-k="issue-${e(x.key || x.title)}">
    ${icon(x.icon)}
    <div>
      ${title(x)}
      ${x.when ? `<small>${e(x.when)}</small>` : ''}
      ${x.text ? `<p>${e(x.text)}</p>` : ''}
      ${x.proof ? `<pre>${e(x.proof)}</pre>` : ''}
      ${x.list?.length ? `<ul>${x.list.map(([name, what, when]) => `<li><b>${e(name)}</b><span>${e(what)}</span><small>${e(when)}</small></li>`).join('')}</ul>` : ''}
      ${
        x.rows
          ? `<ul>${x.rows
              .map(r => `<li><button data-go="${e(r.to)}"><b>${e(r.title)}</b><small>${e(r.host)}</small><span>${e(r.text)}</span>${icon('chevron-right')}</button></li>`)
              .join('')}</ul>`
          : ''
      }
      ${x.agent ? `<small>${e(x.agent)}</small>` : ''}
      ${x.acts?.some(Boolean) ? `<div class="tools">${x.acts.join('')}</div>` : ''}
    </div>
  </article>`;
