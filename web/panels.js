import { copyBox, esc } from './dom.js';
import {
  ago,
  artifactLink,
  brief,
  bytes,
  cap,
  comparisonFor,
  many,
  markedStage,
  marksOf,
  size,
  thing,
  ui,
  viewer,
} from './data.js';
import { icon } from './icons.js';
import { dots, expiryControls, fact, formatOf, pagePicture } from './parts.js';
import { needsStill } from './movement.js';

const parts = e =>
  (e.where ? `<small class="at">${esc(e.where)}</small> ` : '') +
  e.parts
    .map(part =>
      part.kind === 'del'
        ? `<del>${esc(part.text)}</del>`
        : part.kind === 'ins'
          ? `<ins>${esc(part.text)}</ins>`
          : esc(part.text)
    )
    .join(' ');
const who = x => (x.yours ? 'You' : esc(x.by));

function changeList(version) {
  const comparison = comparisonFor(version);
  const on = version === (viewer.aim || viewer.version);
  if (!comparison) return '<div class="what"></div>';
  const changes = comparison.what || {};
  const files = comparison.files || {};
  const lines = [];
  const addEdit = (edit, html) =>
    lines.push(
      edit.mark
        ? `<button
              data-mark="${edit.mark}"
              data-of="${version}"
              ${on && viewer.mark === edit.mark ? 'aria-current="true"' : ''}>${html}</button>`
        : html
    );
  for (const edit of changes.edits || []) addEdit(edit, parts(edit));
  for (const edit of changes.pictures || [])
    addEdit(
      edit,
      edit.mark
        ? `<ins>${esc(edit.parts.map(p => p.text).join(' '))}</ins> is different`
        : `<del>${esc(edit.parts.map(p => p.text).join(' '))}</del> is gone`
    );
  for (const edit of changes.code || []) lines.push(`<code>${parts(edit)}</code>`);
  if (changes.script) lines.push('Its script changed.');
  if (changes.acts) lines.push(`Links, buttons or fields changed${changes.edits ? ' too' : ''}.`);
  if (changes.rewritten) lines.push('Most of it was written again.');
  if (changes.look) lines.push('It looks different.');
  if (changes.more) lines.push(`And ${changes.more} more.`);
  for (const [list, how] of [
    [files.changed, 'changed'],
    [files.added, 'is new'],
  ])
    for (const n of list || [])
      lines.push(`<button class="u" data-file="${esc(n)}" data-of="${version}">${esc(n)}</button> ${how}`);
  for (const n of files.removed || []) lines.push(`<del>${esc(n)}</del> is gone`);
  if (comparison.more_files) lines.push(`And ${comparison.more_files} more files.`);
  const canRestore = on && viewer.artifact.may_ask && version !== viewer.artifact.latest;
  const shown = on ? lines : lines.slice(0, 3);
  const older = viewer.artifact.versions.filter(x => x.version < version && !x.purged_at);
  return `<div class="what">
      ${
        on && older.length > 1 && comparison.since
          ? `<button class="cmp" data-since="${version}" aria-haspopup="menu">Compared with version ${comparison.since}
            ${icon('chevron-down')}
          </button>`
          : ''
      }
      ${comparison.missing ? `<p>There is no ${esc(comparison.missing)} in this version.</p>` : ''}
      ${shown.length ? `<ul>${shown.map(x => `<li>${x}</li>`).join('')}</ul>` : ''}
      ${comparison.say ? `<p>${esc(comparison.say)}</p>` : ''}
      ${lines.length > shown.length ? `<p>and ${lines.length - shown.length} more</p>` : ''}
      ${canRestore ? `<button class="sb" data-back="${version}">Bring this one back</button>` : ''}
    </div>`;
}

