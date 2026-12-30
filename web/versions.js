import {
  artifactId,
  brief,
  cap,
  comparisonFor,
  comparisons,
  fetchView,
  isArtifact,
  loadComparison,
  loadWaiting,
  marksOf,
  saveSetting,
  storeRequest,
  thing,
  ui,
  viewer,
  writeAddress,
} from './data.js';
import { draw, renderStage, setLoading } from './render.js';
import { $, app, esc, reducedMotion, toast, trouble } from './dom.js';
import { afterAnimations } from './movement.js';

// Refresh notifications without replacing the document being read.
export async function refreshWaiting() {
  try {
    await loadWaiting();
  } catch {
    return;
  }
  draw();
  if (isArtifact(ui.open) && viewer.artifact) refreshArtifact();
}

export function loadArtifact(version = 0, file = '') {
  // before the page opens, so that it is there when the card has landed
  viewer.version = version;
  viewer.file = file;
  const id = ui.open;
  setLoading('coming');
  viewer.coming = fetchView(version, 1).then(artifact => {
    if (ui.open !== id) return;
    viewer.artifact = artifact;
    viewer.version = artifact.version;
    viewer.seen = artifact.seen;
    comparisons.clear();
    viewer.panel === 'history' ? showHistory() : draw();
    refreshWaiting();
  });
  viewer.coming.catch(() => {}); // loadContent reports errors if the item is still open.
}

async function refreshArtifact() {
  // something happened. What is on the stage stays until someone asks for the new one
  const id = ui.open;
  const version = viewer.version;
  const artifact = await fetchView(version).catch(() => null);
  if (!artifact || ui.open !== id || viewer.version !== version) return;
  if (artifact.latest !== viewer.artifact.latest) comparisons.clear();
  artifact.stage = viewer.artifact.stage;
  viewer.artifact = artifact;
  draw();
}

export async function chooseVersion(version, since = 0, mark = 0, fromHistory) {
  const mine = ++viewer.turn;
  const id = ui.open;
  viewer.aim = version;
  setLoading('coming');
  if (viewer.panel === 'history') viewer.saw = true;
  draw();
  const other = version !== viewer.version || since !== viewer.since;
  const load = f =>
    Promise.all([
      loadComparison(version, since, f),
      version === viewer.artifact.version && f === viewer.file ? viewer.artifact : fetchView(version, 1, f),
    ]);
  const name = viewer.file;
  let artifact;
  let comparison;
  let file = name;
  try {
    [comparison, artifact] = await load(file).catch(e => {
      if (!file || e.code !== 404) throw e;
      return load((file = ''));
    });
  } catch (e) {
    if (ui.open === id && mine === viewer.turn) {
      viewer.aim = 0;
      setLoading();
      draw();
      toast(cap(e.message));
    }
    return;
  }
  if (ui.open !== id || mine !== viewer.turn) return;
  if (file !== name) {
    toast(`${name} is not in version ${version}. This is its main page`);
    viewer.file = file;
    viewer.at = 0;
  }
  viewer.artifact = artifact;
  viewer.version = version;
  viewer.since = since;
  viewer.aim = 0;
  setLoading(); // the stage says it again if it has something to load
  viewer.mark = mark || (other && comparison.marked?.how === 'marked' ? marksOf(comparison)[0] || 0 : 0);
  draw();
  afterPanelMoves(true);
  writeAddress(1, fromHistory);
  $(`.line-of [data-v="${version}"]`)?.scrollIntoView({
    block: 'nearest',
    behavior: reducedMotion.matches ? 'auto' : 'smooth',
  });
}

/** The history as it opens: what changed since someone last looked, or in this version. */
function showHistory() {
  viewer.marks = true;
  draw();
  return chooseVersion(
    viewer.version,
    viewer.since ||
      (viewer.version === viewer.artifact.latest && viewer.seen && viewer.seen < viewer.version ? viewer.seen : 0)
  );
}

// Loading a new document during the panel transition can cause a stutter.
const afterPanelMoves = marked => {
  const id = ui.open;
  afterAnimations($('.view .body'), false).then(() => ui.open === id && renderStage(marked ? viewer.mark : 0));
};

export function togglePanel(kind) {
  viewer.last = kind || viewer.last;
  viewer.panel = viewer.panel === kind ? '' : kind;
  if (viewer.panel && viewer.low) {
    viewer.low = viewer.tall = false;
    app.style.removeProperty('--sheet');
  }
  if (!isArtifact(ui.open)) saveSetting('details', viewer.panel === 'details');
  if (viewer.panel === 'history' && viewer.artifact) return showHistory();
  draw();
  afterPanelMoves();
}

