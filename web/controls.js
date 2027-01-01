import { $, TICK, esc as e, toast, trouble, dialogHeader, setupDialog, copyBox } from './dom.js';
import { snapshot as s, thing, bytes } from './data.js';
import { macs, waiting } from './simulators.js';
const capital = text => text.replace(/^./, c => c.toUpperCase());
export const words = when => capital(s.descriptions[when] || when);
const modal = document.createElement('dialog');
modal.id = 'edit';
setupDialog(modal);
document.body.append(modal);
// Closing a dialog also forgets one-time secrets, deliveries and logs.
modal.addEventListener('close', () => {
  if (!modal.open) modal.replaceChildren();
});
const local = Intl.DateTimeFormat().resolvedOptions().timeZone;
export const time = (date, zone = local, seconds = false) =>
  date
    ? new Date(date).toLocaleString([], {
        timeZone: zone,
        month: 'short',
        day: 'numeric',
        hour: 'numeric',
        minute: '2-digit',
        ...(seconds ? { second: '2-digit' } : {}),
      })
    : '';
export const names = () => s.machines.filter(m => m.online).map(m => m.name);
export const address = x =>
  s.addresses[x.name] ||
  (x.public
    ? 'https://' + (x.host || x.name + '.' + s.network.domain)
    : 'https://' + s.machines.find(m => m.name === x.on)?.host + ':' + x.port);
export const group = (...actions) => `<div class="tools">${actions.join('')}</div>`;
export const link = (url, label = 'Open') =>
  /^(https?|t3|t3-thread):\/\//i.test(url) ? `<a class="sb" href="${e(url)}" rel="noopener" target="_blank">${e(label)}</a>` : '';
/** One row. `bad` marks its first text as trouble. */
export const line = (title, text, actions = '', bad = false) =>
  `<div class="entry"><div><b>${e(title)}</b>${[text].flat().map((x, i) => `<small class="${bad && !i ? 'warn' : ''}">${e(x)}</small>`).join('')}</div>${actions ? group(actions) : ''}</div>`;
export const button = (label, action, value, look = 'sb') =>
  `<button type="button" class="${look}" data-action="${action}" data-value="${e(JSON.stringify(value ?? ''))}">${e(label)}${TICK}</button>`;
export const run = (label, argv, machine, project, look) => button(label, 'run', { argv, machine, project }, look);
// Only offer complete, single commands. Never interpret shell syntax or copy
// the input, password or delivery of the previous request into a new one.
export function follow(step, request = {}, label = step.command) {
  const { command, ask } = step;
  if (typeof command !== 'string' || !/^lynk [a-z]+ [a-z-]+( [a-z0-9_./-]+)*$/.test(command)) return '';
  const [, noun, verb, ...args] = command.split(' ');
  if (['join', 'setup', 'uninstall', 'recover', 'open', 'publish', 'set'].includes(verb)) return '';
  if (['db', 'env'].includes(noun) && !request.project) return '';
  if (args.includes('--new-secret') || args.includes('-')) return '';
  return button(label, 'follow', { argv: [noun, verb, ...args], machine: request.machine, project: request.project, ask });
}

export const files = list =>
  (Array.isArray(list) ? list : Object.entries(list || {}).map(([name, text]) => ({ name, text })))
    .map(f => `<details><summary>${e(f.name)}</summary><pre>${e(f.text)}</pre></details>`)
    .join('');
export const route = hops =>
  `<ol class="route">${(hops || []).map(h => `<li><small>${e(h.what)}</small><b>${e(h.name)}</b><small>${e(h.text)}</small></li>`).join('')}</ol>`;
export const markdown = text =>
  `<div class="readme">${e(text)
    .split('\n')
    .map(l =>
      l
        .replace(/^#{1,6} (.+)/, '<h3>$1</h3>')
        .replace(/^[-*] /, '• ')
        .replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>')
        .replace(/\x60([^\x60]+)\x60/g, '<code>$1</code>')
    )
    .join('\n')}</div>`;

const field = (label, name, value = '', attrs = '') =>
  `<label>${e(label)}<input name="${name}" value="${e(value)}" ${attrs}></label>`;
const area = (label, name, value = '', attrs = '', rows = attrs ? 1 : 5) =>
  `<label>${e(label)}<textarea name="${name}" rows="${rows}" ${attrs}>${e(value)}</textarea></label>`;
const select = (label, name, items, value) =>
  `<label>${e(label)}<select name="${name}">${items
    .map(item => {
      const [key, title] = Array.isArray(item) ? item : [item, item];
      return `<option value="${e(key)}" ${value === key ? 'selected' : ''}>${e(title)}</option>`;
    })
    .join('')}</select></label>`;
const required = 'required';
const nameField = (value = '', fixed = false) =>
  field('Name', 'name', value, 'required pattern="[a-z0-9][a-z0-9\\-]{0,40}" ' + (fixed ? 'readonly' : ''));
const secret = label => field(label, 'secret', '', 'type="password" autocomplete="new-password" required');
const flag = (k, v) => (v ? ['--' + k, v] : []);
const quote = x => (/^[\w.:/@-]+$/.test(x) ? x : "'" + x.replaceAll("'", "'\\''") + "'");
const command = ({ argv, machine, project, copy }) =>
  (machine ? 'On ' + machine + (project ? ' in ' + project : '') + (copy ? ', copy ' + copy : '') + '\n' : '') +
  'lynk ' +
  argv
    .map((arg, i) => (['--webhook', '--ntfy'].includes(argv[i - 1]) && arg !== 'off' ? 'URL' : quote(arg)))
    .join(' ');
const order = (...argv) => ({ argv });

// Commands leaves out what can hold a secret or text from outside.
const lookAfter = (argv = []) =>
  argv[0] !== 'hook' || !['add', 'set', 'run'].includes(argv[1])
    ? 'Check Commands before trying again.'
    : argv[1] === 'run'
      ? 'It may still run. Check the runs of the hook before trying again.'
      : 'Check the hook before trying again. If you did not see its secret, make a new one.';

export async function execute(request, report = () => {}) {
  const limit = ['hook show', 'site tools'].includes(request.argv?.slice(0, 2).join(' ')) ? 6 << 20 : 2_000_000;
  let out = '',
    errors = '',
    exit;
  try {
    const response = await (request.id
      ? fetch('/api/run/' + encodeURIComponent(request.id))
      : fetch('/api/run', {
          method: 'POST',
          headers: { 'X-Lynk': '1', 'Content-Type': 'application/json' },
          body: JSON.stringify(request),
        }));
    if (!response.ok) {
      const problem = JSON.parse(response.headers.get('X-Lynk-Problem') || '{}');
      return { ok: false, text: await response.text(), next: problem.next };
    }
    const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
    let tail = '';
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      const lines = (tail + value).split('\n');
      tail = lines.pop();
      for (const json of lines) {
        const f = JSON.parse(json);
        if (f.exit != null) exit = f.exit;
        if (f.out) out = (out + f.out).slice(-limit);
        if (f.err) errors = (errors + f.err).slice(-80_000);
        if (f.out || f.err) report(f.out || f.err, !!f.err);
      }
    }
    if (exit == null) throw Error('Connection lost. ' + lookAfter(request.argv));
    return { ok: exit === 0, exit, out, errors, text: request.argv?.includes('--password') ? errors : errors + out };
  } catch (error) {
    return { ok: false, text: error.message };
  }
}

function box(title, html, footer = '', risky = false) {
  const body = `<div class="say">${html}</div>`;
  modal.innerHTML = dialogHeader(title, modal.id) + (footer ? `<form>${body}${footer}</form>` : body);
  if (!modal.open) modal.showModal();
  const cancel = $('[data-cancel]', modal);
  const field = $('input:not([readonly], .tick *),textarea,select', modal);
  (risky ? cancel : field || $('[data-dismiss]', modal)).focus();
}

