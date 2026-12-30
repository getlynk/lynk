import { icon } from './icons.js';
export const $ = (s, e = document) => e.querySelector(s);
export const $$ = (s, e = document) => [...e.querySelectorAll(s)];
export const esc = s =>
  String(s ?? '').replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' })[c]);
export const app = $('#app');
export const main = $('main');
export const box = $('#box');
export const reducedMotion = matchMedia('(prefers-reduced-motion:reduce)');
export const phone = matchMedia('(max-width:720px)');

const keyOf = n => (n.nodeType === 1 ? n.dataset.k || n.id || '' : '');

/** Makes `el` look like `html` and leaves alone what is the same, so focus, scrolling and running movements survive. */
export function morph(el, html) {
  const template = document.createElement('template');
  template.innerHTML = html;
  reconcile(el, template.content);
}

export function reconcile(parent, template) {
  const old = new Map([...parent.childNodes].filter(keyOf).map(nextNode => [keyOf(nextNode), nextNode]));
  const stays = new Set([...template.childNodes].map(keyOf));
  let cursor = parent.firstChild;
  for (const nextNode of [...template.childNodes]) {
    const key = keyOf(nextNode);
    let current = key
      ? old.get(key)
      : cursor && !keyOf(cursor) && cursor.nodeType === nextNode.nodeType && cursor.nodeName === nextNode.nodeName
        ? cursor
        : null;
    if (current && current.nodeName !== nextNode.nodeName) current = null;
    if (!current) {
      parent.insertBefore(nextNode, cursor);
      continue;
    }
    while (
      key &&
      cursor &&
      cursor !== current &&
      (cursor.nodeType !== 1 || (keyOf(cursor) && !stays.has(keyOf(cursor))))
    ) {
      const next = cursor.nextSibling;
      cursor.remove();
      cursor = next;
    } // what goes, goes first: moving something would cut its movement short
    if (current !== cursor) parent.insertBefore(current, cursor);
    else cursor = cursor.nextSibling;
    if (current.nodeType !== 1) {
      if (current.nodeValue !== nextNode.nodeValue) current.nodeValue = nextNode.nodeValue;
      continue;
    }
    for (const attr of [...current.attributes])
      if (
        !nextNode.hasAttribute(attr.name) &&
        attr.name !== 'aria-expanded' &&
        attr.name !== 'open' &&
        !(attr.name === 'style' && current.style.visibility)
      )
        current.removeAttribute(attr.name);
    for (const attr of nextNode.attributes)
      if (current.getAttribute(attr.name) !== attr.value) current.setAttribute(attr.name, attr.value);
    if (!('keep' in current.dataset) && current.innerHTML !== nextNode.innerHTML) reconcile(current, nextNode);
  }
  while (cursor) {
    const next = cursor.nextSibling;
    cursor.remove();
    cursor = next;
  }
}

export function trouble(name, text) {
  dialog(
    `${name}: that did not work`,
    `<pre>${esc((text || 'No reason was given.').replace(/^REFUSED: /, '').slice(0, 900))}</pre>`,
    [['Close', 1]]
  );
}

export const closeButton = '<button type="button" class="ib" data-dismiss aria-label="Close">' + icon('x') + '</button>';
export const dialogHeader = (title, id) => `<header><h2 id="${id}-title">${esc(title)}</h2>${closeButton}</header>`;

// A phone keyboard can shrink the visual viewport without changing dvh.
function fitDialogs() {
  const view = window.visualViewport;
  document.documentElement.style.setProperty('--visible', view.height + 'px');
  document.documentElement.style.setProperty('--view-top', view.offsetTop + 'px');
}
if (window.visualViewport) {
  fitDialogs();
  visualViewport.addEventListener('resize', fitDialogs);
  visualViewport.addEventListener('scroll', fitDialogs);
}

export function setupDialog(modal) {
  modal.setAttribute('aria-labelledby', modal.id + '-title');
  modal.addEventListener('beforetoggle', event => {
    if (event.newState !== 'open') return;
    // The change request in the viewer supplies its own heading and actions.
    const heading = $(':scope > h2', modal);
    if (heading) heading.outerHTML = dialogHeader(heading.textContent, modal.id);
  });
  modal.addEventListener('click', event => {
    if (event.target.closest('[data-dismiss], [data-cancel]')) return modal.close();
    if (event.target !== modal) return;
    event.stopImmediatePropagation();
    const r = modal.getBoundingClientRect();
    if (event.clientX >= r.left && event.clientX <= r.right && event.clientY >= r.top && event.clientY <= r.bottom) return;
    if ($('form[data-dirty]', modal)) return;
    if (modal.id === 'sure' && $$('textarea,input', modal).some(x => x.value !== x.defaultValue)) return;
    modal.close();
  });
}
setupDialog($('#sure'));

export function dialog(title, body, buttons) {
  const modal = $('#sure');
  const footer = buttons.some(b => b[2]) ? `<footer class="btns">
    ${buttons.map(([label, k], n) => `<button class="btn ${k ? 'k' : ''}" data-b="${n}">${esc(label)}</button>`).join('')}
  </footer>` : '';
  modal.innerHTML = dialogHeader(title, modal.id) + `<div class="say">${body}</div>` + footer;
  modal.onclick = e => {
    const button = e.target.closest('[data-b]');
    if (button) {
      modal.close();
      buttons[button.dataset.b][2]?.();
    }
  };
  modal.open || modal.showModal();
  $('.btns button', modal)?.focus();
}
let toastTimer;

export const toast = (text, label, action) => {
  const message = $('.toast');
  message.innerHTML = `<span>${esc(text)}</span>${label ? `<button>${label}</button>` : '<span></span>'}`;
  message.classList.add('on');
  if (label)
    $('button', message).onclick = () => {
      message.classList.remove('on');
      action && action();
    };
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => message.classList.remove('on'), 6000);
};

export const copyText = text => {
  navigator.clipboard?.writeText(text).then(
    () => toast('Copied'),
    () => toast('Your browser did not allow copying')
  );
};

export const copyBox = (label, text) =>
  `<div class="copyline"><code>${esc(text)}</code><button type="button" class="ib" aria-label="Copy ${esc(label)}">${icon('copy')}</button></div>`;

// Read one-time values from their displayed text without another copy in a data attribute.
document.addEventListener('click', async event => {
  const button = event.target.closest('.copyline button');
  if (!button) return;
  event.stopImmediatePropagation();
  try {
    await navigator.clipboard.writeText(button.previousElementSibling.textContent);
    button.dataset.feedback = 'Copied';
  } catch {
    button.dataset.feedback = 'Select text to copy';
  }
  clearTimeout(button.copyTimer);
  button.copyTimer = setTimeout(() => delete button.dataset.feedback, 1800);
});