function timelineEntries(artifact) {
  const entries = artifact.versions.map(version => ({ at: version.created_at, release: version }));
  const own = artifact.asks
    .filter(
      request =>
        !request.answered_in || !artifact.versions.some(version => version.version === request.answered_in)
    )
    .sort((a, b) => new Date(b.at) - new Date(a.at));
  // Count consecutive repeats on a copy. Every redraw reads the same server response.
  let previous;
  for (const request of own) {
    if (previous && previous.text === request.text && !request.waiting) {
      previous.times = (previous.times || 1) + 1;
    } else {
      previous = { ...request };
      entries.push({ at: request.at, request: previous });
    }
  }
  return entries.sort((a, b) => new Date(b.at) - new Date(a.at));
}
const requestText = (x, more = '') => `<p class="said">${esc(x.text)}<small>${more}</small></p>`;

function sourceChanges(artifact) {
  if (!artifact.outdated) return '';
  const canUpdate = artifact.may_ask && !artifact.asks.some(request => request.waiting);
  const update = canUpdate
    ? `<button class="sb" data-update="${artifact.id}" data-of="${artifact.latest}">Update</button>`
    : '';
  return artifact.sources
    .filter(source => source.changed)
    .map(
      source => `
    <li class="src" data-k="src-${esc(source.ref)}">
      <div class="step"><b>${esc(source.name)} changed</b></div>
      <p>This was made from an older state of it.</p>
      ${update}
    </li>`
    )
    .join('');
}

function requestEntry(request, artifact) {
  const count = request.times ? `. Asked ${request.times} times` : '';
  const retry = request.stuck && request.state === 'taken' && artifact.may_ask;
  return `<li class="${request.waiting ? 'wait' : ''}" data-k="ask-${request.id}">
    <div class="step">
      <b>${who(request)} asked</b>
      <small>${brief(request.at)}</small>
    </div>
    ${requestText(request, esc(request.how) + count)}
    ${retry ? `<button class="sb" data-again="${request.id}">Pass it on again</button>` : ''}
  </li>`;
}

function versionEntry(release, artifact) {
  const version = release.version;
  const selected = version === (viewer.aim || viewer.version);
  const seen = version === viewer.seen && viewer.seen < artifact.latest;
  const note = release.note ? `<p class="note">${esc(release.note)}</p>` : '';
  const answers = artifact.asks
    .filter(request => request.answered_in === version)
    .map(request => requestText(request, `${who(request)} asked ${brief(request.at)}`))
    .join('');
  return `<li class="ver ${selected ? 'on' : ''}" data-k="v${version}" ${release.purged_at ? '' : `data-v="${version}"`}>
    <div class="step">
      <button data-choose="${version}" ${release.purged_at ? 'disabled' : ''}
          ${selected ? 'aria-current="true"' : ''}>
        <b>Version ${version}</b>
      </button>
      <small title="${esc(release.by)}">${brief(release.created_at)}</small>
    </div>
    ${seen ? '<span class="tag">You last looked here</span>' : ''}
    ${release.purged_at ? '<p>Its content was deleted for good.</p>' : note}
    ${answers}
    ${release.purged_at ? '' : changeList(version)}
  </li>`;
}

function timeline() {
  const artifact = viewer.artifact;
  if (!artifact) return '';
  const comparison = comparisonFor(viewer.version);
  const entries = timelineEntries(artifact)
    .map(({ release, request }) => (request ? requestEntry(request, artifact) : versionEntry(release, artifact)))
    .join('');
  return `<div class="mk">
      <span>Mark what changed</span>
      <button class="sw" role="switch" aria-checked="${viewer.marks}" aria-label="Mark what changed"
          data-marks ${comparison && !comparison.marked ? 'disabled' : ''}></button>
    </div>
    <ol class="line-of">
      ${sourceChanges(artifact)}
      ${entries}
    </ol>`;
}

export const files = () =>
  `<ul class="fl">
      ${viewer.artifact.files
        .map(
          file => `<li>
            <button
                class="cut"
                data-file="${esc(file.path)}"
                ${file.path === viewer.artifact.stage.file ? 'aria-current="true"' : ''}>${esc(file.path)}</button>
            <small>${bytes(file.size)}</small>
          </li>`
        )
        .join('')}
    </ul>`;
function stateOf(source) {
  if (source.changed) return 'changed since';
  if (source.kind === 'web') return source.state ? `read ${brief(source.state)}` : '';
  if (source.kind === 'artifact') return `version ${source.state}`;
  if (!source.checked_at) return 'not watched';
  return source.now ? 'up to date' : 'gone';
}

