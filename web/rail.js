// The rail of sections: what marks the section one is in glides to the next one, and follows a finger that slides along.
import { $, $$ } from './dom.js';

const rail = $('.rail');
let finger; // { id, y, on }: pressed, and with `on` sliding, over that button

const buttons = () => $$('.dock button', rail);

/** Moves the mark to a button: to the section one is in, unless a finger holds it. */
export function mark(to = finger?.on || $('[aria-current]', rail)) {
  const dock = $('.dock', rail);
  if (!to || !dock.clientHeight) return;
  for (const b of buttons()) b.classList.toggle('on', b === to);
  const below = dock.clientHeight - to.offsetTop - to.offsetHeight;
  // The side ahead leaves first, so the mark stretches on its way.
  rail.classList.toggle('down', below < parseFloat(rail.style.getPropertyValue('--below')));
  rail.style.setProperty('--above', to.offsetTop + 'px');
  rail.style.setProperty('--below', below + 'px');
}
new ResizeObserver(() => mark()).observe(rail);

rail.addEventListener('pointerdown', e => {
  if (e.pointerType !== 'mouse' && e.isPrimary && e.target.closest('.dock button')) finger = { id: e.pointerId, y: e.clientY };
});
addEventListener('pointermove', e => {
  if (e.pointerId !== finger?.id || (!finger.on && Math.abs(e.clientY - finger.y) < 12)) return;
  const all = buttons();
  const on = all.find(b => e.clientY < b.getBoundingClientRect().bottom) || all.at(-1);
  if (on === finger.on) return;
  finger.on = on;
  rail.classList.add('held');
  mark();
});
for (const type of ['pointerup', 'pointercancel'])
  addEventListener(type, e => {
    if (e.pointerId !== finger?.id) return;
    const { on } = finger;
    finger = null;
    if (!on) return;
    rail.classList.remove('held');
    if (type === 'pointerup' && !on.matches('[aria-current]')) on.click();
    mark();
  });
