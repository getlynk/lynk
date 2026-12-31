import { begin, move, end } from './wire.js';

// A finger may start a little beside the simulator, as for a swipe from its edge.
const reach = 40;
// iOS ignores a touch that starts within 6 points of the edge, or a few more on the right: a real screen marks
// those, and this way in cannot. So it starts a little further in.
const leftmost = 0.022,
  rightmost = 0.97,
  bottom = 0.985;

function time(event) {
  let t = event.timeStamp;
  if (t > 1e12) t -= performance.timeOrigin;
  return t > 0 && t <= performance.now() + 10 ? t : performance.now();
}

// `home` is called for a swipe up from the bottom edge. `whole` is for Android, which takes touches up to the edge and
// has its own gestures there. Returns what lifts the finger.
// A second finger can join, for a pinch: every sample has the place of both. The gesture ends with the first one.
export function pointers(area, screen, enabled, send, home, whole = () => false) {
  let id, second, last, other, outside, rising, mirror;
  const unit = value => Math.min(1, Math.max(0, value));
  function at(event) {
    const bounds = screen.getBoundingClientRect();
    return { x: unit((event.clientX - bounds.x) / bounds.width), y: unit((event.clientY - bounds.y) / bounds.height) };
  }
  function beside(event) {
    const b = screen.getBoundingClientRect();
    return (
      event.clientX < b.left - reach ||
      event.clientX > b.right + reach ||
      event.clientY < b.top - reach ||
      event.clientY > b.bottom + reach
    );
  }
  function sample(event, phase) {
    if (event.pointerId !== id) other = at(event);
    else {
      let { x, y } = at(event);
      const inside = whole() ? x : Math.min(rightmost, Math.max(leftmost, x));
      if (phase === begin) outside = true;
      if ((outside &&= x !== inside)) x = inside;
      last = { x, y };
      if (mirror) other = { x: 1 - x, y: 1 - y };
    }
    return { phase, t: time(event), ...last, other };
  }
  function release(event) {
    if (id == null) return;
    if (event && event.pointerId === second) {
      second = other = undefined;
      return send([{ phase: move, t: time(event), ...last }]);
    }
    if (event && event.pointerId !== id) return;
    const lifted = event?.type === 'pointerup';
    if (rising == null) send([lifted ? sample(event, end) : { phase: end, t: event ? time(event) : performance.now(), ...last, other }]);
    else if (lifted && rising - at(event).y > 0.1) home();
    id = second = other = rising = undefined;
  }
  area.onpointerdown = e => {
    if (!enabled() || e.button !== 0 || beside(e)) return;
    if (id != null) {
      if (second != null || rising != null || mirror || e.pointerType !== 'touch') return;
      e.preventDefault();
      second = e.pointerId;
      area.setPointerCapture(second);
      return send([sample(e, move)]);
    }
    if (!e.isPrimary) return;
    e.preventDefault();
    id = e.pointerId;
    area.setPointerCapture(id);
    mirror = false;
    const first = sample(e, begin);
    rising = first.y > bottom && !whole() ? first.y : undefined;
    if (rising != null) return;
    send([first]);
    // A mouse pinches with the Option key, as in Apple's Simulator.
    if ((mirror = e.altKey)) send([sample(e, move)]);
  };
  area.onpointermove = e => {
    if (id == null || (e.pointerId !== id && e.pointerId !== second) || rising != null) return;
    const events = e.getCoalescedEvents?.() ?? [];
    const points = events.map(s => sample(s, move));
    const newest = events.at(-1);
    if (newest?.timeStamp !== e.timeStamp || newest.clientY !== e.clientY || newest.clientX !== e.clientX)
      points.push(sample(e, move));
    send(points);
  };
  area.onpointerup = area.onpointercancel = area.onlostpointercapture = release;
  for (const name of ['gesturestart', 'gesturechange', 'contextmenu', 'touchstart', 'touchmove'])
    area.addEventListener(name, e => e.preventDefault(), { passive: false });
  addEventListener('blur', () => release());
  return release;
}
