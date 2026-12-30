import { KEY, HELD } from './wire.js';

const frame = 1000 / 60;
const goal = 2; // ms that a picture is there before its refresh
const wrap = ms => ms - frame * Math.round(ms / frame);

// Shows each picture a fixed delay after its frame on the simulator's clock (`madeAt`), one per screen
// refresh. The delay follows the slowest picture of each quarter second, but for the worst few of the last
// 8 s: what happens again and again gets hidden, a rare hiccup costs some refreshes and no lag. It never
// waits more than 80 ms longer than for the quickest picture. A picture that comes too late is skipped if the next one is there
// too. `delay` contains the unknown offset between both clocks, which cancels out.
export class Pacer {
  constructor(drop, memory = 32) {
    this.drop = drop;
    this.memory = memory;
    this.reset();
  }

  reset() {
    this.queue?.forEach(this.drop);
    Object.assign(this, {
      queue: [],
      slowest: [],
      fastest: Infinity,
      delay: undefined,
      at: undefined,
      phase: 0,
      owed: false,
    });
  }

  add(picture, now) {
    this.queue.push(picture);
    const ms = now - picture.madeAt;
    this.delay ??= ms;
    // These take longer by design, and are rare or hardly differ from the last.
    if (picture.flags & (KEY | HELD)) return;
    if (now - this.slowest[0]?.at < 250) this.slowest[0].ms = Math.max(this.slowest[0].ms, ms);
    else this.slowest.unshift({ at: now, ms });
    this.fastest = Math.min(ms, this.fastest + 0.001);
    this.slowest.splice(this.memory);
  }

  // The picture to draw at this refresh, or undefined to leave the last one.
  next(now) {
    const { queue } = this;
    let pick = -1;
    if (this.delay != null) {
      const more = this.need() - this.delay;
      this.delay += more > 0 ? Math.min(1, more) : Math.max(more, more * 0.05 - 0.05);
      // Not every refresh comes at the same distance from the frame that is due. Stay with one picture per
      // refresh until it is clearly early or late. After a late picture or a missed refresh, or when there
      // is no doubt which refresh is meant, catch up as soon as possible.
      const behind = this.owed || now - this.at > frame * 1.5 || Math.abs(wrap(this.phase)) < 3;
      const late = p => now - p.madeAt - this.delay;
      queue.forEach((p, i) => {
        if (late(p) >= (!i ? -4 : behind ? 0 : 4)) pick = i;
      });
      this.owed = pick < 0 || (behind && late(queue[pick]) > frame - 4);
    }
    this.at = now;
    if (pick < 0) return;
    for (let i = 0; i < pick; i++) this.drop(queue.shift());
    const picture = queue.shift();
    this.phase += 0.1 * wrap(now - picture.madeAt - this.delay - goal - this.phase);
    return picture;
  }

  need() {
    if (!this.slowest.length) return this.delay;
    const sorted = this.slowest.map(s => s.ms).sort((a, b) => b - a);
    const rare = Math.min(2, (sorted.length + 4) >> 2, sorted.length - 1);
    return Math.min(this.fastest + 80, sorted[rare] + 1);
  }
}

// Calls `show` once per screen refresh. The page's thread says when, but on a phone it misses one now and
// then. The screen does not, so this goes on alone.
export class Beat {
  alone = 0;

  constructor(show, now) {
    this.show = show;
    this.now = now;
  }

  // `at` is when the refresh began. One that comes late has been served already.
  tick(at) {
    const steps = this.last == null ? Infinity : Math.round((at - this.last) / frame - 0.2);
    this.alone = 0;
    if (steps <= 0) this.last += (at - this.last) * 0.1;
    else this.go(steps > 5 ? at : this.last + steps * frame + (at - this.last - steps * frame) * 0.2);
  }

  go(at) {
    this.last = at;
    clearTimeout(this.timer);
    // The page may have stopped. Then stop as well.
    if (this.alone < 30)
      this.timer = setTimeout(
        () => {
          this.alone++;
          this.go(this.last + frame);
        },
        at + frame + 5 - this.now()
      );
    this.show(at);
  }

  stop() {
    clearTimeout(this.timer);
  }
}