function artDetails(item) {
  const artifact = viewer.artifact;
  if (!artifact) return '';
  const version =
    artifact.version === artifact.latest ? String(artifact.version) : `${artifact.version} of ${artifact.latest}`;
  return `${address(item.address)}
    ${expiryControls(item)}
    <dl>
      ${fact('Kind', formatOf(item)[1])}
      ${fact('Version', version)}
      ${fact('Changed', esc(cap(ago(new Date(artifact.created_at)))))}
      ${fact('First made', esc(cap(ago(new Date(item.created)))))}
      ${fact('Made by', esc(artifact.by))}
      ${fact('Size', bytes(artifact.size))}
    </dl>
    ${
      artifact.sources?.length
        ? `<h3>Made from</h3>
        <ul class="fl">
          ${artifact.sources
            .map(
              s => `<li>
                ${
                  s.kind === 'artifact'
                    ? `<button class="cut" data-open="art:${esc(s.ref)}">${esc(s.name)}</button>`
                    : s.kind === 'web' && /^https?:\/\//.test(s.ref)
                      ? `<a class="cut" href="${esc(s.ref)}" target="_blank" rel="noopener noreferrer">
                      ${esc(s.name)}
                    </a>`
                      : `<span class="cut" title="${esc(s.ref)}">${esc(s.name)}</span>`
                }
                <small class="${s.changed ? 'warn' : ''}">${stateOf(s)}</small>
              </li>`
            )
            .join('')}
        </ul>`
        : ''
    }
    ${artifact.files.length > 1 ? `<h3>${artifact.files.length} files</h3>${files()}` : ''}
    ${
      artifact.recipe
        ? `<details>
          <summary>How an agent makes it again</summary>
          <p>${esc(artifact.recipe)}</p>
        </details>`
        : ''
    }`;
}
const address = at => copyBox('the link', at);

function details(id) {
  return artDetails(thing(id));
}

/** The one thing worth knowing now about an artifact, with what can be done about it. */
function pill() {
  const artifact = viewer.artifact;
  if (!artifact) return '';
  const status = (text, label = '', data = '', c = '') =>
    `<span class="pill ${c}" role="status">
        ${c === 'busy' ? '<i class="pulse"></i>' : ''}
        <span class="cut">${text}</span>
        ${label ? `<button ${data}>${label}</button>` : ''}
      </span>`;
  const pending = artifact.asks.find(x => x.waiting);
  const declined = artifact.asks.filter(
    x => x.state === 'declined' && new Date(x.changed_at) > new Date(artifact.versions[0].created_at)
  )[0];
  if (artifact.version !== artifact.latest)
    return viewer.artifact.version === viewer.top
      ? status(
          `Version ${artifact.latest} is ready`,
          'See what changed',
          `data-choose="${artifact.latest}" data-from="${artifact.version}"`
        )
      : status('Old version', 'Go to the latest', `data-choose="${artifact.latest}"`);
  if (pending)
    return status(
      pending.stuck
        ? 'No agent has picked it up'
        : pending.state === 'taken'
          ? 'An agent is on it'
          : 'Waiting for an agent',
      pending.stuck ? 'See' : '',
      'data-panel="history"',
      pending.stuck ? '' : 'busy'
    );
  if (viewer.seen && viewer.seen < artifact.version && !viewer.saw && viewer.panel !== 'history')
    return status(
      'Changed since you last looked',
      'See how',
      `data-choose="${artifact.version}" data-from="${viewer.seen}"`
    );
  if (declined && viewer.panel !== 'history') return status('Not done', 'See why', 'data-panel="history"');
  return artifact.outdated
    ? status(
        'Out of date',
        artifact.may_ask ? 'Update' : '',
        `data-update="${artifact.id}" data-of="${artifact.latest}"`
      )
    : '';
}

