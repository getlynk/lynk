import { $, app, esc, closeButton } from './dom.js';
import { closeMenu } from './parts.js';
import { icon } from './icons.js';
import { machine, snapshot, storeRequest, thing, typeOf, ui } from './data.js';
import { openItem, showPage } from './viewer.js';

export const searchDialog = $('#search');
let hits = [];
let selected = 0;

export function openSearch() {
  closeMenu();
  app.classList.remove('drawer');
  selected = 0;
  searchDialog.innerHTML = `<header>
      ${icon('search')}
      <input role="combobox" aria-autocomplete="list" aria-expanded="true" aria-controls="results" placeholder="Names and words in artifacts" aria-label="Search" autocomplete="off">
      ${closeButton}
    </header>
    <ul id="results" role="listbox" aria-label="Search results"></ul>`;
  searchDialog.showModal();
  const input = $('input', searchDialog);
  $('[data-dismiss]', searchDialog).onclick = () => searchDialog.close();
  input.focus();
  input.oninput = () => {
    selected = 0;
    searchContents(input.value.trim());
    results();
  };
  contentMatches = [];
  results();
}
let contentMatches = [];
let searchTimer;

const searchContents = query => {
  clearTimeout(searchTimer);
  contentMatches = [];
  if (query.length > 1)
    searchTimer = setTimeout(
      () =>
        storeRequest(`/artifacts?limit=8&find=${encodeURIComponent(query)}`).then(
          x => {
            if (searchDialog.open && $('input', searchDialog).value.trim() === query && !x.only_some_words) {
              contentMatches = x.artifacts;
              results();
            }
          },
          () => {}
        ),
      180
    );
}; // words inside artifacts

function results() {
  const query = $('input', searchDialog).value.trim().toLowerCase();
  const labels = {
    site: 'Site', art: 'Artifact', cron: 'Cron', hook: 'Hook', task: 'Task', work: 'Work', posthog: 'PostHog',
    runner: 'Runner', server: 'Server', simulator: 'Simulator', project: 'Project',
  };
  const icons = {
    site: 'globe', art: 'file-text', project: 'app-window', server: 'server', cron: 'calendar-clock',
    hook: 'webhook', task: 'list', work: 'message-square', posthog: 'link', runner: 'workflow', simulator: 'smartphone',
  };
  const all = [
    ...snapshot.machines.map(host => [host.id, host.always ? 'server' : 'laptop', 'Machine']),
    ...Object.keys(snapshot.resources)
      .filter(id => !snapshot.resources[id].inside)
      .map(id => [
        id,
        icons[typeOf(id)],
        labels[typeOf(id)] + (thing(id).stopped || thing(id).down ? ' · Stopped' : ''),
      ]),
  ];
  hits = (
    query
      ? all.filter(([id]) =>
          query
            .split(/\s+/)
            .every(w =>
              `${thing(id).name} ${thing(id).machine || ''} ${thing(id).key || ''} ${thing(id).title || ''} ${thing(id).project || ''} ${typeOf(id)}`
                .toLowerCase()
                .includes(w)
            )
        )
      : [...new Set([...ui.recent.map(id => all.find(a => a[0] === id)).filter(Boolean), ...all])]
  ).slice(0, 8);
  for (const x of contentMatches) {
    const id = 'art:' + x.id;
    const h = hits.find(a => a[0] === id);
    if (h) h[3] ||= x.found;
    else if (snapshot.resources[id] && hits.length < 10) hits.push([id, 'file-text', 'Artifact', x.found]);
  }
  const input = $('input', searchDialog);
  if (hits.length) input.setAttribute('aria-activedescendant', 'hit-' + selected);
  else input.removeAttribute('aria-activedescendant');
  $('ul', searchDialog).innerHTML =
    hits
      .map(
        ([id, i, l, f], n) =>
          `<li id="hit-${n}" role="option" data-h="${n}" aria-selected="${n === selected}">
              ${icon(i)}
              <span>
                ${esc(thing(id).name)}
                ${f ? `<em>${esc(f)}</em>` : ''}
              </span>
              <small>${l}</small>
            </li>`
      )
      .join('') || `<li class="no">Nothing found</li>`;
  $('[aria-selected=true]', searchDialog)?.scrollIntoView({ block: 'nearest' });
}

export function selectResult(n) {
  const hit = hits[n];
  searchDialog.close();
  if (!hit) return;
  const id = hit[0];
  if (typeOf(id) === 'posthog') {
    showPage('settings');
    document.getElementById(id)?.scrollIntoView({ block: 'center' });
  } else if (typeOf(id) === 'simulator') showPage('simulators');
  else if (machine(id)) showPage(id);
  else openItem(id);
}
searchDialog.onkeydown = event => {
  if (event.target.tagName !== 'INPUT' || event.isComposing) return;
  if (hits.length && (event.key === 'ArrowDown' || event.key === 'ArrowUp')) {
    event.preventDefault();
    selected = (selected + (event.key === 'ArrowDown' ? 1 : hits.length - 1)) % hits.length;
    results();
  }
  if (event.key === 'Enter') {
    event.preventDefault();
    selectResult(selected);
  }
};
