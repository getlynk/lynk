import { renameArtifact } from './controls.js';
import { DAY, cap, many, storeRequest, thing, ui, viewer } from './data.js';
import { $, copyText, dialog, toast, trouble } from './dom.js';
import { act, draw, renderStage } from './render.js';
import { closeItem } from './viewer.js';
import { icon } from './icons.js';
import { menu } from './parts.js';
import { togglePanel } from './versions.js';

export async function setExpiry(id, expires) {
  try {
    await storeRequest(`/artifacts/${id}/expiry`, expires ? { expires } : { keep: true });
    toast(expires ? 'Expiry changed' : 'This will never expire');
  } catch (e) {
    trouble('Expiry', e.message);
  }
}

export function chooseExpiry(id) {
  dialog(
    'When should it expire?',
    `<p>Choose a date in UTC. A new version restarts the same interval.</p>
      <div class="tools"><button class="sb" data-days="7">7 days</button><button class="sb" data-days="30">30 days</button></div>
      <input type="date" aria-label="Expiry date"
        min="${new Date(Date.now() + DAY).toISOString().slice(0, 10)}">`,
    [
      ['Cancel'],
      ['Set date', 1, () => setExpiry(id, $('#sure input').value)],
    ]
  );
  for (const button of document.querySelectorAll('#sure [data-days]')) {
    button.onclick = () => {
      $('#sure').close();
      setExpiry(id, button.dataset.days + 'd');
    };
  }
  const input = $('#sure input');
  const save = $('#sure .k');
  input.oninput = () => {
    save.disabled = !input.value || !input.validity.valid;
  };
  input.oninput();
  input.focus();
}

export async function openTrash() {
  try {
    const items = [];
    for (;;) {
      const page = await storeRequest('/artifacts?trashed=1&limit=1000&offset=' + items.length);
      items.push(...page.artifacts);
      if (!page.artifacts.length || items.length >= page.total) break;
    }
    ui.trash = items;
    draw();
  } catch (e) {
    toast(cap(e.message));
  }
}

export function emptyTrash(id) {
  const items = ui.trash.filter(x => !id || x.id === id);
  const count = items.reduce((n, x) => n + x.remaining_versions, 0);
  if (!items.length) return;
  dialog(
    id ? `Delete ${items[0].title} for good?` : 'Empty the trash?',
    `<p>This permanently deletes ${many(count, 'version')}.
      ${items.length === 1 ? 'The link stops' : 'Their links stop'} working. This can’t be undone.</p>`,
    [
      ['Cancel'],
      [
        'Delete for good',
        1,
        async () => {
          try {
            for (const x of items) await storeRequest(`/artifacts/${x.id}/delete`, { revision: x.revision });
            toast('Deleted for good');
          } catch (e) {
            trouble('Emptying the trash', e.message);
          }
          await openTrash();
        },
      ],
    ]
  );
}

async function trashArtifact(id, name) {
  const result = await act('art.rm', id);
  if (!result.ok) return;
  ui.trash = null;
  if (ui.open === id) closeItem();
  toast(`${name} is in the trash`, 'Undo', async () => {
    const restored = await act('art.restore', id);
    if (restored.ok) toast(`${name} is back`);
  });
}

function downloadArtifact() {
  const link = document.createElement('a');
  link.href = viewer.artifact.stage.download;
  link.download = '';
  link.click();
}

function reloadFrame() {
  $('.view .body').replaceChildren();
  renderStage();
}

function itemActions(id) {
  const item = thing(id);
  const isOpen = ui.open === id;
  const reload =
    isOpen && $('.view .layer iframe') ? [{ icon: 'rotate-cw', label: 'Load it again', action: reloadFrame }] : [];
  const entries = [];

  if (!isOpen) {
    entries.push({
      icon: 'arrow-up-right',
      label: 'Open in a new tab',
      action: () => window.open(item.type === 'art' ? `/o/${item.key}` : item.address, '_blank', 'noopener'),
    });
  }
  entries.push({ icon: 'link', label: 'Copy the link', action: () => copyText(item.address) });

  if (item.type === 'art') {
    entries.push({ icon: 'pencil', label: 'Rename', action: () => renameArtifact(item) });
    if (isOpen && viewer.artifact?.stage.download) {
      entries.push({ icon: 'download', label: 'Download', action: downloadArtifact });
    }
    entries.push(...reload);
    if (isOpen) {
      entries.push({
        icon: 'info',
        label: 'Details',
        action: () => viewer.panel === 'details' || togglePanel('details'),
      });
    }
    return [
      ...entries,
      '-',
      { icon: 'trash-2', label: 'Move to the trash', action: () => trashArtifact(id, item.name) },
    ];
  }

  return entries;
}

export function itemMenu(button, id) {
  // Words are enough here. Icons are for a list of different things, such as machines.
  menu(button, itemActions(id).map(x => (x.icon === 'trash-2' ? { ...x, icon: '', last: true } : x.icon ? { ...x, icon: '' } : x)), 0, id);
}