function editor(title, html, build, submit = 'Save', success, risky = false) {
  box(
    title,
    `<div class="fields">${html}</div><details class="command"><summary>Show command</summary><pre></pre></details>
     <p role="status"></p><pre class="output"></pre>`,
    `<footer class="btns"><button type="button" class="btn" data-cancel>Cancel</button><button class="btn k">${e(submit)}${TICK}</button></footer>`,
    risky
  );
  const form = $('form', modal);
  const values = () => Object.fromEntries(new FormData(form));
  const preview = $('.command pre', modal);
  const status = $('[role=status]', form);
  const log = $('.output', form);
  const send = $('.k', form);
  form.addEventListener('input', () => (form.dataset.dirty = 'yes'));
  form.oninput = () => {
    if (form.checkValidity() || !form.elements.settings) preview.textContent = command(build(values()));
  };
  form.oninput();
  if (
    form.querySelector('select[name=to]:empty, select[name=machine]:empty') ||
    (title === 'Back up the hub' && names().every(n => n === s.network.hub))
  ) {
    send.disabled = true;
    status.textContent = 'No other machine is online.';
  }
  form.onsubmit = async event => {
    event.preventDefault();
    if (send.disabled) return;
    const data = values(),
      req = build(data);
    if (
      req.argv[1] === 'rm' &&
      req.argv.includes('--data') &&
      !confirm('Permanently delete all managed data for ' + req.argv[2] + '? This cannot be undone.')
    )
      return;
    send.disabled = true;
    const update = req.argv[0] === 'admin' && req.argv[1] === 'update' && !req.argv.includes('--check');
    const target = req.machine || s.network.hub;
    const before = s.looks[target]?.version;
    send.textContent = 'Running…';
    status.classList.remove('warn');
    status.textContent = update ? 'LYNK restarts…' : 'Running…';
    log.textContent = '';
    status.scrollIntoView({ block: 'start' });
    const hookEdit = req.argv[0] === 'hook' && ['add', 'set', 'public', 'private'].includes(req.argv[1]);
    // Keep streaming and one-time output in text mode. For ordinary actions
    // ask the CLI for the error and its remedies in the same request.
    const json = req.argv.includes('--json');
    const wrap = !req.copy && !json && !update && !hookEdit && !req.argv.includes('--password') &&
      !['logs', 'run', 'watch', 'settings'].includes(req.argv[1]);
    const end = req.argv.indexOf('--');
    const argv = [...req.argv];
    if (wrap) argv.splice(end < 0 ? argv.length : end, 0, '--json');
    const request = wrap ? { ...req, argv } : req;
    const response = await execute(request, (chunk, err) => {
      if (!hookEdit && !req.argv.includes('--password') && (!(wrap || json) || err))
        log.textContent = (log.textContent + chunk).slice(-80000);
      if (log.textContent && !log.scrollTop) log.scrollIntoView({ block: 'nearest' });
      log.scrollTop = log.scrollHeight;
    });
    if (!form.isConnected) return;
    let next = (response.next || []).map(step => follow(step, req)).filter(Boolean);
    if ((wrap || json) && response.out) {
      try {
        const answer = JSON.parse(response.out);
        if (Array.isArray(answer.next)) next = answer.next.map(step =>
          follow(step, req) || (step?.command ? `<code>${e(step.command)}</code>` : '')
        ).filter(Boolean);
        if (wrap || answer.error) {
          response.out = answer.error || (answer.text || []).join('\n');
          response.text = response.errors + response.out;
          log.textContent = response.text;
        }
      } catch {
        if (wrap) log.textContent = response.text;
      }
    }
    for (const input of form.querySelectorAll('[type=password]')) input.value = '';
    send.disabled = false;
    if (update && (response.ok || response.exit == null || response.exit === 3)) {
      send.disabled = true;
      const until = Date.now() + 120000;
      while (
        form.isConnected &&
        modal.open &&
        (!s.looks[target]?.version || before === s.looks[target]?.version) &&
        Date.now() < until &&
        !/up to date|already|· latest/i.test(response.text)
      )
        await new Promise(resolve => setTimeout(resolve, 500));
      const version = s.looks[target]?.version;
      status.textContent =
        version && version !== before
          ? 'LYNK restarted · ' + before + ' → ' + version
          : 'Version unchanged · ' + before;
      send.textContent = submit;
      send.disabled = false;
      return;
    }
    send.textContent = submit;
    if (response.exit === 3 && req.argv[0] === 'hook' && ['add', 'public'].includes(req.argv[1])) {
      const url = response.text.match(/https:\/\/login\.tailscale\.com\/f\/funnel(?:\?node=[\w.+%~-]+)?/)?.[0];
      if (url) {
        status.innerHTML = `<a href="${e(url)}" target="_blank" rel="noopener">Approve Funnel in Tailscale</a>, then try again.`;
        send.textContent = 'Try again';
        log.textContent = '';
        return;
      }
    }
    if (!response.ok && !(response.exit === 3 && (req.argv[1] === 'domain' || hookEdit && success))) {
      status.classList.add('warn');
      status.textContent = response.exit === 3 ? 'Needs a look' : 'Failed';
      log.textContent = response.text;
      if (next.length) status.insertAdjacentHTML('beforeend', group(...next));
      status.scrollIntoView({ block: 'start' });
      send.disabled = false;
      return;
    }
    delete form.dataset.dirty;
    status.textContent = 'Done';
    if (log.textContent) status.scrollIntoView({ block: 'start' });
    if (success && modal.open) {
      try {
        success(response, data);
      } catch (err) {
        log.textContent = response.text;
        status.textContent = err.message;
        send.disabled = false;
      }
    } else if (
      modal.open &&
      ![
        'logs',
        'list',
        'show',
        'run',
        'status',
        'doctor',
        'watch',
        'ready',
        'sync',
        'agents',
        'backup',
        'clean',
      ].includes(req.argv[1]) &&
      !req.argv.includes('--test') &&
      !req.argv.includes('--status')
    ) {
      modal.close();
      toast('Saved');
    }
  };
  return form;
}

function start(req, label, ask = false) {
  const [noun, verb, name] = req.argv;
  if (verb === 'fix' || (verb === 'watch' && name === 'fix')) {
    const watch = verb === 'watch';
    const target = watch ? req.argv[3] : name;
    const x = thing(noun + ':' + target);
    const on = watch ? req.machine : noun === 'disk' ? target : noun === 'runner' ? s.network.hub : x.on;
    const host = s.machines.find(m => m.name === on);
    const project = watch ? host?.watch?.[target]?.project : x?.project;
    const folder = ['cron', 'hook'].includes(noun) ? x.dir : '';
    const where = project
      ? 'in a new worktree of ' + project + ' on ' + on
      : 'on ' + on + (folder ? ' in ' + folder : '');
    return editor(
      'Send an agent to ' + target + '?',
      noun === 'disk'
        ? '<p>It looks at disk use on ' + e(on) + ' without deleting files by hand. You can follow it in T3 Code.</p>'
        : '<p>It looks into the failure and may change files ' + e(where) + '. You can follow it in T3 Code.</p>',
      () => req,
      'Send agent',
      response => {
        const [title, url] = response.out.trim().split('\n');
        box(title, '<p>Follow it or talk to it in T3 Code.</p>' + group(link(url, 'Open in T3')));
      },
      true
    );
  }
  const addressChange = noun === 'hook' && ['public', 'private'].includes(verb);
  if (noun === 'site' && verb === 'rm' && !req.argv.includes('--gone'))
    return editor(
      'Remove ' + name + '?',
      '<p>The address, deployment and saved versions will be removed. Managed data stays unless you choose to delete it.</p>' +
        select('Managed data', 'data', [
          ['keep', 'Keep data'],
          ['delete', 'Delete data too'],
        ]),
      v => (v.data === 'delete' ? order('site', 'rm', name, '--data') : req),
      'Remove site', undefined, true
    );
  const open = req.argv.includes('--no-password');
  const every = req.argv.includes('--all');
  const risky = ask || open || (
    (['rm', 'reset', 'refresh', 'restore', 'rollback', 'undo', 'hub', 'public', 'clean', 'update'].includes(
      req.argv[1]
    ) ||
      (noun === 'site' && verb === 'backup') ||
      (['site', 'server'].includes(noun) && verb === 'stop') ||
      (noun === 'hook' && verb === 'run') ||
      (['site', 'hook'].includes(noun) && verb === 'private') ||
      (noun === 'work' && verb === 'retry')) &&
    !req.argv.includes('--dry-run')
  );
  const lost =
    req.argv[1] === 'rm' &&
    {
      db: 'This removes the local database copy.',
      machine: 'Move or remove its crons, sites and hooks first, including any Funnel for public hooks. Files stay on the machine.',
      site: 'LYNK will forget this site. Its data stays on the machine and in the backups.',
      project: 'LYNK will stop managing this project. Existing checkouts stay on disk.',
      simulator: 'The simulator and everything on it will be deleted.',
      runner: 'GitHub no longer sends jobs with this label here. Workflows that ask for it wait until you change them.',
      cron: 'The schedule and readme will be removed. Run history stays available.',
      hook: req.argv.includes('--gone')
        ? 'LYNK will remove the hook, readme and secret. The old machine keeps any waiting deliveries and may run them until it learns of the change.'
        : 'LYNK will remove the hook, readme and secret. Waiting deliveries will stay in history without running.',
      task: 'Apps will lose access to this task. Threads already started can still finish.',
      work: 'The same key can start another agent. If the repository is isolated, it will be deleted too.',
      posthog: 'LYNK will forget this connection and its saved API key. The project stays in PostHog.',
    }[req.argv[0]];
  const about = {
    'hook public': 'This hook will accept requests from the internet. Give the new address to the sender.',
    'hook private': 'Only devices in your Tailscale network will be able to call this hook.',
    'hook run': 'Run this delivery again? The command can repeat changes it made before.',
    'work retry': 'Check T3 Code first. If the agent already started, two agents may work on the same task.',
    'site set': `${thing('site:' + name)?.public ? 'Anyone on the internet' : 'Every device in your Tailscale network'} can open the site without a password.`,
    'site public': `Anyone on the internet can open the site${s.passwords[name] ? ' with the password' : ''}.`,
    'site private': 'Only devices in your Tailscale network will be able to open the site.',
    'site rollback': 'The site runs the code of that version again. Its data stays as it is now.',
    'admin update': req.argv.includes('--back')
      ? 'Every machine goes back to the LYNK it had before the last update.'
      : (every ? 'Every machine' : req.machine || s.network.hub) + ' installs the newest LYNK. Publishing or moving a site finishes first.',
    'site stop': 'Its address no longer answers until you start the site again.',
    'server stop': label === 'Turn off' ? 'What is on it stays.' : 'What runs there ends, and its address no longer answers.',
    'db reset': `${req.what} is replaced by a fresh copy. Changes made in it are lost.`,
    'disk clean': req.argv.includes('--tier') && req.argv.includes('moderate')
      ? 'Removes package caches, native builds, merged or broken worktrees and, if enabled, unused tagged Docker images.'
      : 'Unused generated files go, and finished worktrees whose work is pushed. Active work stays.',
    'db refresh': 'LYNK makes a new clean template from the source. Copies that exist keep their data.',
    'site clean': `${req.what} will be deleted for good. The data of the running site and folders of your own stay.`,
    'site backup': req.argv.includes('--rm')
      ? `${req.what || 'This backup'} will be deleted for good.`
      : 'The site may stop briefly while its data is copied.',
    'site restore': 'The data goes back to how it was before the interrupted restore.',
  }[noun + ' ' + verb];
  const say = risky ? about || (ask ? 'This can destroy or take over something. Check the command before continuing.' : '') : '';
  const action = verb === 'rm' ? 'Remove ' + ({ db: 'database', posthog: 'connection' }[noun] || noun)
    : noun === 'hook' && verb === 'run' ? 'Run again'
    : verb === 'backup' && req.argv.includes('--rm') ? 'Delete backup'
    : noun === 'site' && verb === 'clean' ? (label.includes('this') ? 'Delete copy' : 'Delete copies')
    : verb === 'clean' ? 'Clean up'
    : noun === 'db' && verb === 'reset' ? 'Reset copy'
    : label.startsWith('lynk ') ? capital(verb)
    : label;
  const heading = {
    'site public': `Make ${name} public?`,
    'site private': `Make ${name} private?`,
    'hook public': `Make ${name} public?`,
    'hook private': `Make ${name} private?`,
    'site set': open && `Remove the password of ${name}?`,
    'site backup': !req.argv.includes('--rm') && `Back up ${name}?`,
    'disk clean': req.machine && `Clean up ${req.machine}?`,
    'db refresh': req.project && `Refresh the template of ${req.project}?`,
    'admin update': !req.argv.includes('--back') && `Update LYNK on ${every ? 'every machine' : req.machine || s.network.hub}?`,
  }[noun + ' ' + verb];
  const form = editor(
    (risky && heading) || (lost ? 'Remove ' + (req.title || req.argv[2] || 'this worktree copy') + '?' : req.title ? label + ' ' + req.title + '?' : noun === 'work' || (verb === 'stop' && risky) ? label + ' ' + name + '?' : label),
    lost
      ? '<p>' +
          lost +
          (req.argv.includes('--gone') ? ' Only continue if the original machine is gone for good.' : '') +
          '</p>'
      : say
        ? '<p>' + say + '</p>'
        : '',
    () => ({ ...req, title: undefined, what: undefined }),
    risky ? action : 'Run again',
    addressChange
      ? r => savedHook(r, name, thing('hook:' + name)?.verify, true)
      : noun === 'hook' && verb === 'rm'
        ? r => box('Hook removed', '<pre>' + e(r.text) + '</pre>')
        : noun === 'work' && verb === 'retry'
          ? r => box('Retry ' + name, '<pre>' + e(r.text) + '</pre>')
          : undefined,
    risky
  );
  if (!risky) form.requestSubmit();
}
function replay(id) {
  box('Command output', '<pre class="output"></pre><p role="status">Running…</p>');
  const out = $('pre', modal),
    status = $('p', modal);
  execute({ id }, text => {
    out.textContent += text;
  }).then(r => {
    status.textContent = r.ok ? 'Done' : r.exit != null ? 'Failed' : r.text;
  });
}

