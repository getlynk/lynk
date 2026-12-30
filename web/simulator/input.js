import { begin, move, end, writeInput } from './wire.js';

// A packet can get lost, so each carries what the Mac has not confirmed yet, and goes out three times.
// The last one is repeated as long as the finger is down or something is not confirmed: the Mac lifts a finger
// that it hears nothing of for half a second.
// It has one gesture and consecutive numbers. The start and end of a gesture are never left out.
export class Input {
  pending = [];
  gesture = 0;
  seq = 0;
  down = false;
  constructor(send) {
    this.send = send;
  }

  confirm(seq) {
    this.pending = this.pending.filter(s => ((s.seq - seq) | 0) > 0);
  }

  add(points) {
    for (const point of points) {
      if (point.phase === begin) this.gesture = (this.gesture + 1) & 65535;
      this.down = point.phase !== end;
      this.seq = (this.seq + 1) >>> 0;
      this.pending.push({ ...point, seq: this.seq, gesture: this.gesture });
    }
    this.pending = this.pending.filter((s, i, all) => i >= all.length - 32 || s.phase !== move);
    const packets = [];
    for (let i = 0; i < this.pending.length;) {
      const first = this.pending[i];
      let j = i + 1;
      while (
        j < this.pending.length &&
        j - i < 32 &&
        first.gesture === this.pending[j].gesture &&
        this.pending[j].seq === (first.seq + j - i) >>> 0
      )
        j++;
      packets.push(writeInput(first.gesture, this.pending[j - 1].seq, this.pending.slice(i, j)));
      i = j;
    }
    this.go(packets, 0);
  }

  go(packets, times) {
    packets.forEach(p => this.send(p));
    clearTimeout(this.timer);
    if (times < 2 || this.down || this.pending.length)
      this.timer = setTimeout(() => this.go(packets, times + 1), [8, 16][times] ?? 100);
  }
}
