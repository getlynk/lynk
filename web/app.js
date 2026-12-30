import { closeMenu, menu, pagePicture } from './parts.js';
import { openSearch, searchDialog, selectResult } from './search.js';
import { cap, readAddress, onSnapshot, snapshot, storeRequest, thing, ui } from './data.js';
import { closeItem, escapeViewer, followAddress, openItem, showPage, viewerClick } from './viewer.js';
import { $, $$, app, box, copyText, phone, reducedMotion, toast } from './dom.js';
import { chooseExpiry, emptyTrash, itemMenu, openTrash, setExpiry } from './actions.js';
import {
  CURVE,
  FADE,
  drawWhenStill,
  finishLayout,
  flights,
  moving,
  needsStill,
  retarget,
  switchLayout,
} from './movement.js';
import { act, draw } from './render.js';
import { refreshWaiting, requestUpdate } from './versions.js';
import { refreshJoin } from './controls.js';
import { awake } from './pages.js';

document.addEventListener('click', event => {
  const target = event.target;
  const button = target.closest('button,li,.scrim');
  if (!target.closest('.menu') && !(button && (button.dataset.menu || 'mach' in button.dataset || 'more' in button.dataset))) closeMenu();
  if (target === searchDialog) return target.close();
  if (!button || !snapshot) return;
  const data = button.dataset;
  if (ui.open && button.closest('.view') && viewerClick(data, button)) return;
  if (data.go) showPage(data.go);
  else if (data.open) openItem(data.open, button);
  else if ('find' in data) openSearch();
  else if (data.h) selectResult(+data.h);
  else if ('slim' in data) {
    app.classList.toggle('slim');
    app.classList.remove('auto');
  } else if ('drawer' in data) app.classList.add('drawer');
  else if (button.className === 'scrim') app.classList.remove('drawer');
  else if (data.tab) {
    ui.tab[ui.at] = data.tab;
    if (data.tab === 'Trash') openTrash();
    finishLayout();
    draw();
    reducedMotion.matches ||
      $$('.tabs ~ *', box).forEach(x =>
        x.animate(
          [
            { opacity: 0, transform: 'translateY(4px)' },
            { opacity: 1, transform: 'none' },
          ],
          { duration: FADE, easing: CURVE }
        )
      );
  } else if (data.update) requestUpdate(data.update, +data.of);
  else if ('seen' in data) storeRequest('/seen', {}).then(refreshWaiting, e => toast(cap(e.message)));
  else if (data.retain) setExpiry(data.retain);
  else if (data.expiry) chooseExpiry(data.expiry);
  else if ('empty' in data) emptyTrash();
  else if (data.trashMenu)
    menu(button, [
      {
        icon: 'trash-2',
        label: 'Delete for good',
        action: () => emptyTrash(data.trashMenu),
      },
    ]);
  else if (data.restore)
    act('art.restore', 'art:' + data.restore).then(r => {
      if (r.ok) {
        toast('It is back');
        openTrash();
      }
    });
  else if (data.as) switchLayout(data.as, draw);
  else if (data.menu) itemMenu(button, data.menu);
  else if ('more' in data)
    menu(
      button,
      [...button.nextElementSibling.children].map(real =>
        real.matches('hr') ? '-' : { label: real.textContent.trim(), action: () => real.click() }
      ),
      0,
      button.closest('.head') && thing(ui.at) ? ui.at : ''
    );
  else if (data.copy) copyText(data.copy);
  else if ('close' in data) closeItem();
  else if ('mach' in data)
    menu(
      button,
      snapshot.machines.map(host => ({
        icon: host.always ? 'server' : 'laptop',
        label: host.name,
        detail: host.flag || !host.online ? awake(host) : '',
        action: () => showPage(host.id),
      })),
      'by'
    );
});

document.addEventListener('keydown', event => {
  if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k') {
    event.preventDefault();
    searchDialog.open ? searchDialog.close() : snapshot && openSearch();
  }
  if (event.key === 'Escape') {
    if (document.querySelector('#edit[open]')) return;
    if ($('.menu')) return closeMenu(true);
    if (searchDialog.open || $('#sure').open) return;
    if (app.classList.contains('drawer')) return app.classList.remove('drawer');
    if (ui.open) escapeViewer();
  }
  const popup = $('.menu');
  if (popup && (event.key === 'ArrowDown' || event.key === 'ArrowUp')) {
    event.preventDefault();
    const buttons = $$('button', popup);
    const i = buttons.indexOf(document.activeElement);
    buttons[(i + (event.key === 'ArrowDown' ? 1 : buttons.length - 1)) % buttons.length].focus();
  }
});
addEventListener('resize', () => {
  closeMenu();
  finishLayout();
  flights.forEach(retarget);
});
const sidebar = $('aside');
let drawerOpen = false;
function syncDrawer() {
  const open = phone.matches && app.classList.contains('drawer');
  sidebar.inert = phone.matches && !open;
  $('main').inert = open;
  if (open !== drawerOpen) {
    drawerOpen = open;
    if (open)
      $$('button:not([disabled])', sidebar)
        .find(b => b.getClientRects().length)
        ?.focus();
    else if (phone.matches && !$('dialog[open]')) $('[data-drawer]')?.focus();
  }
}
new MutationObserver(syncDrawer).observe(app, { attributes: true, attributeFilter: ['class'] });
phone.onchange = () => {
  app.classList.remove('drawer');
  syncDrawer();
  draw();
};
syncDrawer();
document.addEventListener('keydown', event => {
  if (drawerOpen && event.key === 'Tab') {
    const buttons = $$('button:not([disabled])', sidebar).filter(b => b.getClientRects().length);
    const end = event.shiftKey ? 0 : buttons.length - 1;
    if (document.activeElement === buttons[end]) {
      event.preventDefault();
      buttons[event.shiftKey ? buttons.length - 1 : 0].focus();
    }
  }
});
$('#updated button').onclick = () => location.reload();
let closing = false;
for (const dialog of $$('dialog')) {
  new MutationObserver(() => {
    if (dialog.open) {
      if (!history.state?.dialog) history.pushState({ dialog: true }, '');
    } else if (history.state?.dialog && !$('dialog[open]')) {
      closing = true;
      history.back();
    }
  }).observe(dialog, { attributes: true, attributeFilter: ['open'] });
}
addEventListener('popstate', () => {
  if (closing) {
    closing = false;
    return;
  }
  const dialog = $('dialog[open]');
  if (dialog) {
    dialog.close();
    return;
  }
  if (snapshot) followAddress();
});
addEventListener('beforeunload', event => {
  if ($('dialog[open] form[data-dirty]')) {
    event.preventDefault();
    event.returnValue = true;
  }
});
addEventListener('hashchange', () => snapshot && !ui.open && followAddress());

document.addEventListener('pointerover', event => {
  const trigger = event.target.closest('[data-open]');
  if (trigger && snapshot && !ui.open && thing(trigger.dataset.open)?.picture && needsStill(trigger.dataset.open))
    new Image().src = pagePicture(trigger.dataset.open);
});

onSnapshot(previous => {
  if (!previous) {
    const route = readAddress();
    if (route.at) ui.at = route.at;
    else if (route.open?.startsWith('art:')) ui.at = 'artifacts';
    draw(true);
    if (route.open) followAddress(true);
  } else drawWhenStill(draw);

  if (ui.awaits && snapshot.resources[ui.awaits]) {
    ui.awaits = '';
    followAddress();
  }
  refreshJoin();
  if (previous?.now !== snapshot.now) refreshWaiting();
});

setInterval(() => snapshot && !document.hidden && !moving() && draw(), 20000);