const readmeFields = x =>
  '<p>Describe the purpose, inputs, expected output and how to recover from a failure.</p>' +
  group(...['Heading', 'Bold', 'List', 'Code', 'Preview'].map(k => button(k, 'format', k))) +
  area('Readme (required) · Markdown', 'readme', x.readme) +
  '<small id="rule" aria-live="polite"></small>' +
  '<div id="preview" hidden></div>';

function readmeForm(form) {
  const f = form.elements;
  f.readme.required = true;
  f.readme.placeholder = 'What runs and why\nWhat it reads and writes\nWhat failure means and how to fix it';
  f.readme.setAttribute('aria-describedby', 'rule');
  f.readme.oninput = () => {
    const words = f.readme.value.toLowerCase().match(/\S+/g) || [];
    const distinct = new Set(words).size;
    const rule = 'At least 15 words, including 10 different words.';
    $('#rule', form).textContent = rule + ' ' + words.length + ' words · ' + distinct + ' different';
    f.readme.setCustomValidity(words.length >= 15 && distinct >= 10 ? '' : rule);
    $('#preview').innerHTML = markdown(f.readme.value);
  };
  f.readme.oninput();
  if (!f.on) return;
  function reason() {
    const fit = s.machines.find(m => m.name === f.on.value)?.facts.groups?.crons;
    $('#why', form).textContent =
      fit?.why || s.choice?.why || 'Choose the available machine with the most room. Prefer breaks close ties.';
  }
  f.on.onchange = reason;
  reason();
  fetch('/api/state?place=crons')
    .then(r => r.json())
    .then(v => {
      if (v.choice && form.isConnected) {
        s.choice = v.choice;
        reason();
      }
    })
    .catch(() => {});
}

// Only plain output has the signing secret or the complete URL. JSON deliberately omits it.
function savedHook(response, name, verify, showAddress = false) {
  const address = response.out.match(/^https:\/\/\S+/m)?.[0];
  if (!address) throw Error('Check the hook before trying again.');
  const full = verify === 'url' && !address.endsWith('/[secret]');
  const value = full ? address.split('/').at(-1) : response.out.match(/^Secret \(shown once\)\s+(\S+)/m)?.[1];
  const warnings = response.errors.trim();
  if (!value && !warnings && !showAddress) {
    modal.close();
    return toast('Saved');
  }
  box(
    name,
    (value ? '<p>Copy this now. LYNK won’t show the secret again.</p>' : '') +
      copyBox('address', address) + (value ? copyBox('secret', value) : '') +
      '<p>' + (full ? 'Paste the full address at the sender and keep it private.' :
        value ? 'Paste the address and signing secret at the sender.' :
        !showAddress ? '' : verify === 'url' ? 'Replace [secret] with the secret already at the sender.' : 'Update the address at the sender.') + '</p>' +
      (warnings ? '<pre>' + e(warnings) + '</pre>' : '')
  );
}

function task(name) {
  const x = thing('task:' + name) || {};
  const form = editor(
    name ? 'Edit task' : 'Create a task',
    nameField(name, !!name) +
      area('Owner’s instructions', 'prompt', x.prompt, required, 5) +
      select('Kind', 'kind', [['text', 'Locked text'], ['agent', 'Full agent in a worktree']], x.kind) +
      select('Project for a full agent', 'project', [['', 'Choose a project'], ...s.projects.map(p => p.name)], x.project) +
      '<p>A full agent can change files and use tools. Only private sites can ask for one.</p>' +
      area('Sites · one name per line', 'sites', x.sites?.join('\n'), '', 2) +
      '<p>Publish a container again to give it the site key.</p>' +
      field('Starts in 24 hours', 'limit', x.a_day || 50, 'type="number" required min="1"') +
      field('Timeout', 'timeout', x.timeout || '20m', required) +
      field('Provider/model (optional)', 'model', x.model) +
      area('Answer shape · JSON Schema (optional)', 'shape', x.shape),
    v => ({
      argv: [
        'task', name ? 'set' : 'add', name || v.name, '--prompt', '-', '--kind', v.kind,
        '--project', v.project || '', '--a-day', v.limit, '--timeout', v.timeout, '--model', v.model,
        '--shape', v.shape.trim() ? 'json:' + v.shape.trim() : '', ...list('site', v.sites, x.sites),
      ],
      stdin: v.prompt,
    }),
    name ? 'Save' : 'Create'
  );
  const f = form.elements;
  const update = () => {
    f.project.required = f.kind.value === 'agent';
    f.project.disabled = f.project.closest('label').hidden = !f.project.required;
    form.oninput();
  };
  f.kind.onchange = () => {
    f.timeout.value = f.kind.value === 'agent' ? '4h' : '20m';
    update();
  };
  update();
}

function hook(name) {
  const x = thing('hook:' + name) || {};
  const form = editor(
    name ? 'Edit hook' : 'Create a hook',
    nameField(name, !!name) +
      area('Command', 'command', x.command, required, x.command?.split('\n').length) +
      select('Project', 'project', [['', 'No project'], ...s.projects.map(p => p.name)], x.project) +
      (name ? '' : select('Who can reach it', 'access', [['private', 'Only the network'], ['public', 'Public on the internet']])) +
      select('Who may call it', 'verify', Object.entries(s.proofs), x.verify || 'standard') +
      '<p id="proof-note"></p>' +
      readmeFields(x) +
      '<details><summary>More options</summary>' +
      field('Folder', 'dir', x.dir) +
      (name ? '' : select('Machine', 'on', [['', 'Best one'], ...names()]) + '<p id="why"></p>') +
      area('Filters · one FIELD=VALUE per line, all must match', 'only', x.only?.join('\n')) +
      select('While running', 'queue', [['all', 'Keep every delivery'], ['latest', 'Keep only the newest waiting']], x.queue) +
      field('Time limit', 'timeout', x.timeout || '1h', required) +
      select('On failure', 'failure', [['tell', 'Notify me'], ['nothing', 'Do nothing']], x.on_fail) +
      field('Sender’s secret file on ' + s.network.hub + ' (optional)', 'file', '', 'pattern="/.+" placeholder="Absolute path"') +
      '</details>',
    v => ({
      argv: [
        'hook', name ? 'set' : 'add', name || v.name, '--readme', '-',
        ...(v.access === 'public' ? ['--public'] : []),
        ...flag('on', v.on), '--project', v.project, '--dir', v.dir, '--verify', v.verify,
        ...list('only', v.only, x.only), '--queue', v.queue, '--timeout', v.timeout, '--on-fail', v.failure,
        ...(v.file ? ['--secret-file', v.file] : name && v.verify !== x.verify ? ['--new-secret'] : []),
        name ? '--command' : '--', v.command,
      ],
      stdin: v.readme,
    }),
    name ? 'Save' : 'Create',
    (r, v) => savedHook(r, name || v.name, v.verify, !name)
  );
  readmeForm(form);
  const f = form.elements;
  f.only.placeholder = 'header.x-github-event=push\nref=refs/heads/main';
  f.verify.onchange = () => {
    const method = f.verify.value;
    f.file.disabled = f.file.closest('label').hidden = method === 'url';
    $('#proof-note', form).textContent = [
      method === 'standard' && 'Use this for PostHog.',
      method === 'github' && 'Choose application/json at GitHub.',
      method === 'url' && 'Treat the address like a password.',
      name && method !== x.verify && 'Changing verification replaces the secret immediately.',
    ].filter(Boolean).join(' ');
    form.oninput();
  };
  f.verify.onchange();
}