export function stepChange(by) {
  const marks = marksOf(comparisonFor(viewer.version));
  if (!marks.length) return;
  const i = marks.indexOf(viewer.mark);
  viewer.mark = i < 0 ? marks.at(by > 0 ? 0 : -1) : marks[(i + by + marks.length) % marks.length];
  viewer.marks = true;
  draw();
  renderStage(viewer.mark);
}

export function stepVersion(by) {
  const items = viewer.artifact.versions.filter(x => !x.purged_at).map(x => x.version);
  const to = items[items.indexOf(viewer.aim || viewer.version) - by];
  if (!to) return;
  chooseVersion(to);
  $(`.line-of [data-choose="${to}"]`)?.focus({ preventScroll: true });
}

export async function restoreVersion(version) {
  // someone may open something else before it is done
  const id = ui.open;
  const name = thing(id).name;
  try {
    const r = await storeRequest(`/artifacts/${artifactId()}/back`, { version });
    toast(`Version ${version} is back, as version ${r.version}`);
    if (ui.open !== id) return;
    comparisons.clear();
    const a = await fetchView(r.version, 1);
    if (ui.open !== id) return;
    viewer.artifact = a;
    viewer.seen = 0;
    chooseVersion(r.version);
  } catch (e) {
    trouble(name, cap(e.message));
  }
}

async function requestChange(item, version, text) {
  // text, or nothing to have it made again from how things are now
  await storeRequest(`/artifacts/${item}/asks`, text ? { version, text } : { version, update: true });
  toast(text ? 'Sent. An agent takes it from here' : 'An agent brings it up to date');
  refreshWaiting();
}

export const requestUpdate = async (item, version) => {
  try {
    await requestChange(item, version);
  } catch (e) {
    trouble('Update', cap(e.message));
  }
};

export function openFile(name, fromHistory) {
  const id = ui.open;
  const mine = ++viewer.turn;
  const was = viewer.file;
  viewer.file = name;
  viewer.since = 0;
  viewer.at = 0;
  setLoading('coming');
  fetchView(viewer.version).then(
    a => {
      if (ui.open !== id || mine !== viewer.turn) return;
      viewer.artifact = a;
      setLoading();
      draw();
      viewer.panel === 'history' ? chooseVersion(viewer.version, 0, 0, fromHistory) : renderStage();
      writeAddress(0, fromHistory);
    },
    e => {
      if (ui.open === id && mine === viewer.turn) {
        viewer.file = was;
        setLoading();
        draw();
      }
      toast(cap(e.message));
    }
  );
}

// `filled` is what the page itself wrote, after a click on it. `sent` is called once the person has sent it.
export function askForChange(filled, sent) {
  const modal = $('#sure');
  const id = ui.open;
  const artifact = viewer.artifact;
  const old = artifact.asks
    .slice()
    .sort((x, y) => new Date(y.at) - new Date(x.at))
    .slice(0, 3);
  modal.innerHTML = `<h2>What should change?</h2>
    <div class="say">
      <textarea maxlength="4000" aria-label="What should change?">${esc(filled || viewer.draft || '')}</textarea>
      <p>${filled ? 'The page wrote this for you. Read it before you send it. ' : ''}An agent does it. The link stays the same.</p>
      ${
        old.length
          ? `<ul class="asks">
            ${old
              .map(
                x => `<li>
                  ${esc(x.text)}
                  <small>${cap(brief(x.at))}. ${esc(x.how)}</small>
                </li>`
              )
              .join('')}
          </ul>`
          : ''
      }
    </div>
    <div class="btns">
      <button class="btn" data-no>Cancel</button>
      <button class="btn k" data-yes>Send</button>
    </div>`;
  const text = $('textarea', modal);
  // The second half of a double click on the page must not send what nobody has read.
  const opened = performance.now();
  if (filled) text.rows = Math.min(14, filled.split('\n').length + Math.ceil(filled.length / 60));

  const send = async () => {
    if (filled && performance.now() - opened < 1000) return;
    if (!text.value.trim()) return text.focus();
    $('[data-yes]', modal).disabled = true;
    try {
      await requestChange(artifact.id, viewer.version, text.value.trim());
      if (!filled) viewer.draft = '';
      modal.close();
      sent?.();
    } catch (e) {
      $('[data-yes]', modal).disabled = false;
      let warning = $('.warn', modal);
      if (!warning) {
        warning = document.createElement('p');
        warning.className = 'warn';
        text.after(warning);
      }
      warning.textContent = cap(e.message);
    }
  };
  text.oninput = () => {
    if (!filled && ui.open === id) viewer.draft = text.value;
  };
  text.onkeydown = e => {
    if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) send();
  };
  modal.onclick = e => {
    if (e.target === modal || e.target.closest('[data-no]')) modal.close();
    else if (e.target.closest('[data-yes]')) send();
  };
  modal.showModal();
  text.focus();
}