function changeControls() {
  const c = markedStage();
  const marks = marksOf(c && comparisonFor(viewer.version));
  if (!c || c.how !== 'marked' || !marks.length) return '';
  const i = marks.indexOf(viewer.mark);
  return `<div class="steps" data-k="steps">
      <span>${i < 0 ? many(marks.length, 'change') : `${i + 1} of ${marks.length}`}</span>
      <button class="ib" data-step="-1" aria-label="The change before">${icon('chevron-up')}</button>
      <button class="ib" data-step="1" aria-label="The next change">${icon('chevron-down')}</button>
    </div>`;
}
const openUrl = item =>
  item.type === 'art'
    ? artifactLink(
        viewer.artifact && viewer.version !== viewer.artifact.latest ? viewer.version : 0,
        viewer.file,
        '/o/'
      )
    : item.address;

/** Says that something is still coming, so that nobody takes an empty stage for a broken one. */
export function loading() {
  const { state = '', size: total } = viewer.wait || {};
  const text = {
    coming: total >= 1e6 ? `Loading ${bytes(total)}…` : 'Loading…',
    late: 'Still loading…',
    long: 'This takes longer than usual',
    failed: 'This could not be loaded',
  }[state];
  const again = state === 'long' || state === 'failed';
  return `<div class="loading ${state}" data-k="loading" role="status">${
    text
      ? `<p>${state === 'failed' ? '' : '<i></i>'}<span>${text}</span>${
          again ? '<button class="sb" data-reload>Try again</button>' : ''
        }</p>`
      : ''
  }</div>`;
}

export function viewerMarkup() {
  const id = ui.open;
  const item = thing(id);

  const artifact = item.type === 'art';
  const url = openUrl(item);
  if (artifact && viewer.artifact && viewer.artifact.version === viewer.artifact.latest)
    viewer.top = viewer.artifact.latest;
  const tab = (k, l) => `<button class="tab" data-tabto="${k}" aria-pressed="${viewer.panel === k}">${l}</button>`;
  const back = viewer.file
    ? `<button class="ib" data-file="" aria-label="Back to ${esc(item.name)}">${icon('arrow-left')}</button>`
    : `<button class="ib" data-close aria-label="Back">${icon('arrow-left')}</button>`;
  return `<section class="view ${viewer.panel ? 'with' : ''}" aria-label="${esc(item.name)}">
      <header>
        ${back}
        <h1 class="t cut">
          ${esc(item.name)}
          ${viewer.file ? `<small>${esc(viewer.file)}</small>` : ''}
        </h1>
        <i></i>
        ${artifact ? pill() : ''}
        ${
          artifact
            ? `<button
                class="btn ico"
                data-panel="history"
                aria-expanded="${viewer.panel === 'history'}"
                aria-label="Version ${viewer.version || item.version}, history"
                title="What changed, and when">
              ${icon('history')}
              <span>
                <em>Version </em><s>v</s>${viewer.version || item.version}
              </span>
            </button>
            ${
              viewer.artifact?.may_ask
                ? `<button class="btn ico" data-change aria-label="Ask for a change">
                  ${icon('pencil')}
                  <span>Change</span>
                </button>`
                : ''
            }`
            : ''
        }
        ${url ? `<a class="btn k" href="${esc(url)}" target="_blank" rel="noopener">Open</a>` : ''}
        ${dots(id)}
      </header>
      <div class="split">
        <div class="body" data-keep>
          ${
            item.picture && needsStill(id)
              ? `<div class="layer"><img src="${pagePicture(id)}" alt="${esc(item.name)}">
              </div>`
              : ''
          }
        </div>
        ${loading()}
        ${artifact ? changeControls() : ''}
        <aside class="panel" data-k="panel" ${viewer.panel ? '' : 'inert'}>
          <button class="grip" aria-label="Make this larger or smaller" aria-expanded="${!!viewer.tall}"></button>
          <div class="ph">
            ${artifact ? tab('history', 'History') + tab('details', 'Details') : '<b>Details</b>'}
            <i></i>
            <button class="ib" data-panel="${viewer.panel}" aria-label="Close the panel">${icon('x')}</button>
          </div>
          <div class="pc">
            ${(viewer.panel || viewer.last) === 'history' ? timeline() : viewer.panel || viewer.last ? details(id) : ''}
          </div>
        </aside>
      </div>
    </section>`;
}