function posthog() {
  const form = editor(
    'Connect PostHog',
    nameField() +
      field('Project ID', 'id', '', 'type="number" min="1" required') +
      select('Region', 'region', [['us', 'United States'], ['eu', 'Europe'], ['host', 'Self-hosted']]) +
      field('PostHog host', 'host', '', 'type="url" placeholder="https://…"') +
      secret('Personal API key') + '<p>Allow Endpoint read and Query read for this project only.</p>',
    v => ({
      argv: ['posthog', 'add', v.name, '--id', v.id, ...(v.region === 'host' ? ['--host', v.host] : ['--region', v.region]), '--key-file', '-'],
      stdin: v.secret,
    }),
    'Connect'
  );
  const { region, host } = form.elements;
  region.onchange = () => {
    host.required = region.value === 'host';
    host.disabled = host.closest('label').hidden = !host.required;
  };
  region.onchange();
}

function cron(name, duplicate = false) {
  const x = s.crons.find(c => c.name === name) || {},
    edit = !!name && !duplicate;
  const presets = [
    ['0 9 * * *', 'Every morning'],
    ['0 9 * * 1-5', 'Weekdays'],
    ['0 9 * * 1', 'Every Monday'],
    ['0 * * * *', 'Hourly'],
    ['*/15 * * * *', 'Every 15 minutes'],
    ['', 'Custom'],
  ];
  const when = x.when || presets[0][0];
  const form = editor(
    edit ? 'Edit cron' : duplicate ? 'Duplicate cron' : 'Create a cron',
    nameField(duplicate ? '' : name) +
      select('Project', 'project', [['', 'No project'], ...s.projects.map(p => p.name)], x.project) +
      field('Folder', 'dir', x.dir) +
      area('Command', 'command', x.command, required, x.command?.split('\n').length) +
      select(
        'Machine',
        'on',
        [...(edit ? [] : [['', 'Best one']]), ...new Set([...names(), ...(x.on ? [x.on] : [])])],
        x.on
      ) +
      '<p id="why"></p>' +
      select('Schedule', 'preset', presets, presets.some(p => p[0] === when) ? when : '') +
      field('Cron expression', 'when', when, required) +
      field('Time zone', 'zone', x.zone || s.network.zone || local, required) +
      '<div id="times" aria-live="polite"></div>' +
      readmeFields(x) +
      '<details><summary>More options</summary>' +
      field('Time limit', 'timeout', x.timeout || '1h', required) +
      select(
        'Missed runs',
        'missed',
        [
          ['skip', 'Skip'],
          ['run', 'Run once when back'],
        ],
        x.missed
      ) +
      select(
        'On failure',
        'failure',
        [
          ['tell', 'Let an agent explain it'],
          ['fix', 'Let an agent fix it'],
          ['nothing', 'Do nothing'],
        ],
        x.on_fail
      ) +
      '</details>',
    v => ({
      argv: [
        'cron',
        edit ? 'set' : 'add',
        edit ? name : v.name,
        ...(edit && v.name !== name ? ['--name', v.name] : []),
        '--when',
        v.when,
        '--zone',
        v.zone,
        '--readme',
        '-',
        ...flag('on', v.on),
        '--project',
        v.project,
        '--dir',
        v.dir,
        '--timeout',
        v.timeout,
        '--missed',
        v.missed,
        '--on-fail',
        v.failure,
        edit ? '--command' : '--',
        v.command,
      ],
      stdin: v.readme,
    }),
    edit ? 'Save' : 'Create'
  );
  const f = form.elements;
  readmeForm(form);
  let timer;
  let turn = 0;
  const show = async () => {
    const mine = ++turn;
    const zone = f.zone.value;
    try {
      const r = await fetch('/api/state?' + new URLSearchParams({ when: f.when.value, zone }));
      const { description, runs, error, field, local: cronTimes } = await r.json();
      if (turn !== mine) return;
      if (error) {
        f[field || 'when'].setCustomValidity(error);
        $('#times', form).textContent = error;
        return;
      }
      f.when.setCustomValidity('');
      let canonical;
      try {
        canonical = new Intl.DateTimeFormat('en', { timeZone: zone }).resolvedOptions().timeZone;
      } catch {}
      const zones = canonical === local ? [local] : [local, zone];
      $('#times', form).innerHTML =
        `<b>${e(capital(description))}</b><small>Next five runs</small><table><thead><tr>` +
        zones.map(z => `<th scope="col">${e(z)}</th>`).join('') +
        '</tr></thead><tbody>' +
        runs
          .map(
            (t, i) =>
              '<tr>' +
              zones.map(z => `<td>${e(z === local || canonical ? time(t, z) : cronTimes[i])}</td>`).join('') +
              '</tr>'
          )
          .join('') +
        '</tbody></table>';
    } catch (err) {
      if (turn !== mine || !form.isConnected) return;
      $('#times', form).textContent = err.message;
      (f.preset.value ? f.zone : f.when).setCustomValidity(err.message);
    }
  };
  function schedule() {
    clearTimeout(timer);
    turn++;
    f.when.setCustomValidity('');
    f.zone.setCustomValidity('');
    timer = setTimeout(show, 150);
  }
  f.preset.onchange = () => {
    f.when.closest('label').hidden = !!f.preset.value;
    if (f.preset.value) f.when.value = f.preset.value;
    else if (document.activeElement === f.preset) f.when.focus();
    schedule();
    form.oninput();
  };
  f.when.oninput = f.zone.oninput = schedule;
  f.preset.onchange();
}
function format(kind) {
  const field = $('[name=readme]', modal);
  if (kind === 'Preview') {
    $('#preview').hidden = !$('#preview').hidden;
    field.oninput();
    return;
  }
  const mark = { Heading: '# ', Bold: '**', List: '- ', Code: String.fromCharCode(96) }[kind];
  const selection = field.value.slice(field.selectionStart, field.selectionEnd) || 'Text';
  field.setRangeText(
    mark + selection + (mark.endsWith(' ') ? '' : mark),
    field.selectionStart,
    field.selectionEnd,
    'select'
  );
  field.dispatchEvent(new Event('input', { bubbles: true }));
  field.focus();
}

function history() {
  const req = order('admin', 'history', '--json');
  const form = editor(
    'Change history',
    '',
    () => req,
    'Load history',
    r => {
      const data = JSON.parse(r.out);
      const rows = data.history || data.changes;
      if (!rows) throw Error('History');
      box(
        'Change history',
        rows
          .map(p =>
            line(
              p.why || p.Why,
              (p.by || p.By) + ' · ' + time(p.at || p.At),
              run('Undo', ['admin', 'undo', p.rev || p.Rev])
            )
          )
          .join('') || 'No changes yet.'
      );
    }
  );
  form.requestSubmit();
}

function site() {
  const servers = Object.values(s.resources)
    .filter(t => t.type === 'server' && !t.stopped)
    .flatMap(t => (t.ports || []).map(port => [t.machine + ':' + port, t.name + ' · ' + t.machine + ':' + port]));
  function publish(v) {
    const server = v.server?.split(':');
    const repo = v.source === 'Repository';
    const machine = repo ? s.network.hub : v.source === 'Server' ? server?.[0] : v.from;
    let src = v.folder;
    if (repo) src = v.repository;
    if (v.source === 'Server') src = server[1];
    if (v.source === 'Project') src = s.looks[machine]?.parts.projects?.[v.project]?.dir;
    if (!repo && /^[\w.-]+\/[\w.-]+$/.test(src)) src = './' + src;
    return {
      machine,
      argv: [
        'site',
        'publish',
        v.name,
        src || '',
        ...flag('dir', repo && (v.dir || '.')),
        ...flag('on', v.source === 'Server' ? machine : v.on),
        ...(v.access === 'Public' ? ['--public'] : []),
      ],
    };
  }
  const form = editor(
    'Create a site',
    nameField() +
      select('Source', 'source', [
        'Folder',
        'Repository',
        ...(s.projects.length ? ['Project'] : []),
        ...(servers.length ? ['Server'] : []),
      ]) +
      select('Source machine', 'from', names(), s.network.hub) +
      field('Folder', 'folder', '', required) +
      field('Repository without credentials', 'repository', '', 'placeholder="OWNER/REPO#branch or Git address"') +
      field('Folder in repository (optional)', 'dir', '', 'placeholder="."') +
      select(
        'Project',
        'project',
        s.projects.map(p => p.name)
      ) +
      select('Running server', 'server', servers) +
      select('Publish on', 'on', [['', 'Best one'], ...names()]) +
      select('Access', 'access', ['Private', 'Public']),
    v => {
      const req = publish(v);
      req.argv.push('--dry-run', '--json');
      return req;
    },
    'Show plan',
    (r, v) => {
      const data = JSON.parse(r.out),
        p = data.plan || data;
      const markup =
        line('Found', (p.found || []).join(' · ')) +
        line(p.machine, p.why) +
        line(p.address, p.who) +
        route(p.route) +
        line('Upload', bytes(p.upload || 0)) +
        files(p.files) +
        (p.warnings || []).map(w => `<p class="warn">${e(w)}</p>`).join('');
      const req = publish({ ...v, on: p.machine || v.on });
      const trust = data.code === 'repo_not_trusted';
      if (trust) req.argv.push('--trust');
      const warning = trust ? `<p class="warn">${e(data.next[0].why)}</p>` : '';
      editor(
        'Publish ' + v.name,
        markup + warning + '<div id="progress"></div>',
        () => req,
        trust ? 'Trust and publish' : 'Publish'
      );
      $('#progress').dataset.site = v.name;
    }
  );
  const f = form.elements;
  f.source.onchange = () => {
    const source = f.source.value.toLowerCase();
    for (const k of ['folder', 'repository', 'dir', 'project', 'server', 'on', 'from']) {
      let hidden = k !== source;
      if (k === 'dir') hidden = source !== 'repository';
      if (k === 'on') hidden = source === 'server';
      if (k === 'from') hidden = source === 'server' || source === 'repository';
      f[k].closest('label').hidden = hidden;
      f[k].required = !hidden && !['on', 'dir'].includes(k);
    }
    const missing = f.source.value === 'Project' && !s.looks[f.from.value]?.parts.projects?.[f.project.value];
    f.project.setCustomValidity(missing ? 'Choose a machine that has this project.' : '');
    form.oninput();
  };
  f.from.onchange = f.project.onchange = f.source.onchange;
  f.source.onchange();
}
function domain() {
  const n = s.network;
  const form = editor(
    'Public domain',
    field('Base domain', 'base', n.domain, required) +
      select(
        'Route',
        'route',
        [
          ['port', 'Open port 443'],
          ['tunnel', 'Cloudflare tunnel'],
        ],
        n.route
      ) +
      select('Gateway', 'gateway', names(), n.gateway) +
      field('Tunnel token (optional)', 'file', '', 'type="password" autocomplete="new-password"') +
      '<p>Use a port if the gateway accepts inbound HTTPS. A tunnel works behind a router. Copy the DNS record into your provider and check again.</p>',
    v => ({
      stdin: v.route === 'tunnel' ? v.file : '',
      argv: [
        'site',
        'domain',
        v.base,
        '--route',
        v.route,
        '--gateway',
        v.gateway,
        ...(v.route === 'tunnel' && v.file ? ['--token-file', '-'] : []),
        '--json',
      ],
    }),
    'Check domain',
    (r, v) => {
      const data = JSON.parse(r.out),
        d = data.domain || data;
      const record = d.record;
      const text =
        typeof record === 'string'
          ? record
          : [record?.type, record?.name, record?.value].filter(Boolean).join(' ');
      box(
        'Domain checks',
        (d.dns?.length
          ? d.dns
              .map(row =>
                line(
                  'DNS record',
                  row.type + ' · ' + row.name + ' · ' + row.value,
                  '<button class="sb" data-copy="' + e(row.value) + '">Copy value</button>'
                )
              )
              .join('')
          : line(
              'DNS record',
              text || data.text?.join('\n'),
              text ? `<button class="sb" data-copy="${e(text)}">Copy</button>` : ''
            )) +
          (d.text || [])
            .filter(t => t !== text)
            .map(t => line(t, ''))
            .join('') +
          (d.checks || [])
            .map(c => line(c.name, (c.ok ? 'Passed · ' : 'Check · ') + (c.text || c.why || '')))
            .join('') +
          button('Check again', 'domain')
      );
    }
  );
  const f = form.elements;
  f.route.onchange = () => {
    f.file.closest('label').hidden = f.route.value !== 'tunnel';
  };
  f.route.onchange();
}
function keys([machine, name]) {
  const form = editor(
    'Keys for ' + name,
    field('Environment file', 'file', '.env', required) +
      select(
        'Action',
        'verb',
        thing('project:' + name).live
          ? [['list', 'List keys']]
          : [
              ['list', 'List keys'],
              ['set', 'Set value'],
              ['share', 'Share key'],
              ['take', 'Use shared value'],
              ['keep', 'Keep my value'],
              ['local', 'Keep local'],
              ['rm', 'Stop sharing'],
              ['pull', 'Apply shared values'],
            ]
      ) +
      select('Conflict', 'replace', [
        ['', 'Keep both changes'],
        ['yes', 'Replace shared value'],
      ]) +
      field('Key name', 'key') +
      secret('Value'),
    v => ({
      machine,
      project: name,
      argv: [
        'env',
        v.verb,
        ...(v.key ? [v.key] : []),
        ...(v.verb === 'share' && v.replace ? ['--replace'] : []),
        '--file',
        v.file,
      ],
      stdin: v.verb === 'set' ? v.secret : '',
    }),
    'Apply'
  );
  const f = form.elements;
  f.verb.onchange = () => {
    f.replace.closest('label').hidden = f.verb.value !== 'share';
    f.secret.closest('label').hidden = f.secret.disabled = f.verb.value !== 'set';
    f.key.closest('label').hidden = f.key.disabled = ['list', 'pull'].includes(f.verb.value);
    f.key.required = !f.key.disabled;
    form.oninput();
  };
  f.verb.onchange();
}

const hours = n => field('Hours from now', 'hours', n, 'type="number" min="1" max="72" required');
function simulator() {
  const devices = kind => [...new Set(macs().flatMap(m => Object.values(m.parts.simulators[kind] || {}).flat()))];
  const iphones = devices('systems'),
    androids = devices('android');
  const taken = [...waiting(), ...Object.values(s.resources).filter(x => x.type === 'simulator')].map(x => x.name);
  let free = 'phone';
  for (let i = 2; taken.includes(free); i++) free = 'phone-' + i;
  const build = v => order('simulator', 'add', v.name, '--hours', v.hours, ...(v.device === 'android' ? ['--android'] : v.device ? ['--device', v.device] : []), ...(androids.includes(v.device) ? ['--android'] : []), ...(v.on ? ['--on', v.on] : []));
  const form = editor(
    'Add a simulator',
    nameField(free) +
      select('Device', 'device', [...(iphones.length ? [['', 'The newest iPhone']] : []), ...(androids.length ? [['android', 'The newest Android phone']] : []), ...iphones, ...androids]) +
      select('Machine', 'on', [['', 'The one with the most room'], ...macs().map(m => m.name)]) +
      hours(2) +
      '<p>Then it is removed with everything on it. If no machine has room now, it waits for its turn.</p>',
    build,
    'Add'
  );
  // Its card shows how it goes, and that can take minutes.
  form.onsubmit = async event => {
    event.preventDefault();
    const { argv } = build(Object.fromEntries(new FormData(form)));
    modal.close();
    const { ok, out, text } = await execute(order(...argv, '--json'));
    let why = text;
    try {
      why = JSON.parse(out).error;
    } catch {}
    if (!ok && !why?.includes('was withdrawn')) trouble(argv[2], why);
  };
}

function runner(name) {
  const x = thing('runner:' + name) || {};
  const machines = Object.fromEntries((x.on || []).map(m => [m, true]));
  const form = editor(
    name ? 'Edit runner' : 'Add a runner',
    nameField(name, !!name) +
      field('Repository or organisation', 'repo', x.repo, required + ' list="repos" placeholder="OWNER/NAME"') +
      '<datalist id="repos">' +
      s.projects.map(p => `<option value="${e(p.repo.replace(/^.*github\.com[:/]/, '').replace(/\.git$/, ''))}">`).join('') +
      '</datalist>' +
      select(
        'Jobs run',
        'system',
        [
          ['linux', 'On Linux, each in a fresh container'],
          ['mac', 'On a Mac, for Xcode and simulators'],
        ],
        x.system
      ) +
      field('Label', 'label', x.label || 'lynk', required) +
      '<p id="use"></p>' +
      field('Jobs at the same time', 'most', x.most || 2, 'type="number" min="1" max="100" required') +
      '<fieldset class="picks"><legend>Machines</legend><p>None chosen: any with room.</p>' +
      names()
        .map(m => `<label><input type="checkbox" name="on" value="${e(m)}" ${machines[m] ? 'checked' : ''}>${e(m)}</label>`)
        .join('') +
      '</fieldset>' +
      '<details><summary>More options</summary>' +
      field('Processor cores for one job', 'cores', x.cores ?? 4, 'type="number" min="0" required') +
      field('Memory for one job, GB', 'memory', x.memory ?? 8, 'type="number" min="0" required') +
      select('Processor', 'arch', [['any', 'Either kind'], 'amd64', 'arm64'], x.arch) +
      select(
        'Docker in jobs',
        'docker',
        [
          ['on', 'Yes, its own'],
          ['off', 'No'],
        ],
        x.no_docker ? 'off' : 'on'
      ) +
      area('Your own tools, a Dockerfile', 'dockerfile', x.dockerfile) +
      select(
        'Public repositories',
        'public',
        [
          ['no', 'Refuse'],
          ['yes', 'Allow'],
        ],
        x.public ? 'yes' : 'no'
      ) +
      '<p>In a public repository strangers can propose code that then runs on your machines. Let GitHub ask you first: Settings, Actions, General, “Require approval for all external contributors”.</p>' +
      '</details>',
    v => {
      const on = [...modal.querySelectorAll('[name=on]:checked')].map(i => i.value);
      return {
        argv: [
          'runner',
          name ? 'set' : 'add',
          v.name,
          ...['repo', 'label', 'system', 'most', 'cores', 'memory', 'docker', 'public'].flatMap(k => ['--' + k, v[k]]),
          ...(name || v.arch !== 'any' ? ['--arch', v.arch] : []),
          ...(on.length ? on : name ? ['any'] : []).flatMap(m => ['--on', m]),
          ...(v.dockerfile.trim() ? ['--dockerfile', '-'] : name ? ['--dockerfile', 'none'] : []),
        ],
        ...(v.dockerfile.trim() ? { stdin: v.dockerfile } : {}),
      };
    },
    name ? 'Save' : 'Add'
  );
  const f = form.elements;
  f.dockerfile.placeholder = 'FROM lynk-runner\nRUN apt-get update && apt-get install -y ffmpeg';
  const hint = () => {
    $('#use', form).textContent = 'In a workflow: runs-on: ' + f.label.value;
  };
  f.label.oninput = hint;
  f.system.onchange = () => {
    if (['lynk', 'lynk-mac'].includes(f.label.value)) f.label.value = f.system.value === 'mac' ? 'lynk-mac' : 'lynk';
    hint();
    form.oninput();
  };
  hint();
}

async function output([noun, name, id], delivery = false) {
  const req = order(noun, delivery ? 'show' : 'logs', name, '--id', id);
  box(delivery ? 'What arrived' : 'Run output', '<pre>' + e(command(req)) + '</pre><pre class="output" role="log">Loading…</pre>');
  const log = $('.output', modal);
  for (;;) {
    const x = thing(noun + ':' + name);
    const live = !delivery && (noun === 'runner' ? x?.runs.some(r => r.id === id) : x?.state.running?.id === id);
    const result = await execute(req);
    if (!modal.open || !log.isConnected) return;
    log.textContent = result.text;
    if (!live || !result.ok) return;
    await new Promise(resolve => setTimeout(resolve, 2500));
    if (!modal.open || !log.isConnected) return;
  }
}
function siteKey(name) {
  const keys = thing('site:' + name).state.env || [];
  const pair = i =>
    field('Key name', 'key' + i, '', 'required pattern="[a-zA-Z_][a-zA-Z_0-9]*"') +
    field('Value', 'val' + i, '', 'type="password" autocomplete="new-password" required');
  const form = editor(
    'Set keys',
    '<p>Other keys stay unchanged.</p>' +
      keys.map(k => line(k, '', run('Remove ' + k, ['site', 'env', name, '--rm', k]))).join('') +
      '<div id="pairs">' +
      pair(0) +
      '</div><button type="button" class="sb" id="another">Add another key</button>',
    v => ({
      argv: ['site', 'env', name, '-'],
      stdin: Object.keys(v)
        .filter(k => k.startsWith('key'))
        .map(k => v[k] + '=' + v['val' + k.slice(3)] + '\n')
        .join(''),
    })
  );
  let index = 1;
  $('#another', form).onclick = () => $('#pairs', form).insertAdjacentHTML('beforeend', pair(index++));
}
function password(name) {
  editor(
    'Generate a password',
    '<p>Replace the password for user site. Copy it once before closing this window.</p>',
    () => order('site', 'set', name, '--password'),
    'Generate',
    r => {
      const value = /Password (\S+)/.exec(r.out)?.[1];
      if (!value) throw Error('The command returned no password.');
      box(
        'Site password',
        '<p>Use the name site. Copy the new password before closing.</p><button class="btn k">Copy password</button>'
      );
      const copy = $('.k', modal);
      copy.onclick = async () => {
        try {
          await navigator.clipboard.writeText(value);
          copy.textContent = 'Copied';
        } catch {
          copy.textContent = 'Allow clipboard access and try again';
        }
      };
      modal.addEventListener(
        'close',
        () => {
          copy.onclick = null;
        },
        { once: true }
      );
    },
    true
  );
}
const lines = (key, text = '') =>
  text
    .split('\n')
    .map(x => x.trim())
    .filter(Boolean)
    .flatMap(x => ['--' + key, x]);
// An emptied list must reach the command too.
const list = (key, text, before) => (text.trim() ? lines(key, text) : before?.length ? ['--' + key, ''] : []);
const more = html => '<details><summary>More</summary>' + html + '</details>';
const damaged = select('Damaged files', 'skip', [
  ['', 'Stop and name them'],
  ['yes', 'Leave them out and take the rest'],
]);
/** Fills the list of backups and tells whether one can be used. Nothing can be sent until the caller allows it. */
async function chooseBackup(form, name) {
  const status = form.querySelector('[role=status]');
  $('.k', form).disabled = true;
  status.textContent = 'Looking for backups…';
  const result = await execute(order('site', 'show', name, '--json'));
  if (!form.isConnected) return;
  const copies = (result.ok && JSON.parse(result.out).backups) || [];
  const options = copies.map(copy => {
    const label = [time(copy.time), copy.damaged ? 'damaged' : bytes(copy.size), copy.machine].join(' · ');
    const option = new Option(label, copy.id);
    option.disabled = !!copy.damaged;
    return option;
  });
  const usable = options.find(option => !option.disabled);
  form.elements.copy.replaceChildren(...(usable ? [] : [new Option('Latest', '')]), ...options);
  if (usable) form.elements.copy.value = usable.value;
  form.oninput();
  status.textContent = !result.ok ? result.text : !copies.length ? 'No backup yet.' : usable ? '' : 'Every backup is damaged.';
  return !!usable;
}
export function renameArtifact(item) {
  editor('Rename artifact', field('Title', 'title', item.title || item.name, required), v =>
    order('artifact', 'rename', item.key, v.title)
  );
}
async function siteTools(panel, x, args = []) {
  panel.textContent = args.length ? 'Saving…' : 'Checking the app…';
  const result = await execute(order('site', 'tools', x.name, ...args, '--json'));
  if (!panel.isConnected) return;
  if (args.length && result.ok) return siteTools(panel, x);
  const reply = result.out ? JSON.parse(result.out) : {};
  const rows = reply.tools || (x.tools || []).map(tool => ({ tool, state: 'saved' }));
  panel.innerHTML = result.ok
    ? '<p>Allow only read-only lookups you trust. Every agent can use them.</p>'
    : `<p role="alert">${e(reply.error || result.text)}</p>`;
  if (result.ok && !rows.length) panel.insertAdjacentHTML('beforeend', '<small>No lookups offered.</small>');
  for (const { tool, state, hash, saved } of rows) {
    const row = document.createElement('div');
    row.className = 'entry';
    const description = t => `<small>${e(t.about)}</small><pre>${e(JSON.stringify(JSON.parse(t.input), null, 2))}</pre>`;
    row.innerHTML = `<div><b>${e(tool.name)} · ${e(state)}</b>${description(tool)}` +
      (saved ? `<b>Previously allowed</b>${description(saved)}` : '') + '</div>';
    const add = (label, ...args) => {
      const b = document.createElement('button');
      b.type = 'button';
      b.className = 'sb';
      b.textContent = label;
      b.onclick = () => siteTools(panel, x, args);
      row.append(b);
    };
    if (state === 'offered' || state === 'changed')
      add(state === 'changed' ? 'Allow change' : 'Allow', '--allow', tool.name, '--expect', hash);
    if (state !== 'offered') add('Remove', '--deny', tool.name);
    panel.append(row);
  }
}

const actions = {
  diskSettings: m => {
    const d = m.diskSettings;
    const number = 'type="number" min="0" placeholder="Default"';
    editor(
      'Disk settings · ' + m.name,
      select('Nightly cleanup', 'auto', [['safe', 'Safe'], ['off', 'Off']], d.auto || 'safe') +
        field('Emergency floor in GB', 'floor', d.floor_gb || '', number) +
        field('Warn below this many GB', 'warn', d.warn_gb || '', number) +
        field('Days to keep recent caches', 'warm', d.warm_days || '', number + ' max="90"') +
        select('Remove unused Docker images during moderate cleanup', 'images', [['yes', 'Yes'], ['no', 'No']], m.all_images ? 'yes' : 'no') +
        area('Keep · one item per line', 'keep', (m.keep || []).join('\n')) +
        area('Pause cleanup · one HH:MM-HH:MM TZ per line', 'freeze', (d.freeze || []).join('\n')) +
        area('Extra disks · one mount path per line', 'mount', (d.mounts || []).join('\n')),
      v => order(
        'disk', 'set', m.name,
        '--auto', v.auto,
        '--floor-gb', v.floor || '0',
        '--warn-gb', v.warn || '0',
        '--warm-days', v.warm || '0',
        '--all-images', v.images,
        ...list('keep', v.keep, m.keep),
        ...list('freeze', v.freeze, d.freeze),
        ...list('mount', v.mount, d.mounts)
      )
    );
  },
  machineSettings: m => {
    const groups = Object.entries(m.watch || {});
    const now = {
      watch: groups.map(([name, x]) => name + '=' + (x.services || [])),
      'watch-project': groups.filter(([, x]) => x.project).map(([name, x]) => name + '=' + x.project),
      'watch-report': groups.filter(([, x]) => x.report).map(([name, x]) => name + '=' + x.report),
      check: Object.entries(m.checks || {}).map(x => x.join('=')),
      label: Object.entries(m.labels || {}).map(x => x.join('=')),
    };
    const titles = {
      watch: 'Watch · name=service,service',
      'watch-project': 'Project that repairs a watched group · name=project',
      'watch-report': 'Command that reports what is wrong · name=command',
      check: 'Check · mark=hours',
      label: 'Label · name=pattern',
    };
    const nameOf = x => x.split('=')[0];
    editor(
      'Machine settings',
      field('Address', 'address', m.address, required) +
        more(
          Object.keys(now)
            .map(k => area(titles[k], k, now[k].join('\n')))
            .join('')
        ),
      v => {
        const kept = v.watch.split('\n').map(nameOf);
        return order(
          'machine',
          'set',
          m.name,
          ...flag('address', v.address !== m.address ? v.address : ''),
          ...Object.keys(now)
            .flatMap(k => [
              ...lines(k, v[k]),
              ...now[k]
                .map(nameOf)
                .filter(name => !v[k].split('\n').some(l => l.startsWith(name + '=')))
                .filter(name => !k.startsWith('watch-') || kept.includes(name))
                .flatMap(name => ['--' + k, name + '=']),
            ])
        );
      }
    );
  },
  siteSettings: x => {
    const form = editor(
      'Site settings',
      field('Health path', 'health', x.health) +
        (x.public ? '<small>Visitor identity is available on private sites only.</small>' :
          select('Tell the app whose device is visiting', 'who', [['off', 'Off'], ['on', 'On']], x.who ? 'on' : 'off')) +
        more(
          field('Service', 'service', x.service) +
            field('Container port', 'port', x.inner_port) +
            field('Public host', 'host', x.host) +
            area(
              'Data folders · host:inside[:ro]',
              'data',
              (x.data || []).map(d => d.host + ':' + d.inside + (d.read_only ? ':ro' : '')).join('\n')
            ) +
            area('Required mounts', 'wait', (x.wait_for || []).join('\n')) +
            field('Longest startup wait', 'limit', x.wait || '10m')
        ) +
        '<details><summary>Agent lookups</summary><div data-lookups></div></details>',
      v =>
        order(
          'site',
          'set',
          x.name,
          ...flag('who', v.who),
          '--health',
          v.health,
          '--service',
          v.service,
          ...flag('port', v.port),
          '--host',
          v.host,
          ...list('data', v.data, x.data),
          ...list('wait-for', v.wait, x.wait_for),
          ...(v.limit.trim() !== (x.wait || '10m') ? flag('wait', v.limit.trim()) : [])
        )
    );
    const panel = $('[data-lookups]', form);
    panel.parentElement.ontoggle = () => {
      if (panel.parentElement.open) siteTools(panel, x);
    };
  },
  restore: async x => {
    const form = editor(
      'Restore ' + x.name,
      '<p>The site goes back to the chosen copy. What is there now is kept next to it until you remove it.</p>' +
        select('Copy', 'copy', [['', 'Latest']]) +
        more(damaged),
      v => order('site', 'restore', x.name, ...flag('copy', v.copy), ...(v.skip ? ['--skip-damaged'] : [])),
      'Restore', undefined, true
    );
    const usable = await chooseBackup(form, x.name);
    $('.k', form).disabled = !usable;
  },
  saved: async name => {
    box('Backups and saved copies', '<p role="status">Looking on every machine…</p>');
    const status = $('p[role=status]', modal);
    const result = await execute(order('site', 'show', name, '--json'));
    if (!status.isConnected) return; // Another dialog may be open by now.
    if (!result.ok) return void (status.textContent = result.text);
    const { backups, copies } = JSON.parse(result.out);
    const kept = 'original data (kept)';
    const why = {
      restore: 'Replaced by a restore',
      move: 'Replaced by a move',
      upload: 'From a move that did not finish',
      download: 'From a recovery that did not finish',
      'failed-moves': 'From a move that did not finish',
      'moved-sites': 'Left here when the site moved away',
    };
    const size = n => (n < 0 ? 'size not known' : bytes(n));
    const places = [...new Set((copies || []).map(c => c.machine))];
    status.outerHTML =
      '<h3>Backups</h3>' +
      ((backups || [])
        .map(c =>
          line(
            time(c.time),
            [c.machine, c.damaged ? 'Damaged' : size(c.size), c.files && c.files.toLocaleString() + ' files']
              .filter(Boolean)
              .join(' · '),
            `<button type="button" class="sb" data-forget="${e(c.id)}" data-what="${e(`The backup of ${name} from ${time(c.time)} on ${c.machine}`)}">Delete</button>`,
            c.damaged
          )
        )
        .join('') || '<p>No backup yet.</p>') +
      '<h3>Saved copies</h3>' +
      (places
        .map(on => {
          const row = (c, act) => line(why[c.why] || c.why, [on, time(c.at), size(c.size), c.path].filter(Boolean).join(' · '), act);
          const here = copies.filter(c => c.machine === on);
          const old = here.filter(c => c.why !== kept);
          return (
            old.length === 1
              ? row(old[0], `<button type="button" class="sb" data-clean="${e(on)}" data-many="1">Delete</button>`)
              : old.map(c => row(c)).join('') +
                  (old.length ? `<button type="button" class="sb" data-clean="${e(on)}" data-many="${old.length}">Delete these ${old.length} copies on ${e(on)}</button>` : '')
          );
        })
        .join('') +
        copies
          .filter(c => c.why === kept)
          .map(c => line('Your own folder', ['LYNK leaves it alone. The site was recovered elsewhere.', [c.machine, size(c.size), c.path].join(' · ')]))
        .join('') || '<p>None. Restores and moves keep what they replace here.</p>');
    modal.querySelectorAll('[data-forget]').forEach(
      b => (b.onclick = () => start({ ...order('site', 'backup', name, '--rm', b.dataset.forget), what: b.dataset.what }, 'Delete this backup?'))
    );
    modal
      .querySelectorAll('[data-clean]')
      .forEach(b => (b.onclick = () => start({ ...order('site', 'clean', name, '--on', b.dataset.clean), what: `What restores and moves of ${name} left on ${b.dataset.clean} (${b.dataset.many === '1' ? 'one copy' : b.dataset.many + ' copies'})` }, b.dataset.many === '1' ? 'Delete this copy?' : 'Delete these copies?')));
  },

  output: args => output(args),
  delivery: ([name, id]) => output(['hook', name, id], true),
  task,
  taskRun: name => {
    const key = crypto.randomUUID();
    editor(
      'Try ' + name,
      '<p>This starts a real agent. Only this window shows the answer.</p>' +
        field('Key', 'key', key, required) +
        field('Continue after key (optional)', 'after') +
        area('Request', 'say') + area('Data from outside', 'data'),
      v => ({
        argv: ['task', 'run', name, '--key', v.key, ...flag('after', v.after), ...flag('say', v.say), '--data', '-', '--wait'],
        stdin: v.data,
      }),
      'Run'
    );
  },
  hook,
  hookSecret: name =>
    editor(
      'New secret for ' + name + '?',
      '<p>Copy the new secret at the next step. The old one will work for another 24 hours.</p>',
      () => order('hook', 'set', name, '--new-secret'),
      'Create secret',
      r => savedHook(r, name, thing('hook:' + name).verify, true),
      true
    ),
  hookRun: name =>
    editor(
      'Run ' + name,
      '<p>This skips the signature check and filters. The command runs as usual.</p>' +
        area('Body (optional)', 'body') + area('Headers · one NAME:VALUE per line', 'headers'),
      v => ({
        argv: ['hook', 'run', name, ...(v.body ? ['--data', '-'] : []), ...lines('header', v.headers)],
        stdin: v.body,
      }),
      'Run'
    ),
  posthog,
  attempts: key => {
    const form = editor(
      'Attempts for ' + key, '', () => order('work', 'show', key, '--json'), 'Refresh',
      r => {
        const { attempts, away } = JSON.parse(r.out);
        box('Attempts for ' + key,
          (away ? '<p>The machine is away. Showing the last report.</p>' : '') +
          attempts.map(a => line(
            'Attempt ' + a.attempt + ' · ' + a.status,
            [time(a.made), a.machine, a.problem, a.dir, a.commit].filter(Boolean),
            link(a.link, 'Open in T3')
          )).join('')
        );
      }
    );
    form.requestSubmit();
  },
  password,
  siteKey,
  expiry: name =>
    editor('Set expiry', field('Days', 'days', 7, 'required type="number" min="1" max="90"'), v =>
      order('site', 'keep', name, '--days', v.days)
    ),
  backup: name => {
    const x = thing('site:' + name),
      b = x.backup || {};
    return editor(
      'Back up ' + name,
      select(
        'Destination',
        'to',
        names().filter(m => m !== x.on),
        b.to
      ) +
        field('Copies', 'copies', b.keep || 7, 'required type="number" min="1"') +
        field('Schedule', 'when', b.when || '0 3 * * *', required) +
        more(
          field('Backup folder', 'dir', b.dir) +
            field('Before backup', 'before', b.before) +
            area('Exclude folders', 'exclude', (b.exclude || []).join('\n'))
        ),
      v =>
        order(
          'site',
          'set',
          name,
          '--to',
          v.to,
          '--copies',
          v.copies,
          '--when',
          v.when,
          '--backup-dir',
          v.dir,
          '--before',
          v.before,
          ...list('exclude', v.exclude, b.exclude)
        )
    );
  },
  agent: () =>
    editor(
      'Failure agent',
      field('Provider/model', 'model', s.network.agents.diagnose, 'placeholder="Default model"') +
        field('Repair model', 'repair', s.network.agents.repair) +
        field('Notification model', 'notice', s.network.agents.notice),
      v =>
        order(
          'admin',
          'notify',
          '--agent',
          v.model || 'default',
          ...flag('repair', v.repair),
          ...flag('notice', v.notice)
        )
    ),
  run: start,
  follow: ({ ask, ...req }, label) => start(req, label, ask),
  format,
  history,
  replay,
  runner,
  simulator,
  keep: name =>
    editor(
      `Keep ${name} longer`,
      hours(4) + '<p>It stays until then, also when its thread is finished.</p>',
      v => order('simulator', 'keep', name, '--hours', v.hours),
      'Keep'
    ),
  cron: name => cron(name),
  duplicate: name => cron(name, true),
  site,
  domain,
  keys,
  hub: () =>
    editor(
      'Move hub',
      select(
        'New hub',
        'machine',
        names().filter(m => m !== s.network.hub)
      ),
      v => order('admin', 'hub', v.machine),
      'Move hub', undefined, true
    ),
  hubBackup: () =>
    editor(
      'Back up the hub',
      select('Destination', 'to', [
        ['', s.network.backup || 'Best machine'],
        ...names().filter(m => m !== s.network.hub && m !== s.network.backup),
      ]),
      v => order('admin', 'backup', ...flag('to', v.to)),
      'Back up'
    ),
  notify: () =>
    editor(
      'Notifications',
      select('T3 Code', 't3', ['on', 'off'], s.network.notify.t3 === false ? 'off' : 'on') +
        '<p>Enter an address without credentials, type off to disconnect, or leave blank to keep the current setting.</p>' +
        field('ntfy topic URL', 'ntfy', '', 'type="password" autocomplete="new-password"') +
        field('Webhook URL', 'webhook', '', 'type="password" autocomplete="new-password"'),
      v => order('admin', 'notify', '--t3', v.t3, ...flag('ntfy', v.ntfy), ...flag('webhook', v.webhook))
    ),
  note: name =>
    editor('Note for agents', area('Note', 'note', s.machines.find(m => m.name === name).about), v =>
      order('machine', 'set', name, '--about', v.note)
    ),
  move: x => {
    const away = !names().includes(x.machine);
    const site = x.type === 'site';
    const hook = x.type === 'hook' && thing('hook:' + x.name);
    if (!away && hook?.paused && hook.state.waiting)
      return box('Move ' + x.name, '<p>Start the hook and let the waiting deliveries finish before moving it.</p>');
    if (site) x = { ...thing('site:' + x.name), ...x };
    // A machine that still reads the data refuses to be passed over.
    const lost = site && !away && (x.state.disk_error || x.state.state !== 'live');
    const form = editor(
      'Move ' + x.name,
      (['cron', 'hook', 'site'].includes(x.type) && away
        ? '<p>' +
          e(x.machine) +
          ' does not answer. Only continue if it is gone for good.' +
          (site ? ' The site starts from its last backup.' : '') +
          (x.type === 'hook' ? ' Waiting deliveries and seen IDs stay on the old machine.' : '') +
          '</p>'
        : '') +
        (hook && !away
          ? '<p>' + (hook.paused ? '' : 'LYNK will finish the queue before moving. ') + 'The private address will change.</p>'
          : '') +
        select(
          'Destination',
          'to',
          names().filter(n => n !== x.machine)
        ) +
        (lost
          ? select('Take the data from', 'gone', [
              ['', x.machine],
              ['yes', 'A backup, because the disk there is lost'],
            ])
          : '') +
        (site
          ? '<div data-backup hidden>' +
            select('Backup', 'copy', [['', 'Latest']]) +
            '</div>' +
            more(
              damaged +
                area('Data folders there · host:inside', 'data', (x.data || []).map(d => d.host + ':' + d.inside).join('\n')) +
                area('Disks that must be mounted there', 'wait', (x.wait_for || []).join('\n'))
            )
          : ''),
      v => {
        const gone = away || v.gone;
        const same = (text, list) => text.trim() === list.join('\n');
        return {
          argv: [
            x.type,
            'move',
            x.name,
            v.to,
            ...(['cron', 'hook', 'site'].includes(x.type) && gone ? ['--gone'] : []),
            ...(site && gone ? flag('copy', v.copy) : []),
            ...(site && v.skip ? ['--skip-damaged'] : []),
            ...(site && !same(v.data, (x.data || []).map(d => d.host + ':' + d.inside)) ? lines('data', v.data) : []),
            ...(site && !same(v.wait, x.wait_for || []) ? lines('wait-for', v.wait) : []),
          ],
          machine: x.type === 'server' ? x.machine : undefined,
        };
      },
      'Move ' + x.type, undefined, away || lost
    );
    const part = $('[data-backup]', form);
    if (!part) return;
    const send = $('.k', form);
    const off = send.disabled;
    let turn = 0;
    const show = async () => {
      const mine = ++turn;
      part.hidden = !away && !form.elements.gone?.value;
      if (part.hidden) {
        send.disabled = off;
        return void ($('[role=status]', form).textContent = off ? 'No other machine is online.' : '');
      }
      const usable = await chooseBackup(form, x.name);
      // A site without data of its own can leave a lost machine without a backup.
      if (mine === turn && form.isConnected) send.disabled = off || (!away && !usable);
    };
    form.elements.gone?.addEventListener('change', show);
    show();
  },

  files: name => {
    const form = editor(
      'Generated files',
      '',
      () => order('site', 'show', name, '--json'),
      'Show files',
      r => {
        const data = JSON.parse(r.out);
        box(
          'Generated files',
          files(data.files) || 'No generated files.'
        );
      }
    );
    form.requestSubmit();
  },
  editProject: name => {
    const { name: ignored, repo, dir, ...rest } = s.projects.find(p => p.name === name);
    const form = editor(
      'Edit project',
      field('Git repository', 'repo', repo, required) +
        field('Folder', 'dir', dir || 'code/' + name, required) +
        more(area('Remaining settings (JSON)', 'settings', JSON.stringify(rest, null, 2))),
      v => ({
        argv: ['project', 'set', name, '--file', '-'],
        stdin: JSON.stringify({ ...JSON.parse(v.settings), repo: v.repo, dir: v.dir }),
      })
    );
    const input = form.elements.settings;
    input.oninput = () => {
      try {
        const data = JSON.parse(input.value);
        if (!data || Array.isArray(data) || typeof data !== 'object') throw Error('Use a JSON object.');
        input.setCustomValidity('');
      } catch (err) {
        input.setCustomValidity(err.message);
      }
    };
  },
  project: () =>
    editor(
      'Add a project',
      field('Git repository', 'repo', '', required) + field('Name', 'name') + field('Folder', 'dir'),
      v => order('project', 'add', v.repo, ...flag('name', v.name), ...flag('dir', v.dir)),
      'Add'
    ),
  db: ([machine, name]) =>
    editor(
      'Database for ' + name,
      field('Copy name', 'name', name, required) +
        field('Days to keep', 'days', '7', 'type="number" min="1" required'),
      v => ({ machine, project: name, argv: ['db', 'add', v.name, '--days', v.days] }),
      'Add'
    ),
};

document.addEventListener('click', event => {
  const b = event.target.closest('button[data-action]');
  if (!b) return;
  const action = b.dataset.action,
    value = JSON.parse(b.dataset.value);
  actions[action](
    ['machineSettings', 'diskSettings'].includes(action)
      ? s.machines.find(m => m.name === value)
      : ['siteSettings', 'restore'].includes(action)
        ? thing('site:' + value)
        : value,
    b.textContent
  );
});
document.addEventListener('change', async event => {
  const b = event.target;
  if (!b.matches('select[data-group]')) return;
  const { machine, group } = b.dataset;
  b.disabled = true;
  const req = order('machine', 'set', machine, '--group', group + '=' + b.value);
  const result = await execute(req);
  b.disabled = false;
  if (!result.ok) {
    b.value = s.machines.find(m => m.name === machine).groups?.[group] || 'auto';
    box('Could not change ' + group, `<pre>${e(result.text)}</pre>`);
  } else toast('Saved', 'Command', () => box('Command', `<pre>${e(command(req))}</pre>`));
});

let previous, joinedName;
export function refreshJoin() {
  const joining = $('#joining');
  if (joining) {
    joinedName = s.machines.find(m => previous && !previous.includes(m.name))?.name || joinedName;
    const added = s.machines.find(m => m.name === joinedName);
    if (added) {
      $('#join-steps').innerHTML = (added.facts.steps || [])
        .map(step =>
          line(step.name, step.done ? 'Done' : [step.why, step.command || step.do].filter(Boolean).join(' '))
        )
        .join('');
      joining.textContent =
        added.name + (added.online ? ' is connected.' : ' joined. Waiting for its first report.');
    }
  } else joinedName = undefined;
  previous = s.machines.map(m => m.name);
  const progress = $('#progress', modal);
  if (progress)
    progress.innerHTML = (thing('site:' + progress.dataset.site)?.state.steps || [])
      .map(t => line(t.name, t.state + ' ' + (t.text || '')))
      .join('');
}
