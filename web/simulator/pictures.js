import { KEY, PARITY, readVideo, recover } from './wire.js';

export const after = (a, b) => ((a - b) | 0) > 0;

// The name of the codec for the decoder, from the settings at the start of a key picture.
export function codec(data) {
  let video = false;
  for (let i = 3; i + 3 < data.length; i++) {
    if (data[i - 1] !== 1 || data[i - 2] || data[i - 3]) continue;
    if ((data[i] & 31) === 7)
      return 'avc1.' + Array.from(data.subarray(i + 1, i + 4), v => v.toString(16).padStart(2, '0')).join('');
    const type = (data[i] >> 1) & 63;
    if (type === 32 && data[i + 1] === 1) video = true;
    else if (video && type === 33 && data[i + 1] === 1) {
      // HEVC puts a 3 after two zeros. Leave those out of the 13 bytes with the profile.
      const plain = [];
      for (let j = i + 2, zeros = 0; j < data.length && plain.length < 13; j++) {
        if (zeros === 2 && data[j] === 3) {
          zeros = 0;
          continue;
        }
        plain.push(data[j]);
        zeros = data[j] === 0 ? zeros + 1 : 0;
      }
      if (plain.length < 13) continue;
      let compatible = 0;
      for (let b = 0; b < 32; b++) if ((plain[2 + (b >> 3)] >> (7 - (b & 7))) & 1) compatible |= 1 << b;
      const limits = plain.slice(6, 12);
      while (limits.length > 1 && limits.at(-1) === 0) limits.pop();
      const hex = v => v.toString(16).toUpperCase();
      return [
        'hvc1',
        ['', 'A', 'B', 'C'][plain[1] >> 6] + (plain[1] & 31),
        hex(compatible >>> 0),
        (plain[1] & 32 ? 'H' : 'L') + plain[12],
        ...limits.map(hex),
      ].join('.');
    }
  }
  throw Error('The picture has no H.264 or HEVC settings');
}

// Puts the chunks of each picture together and hands them to the decoder in order. A slot starts as a gap,
// becomes a part of a picture, then a whole one. It stays after that, to count what comes late.
export class Pictures {
  constructor(decode, reset) {
    this.decode = decode;
    this.reset = reset;
    this.slots = new Map();
    this.receipts = [];
  }

  start(epoch) {
    this.epoch = epoch;
    this.slots.clear();
    this.receipts.length = 0;
    this.latest = this.base = this.complete = this.broken = undefined;
    this.lastKey = -Infinity;
    this.reset();
  }

  enter(epoch) {
    if (epoch === this.epoch) return true;
    if (this.epoch != null && ((epoch - this.epoch) & 65535) >= 32768) return false;
    this.start(epoch);
    return true;
  }

  // Nothing came of the pictures up to this one. Ask for all of them until k is known.
  miss(frame, now) {
    const gap = this.latest == null ? 1 : Math.min(39, (frame - this.latest) | 0);
    for (let i = gap - 1; i >= 0; i--) this.slots.set((frame - i) >>> 0, { first: now, last: -Infinity });
  }

  // The Mac says which picture is its newest.
  expect(epoch, frame, now) {
    if (!this.enter(epoch) || (this.latest != null && !after(frame, this.latest))) return;
    this.miss(frame, now);
    this.latest = frame;
  }

  receive(bytes, now) {
    const packet = readVideo(bytes);
    if (!packet || (packet.k - 1) * packet.payload.length >= packet.size) return;
    const { payload, index, ...h } = packet;
    h.flags &= ~PARITY;
    const { frame, epoch, k, n } = h;
    if (!this.enter(epoch)) return;
    let s = this.slots.get(frame);
    if (s?.seen?.[index]) return;
    if (s?.h) {
      if (s.h.k !== k || s.h.size !== h.size) return;
      s.h.n = Math.max(s.h.n, n);
      s.seen[index] = 1;
      s.count++;
      if (!s.chunks || (this.base != null && !after(frame, this.base))) return;
    } else {
      if (this.base != null && !after(frame, this.base)) return;
      if (this.latest != null && ((this.latest - frame) | 0) >= 40) return;
      if (this.latest == null || after(frame, this.latest)) {
        if (!(h.flags & KEY)) this.miss((frame - 1) >>> 0, now);
        this.latest = frame;
        for (const f of this.slots.keys()) if (((frame - f) | 0) >= 40) this.slots.delete(f);
      }
      s ??= { first: now, last: -Infinity };
      Object.assign(s, {
        h,
        seen: new Uint8Array(255),
        count: 1,
        chunks: new Array(n),
        delay: (now * 1000 - h.capture) | 0,
      });
      s.seen[index] = 1;
      this.slots.set(frame, s);
      this.receipts.push(s);
    }
    s.chunks[index] = payload;
    if (s.count === k) {
      const chunks = recover(s.chunks, k);
      s.data = new Uint8Array(h.size);
      for (let i = 0; i < k; i++) {
        const start = i * payload.length;
        s.data.set(chunks[i].subarray(0, h.size - start), start);
      }
      s.chunks = null;
      if (this.complete == null || after(frame, this.complete)) this.complete = frame;
      this.drain(s);
    }
    return true;
  }

  drain(s) {
    while (s?.data && (s.h.flags & KEY || s.h.base === this.base || this.slots.get(s.h.base)?.submitted)) {
      this.base = s.h.frame;
      this.decode(s.h, s.data);
      s.submitted = true;
      s.data = null;
      // Usually the next one. A fresh start may build on an earlier picture.
      s = undefined;
      for (const [frame, candidate] of this.slots)
        if (candidate.data && after(frame, this.base) && this.slots.get(candidate.h.base)?.submitted) {
          s = candidate;
          break;
        }
    }
  }

  // What to ask for again now, and when to look next.
  requests(now, rtt) {
    const missing = [];
    let broken,
      next = Infinity;
    const retry = Math.max(12, rtt + 6);
    for (const [frame, s] of this.slots) {
      if (this.base != null && !after(frame, this.base)) continue;
      if (s.data) {
        broken ??= s.first;
        continue;
      }
      const due = Math.max(s.first + (frame === this.latest ? 6 : 0), s.last + retry);
      if (now < due && s.last === -Infinity) {
        next = Math.min(next, due);
        continue;
      }
      broken ??= s.first;
      if (now >= due && missing.length < 16) {
        missing.push({ frame, need: s.h ? s.h.k - s.count : 255 });
        s.last = now;
      }
      next = Math.min(next, Math.max(now + 1, s.last + retry));
    }
    this.broken = broken == null ? undefined : (this.broken ?? broken);
    const deadline = this.broken == null ? Infinity : Math.max(this.broken + 1.5 * rtt + 30, this.lastKey + retry);
    const key = now >= deadline;
    if (key) this.lastKey = now;
    return { key, missing, next: Math.min(next, key ? now + retry : deadline) };
  }

  network(now) {
    while (this.receipts.length && this.receipts[0].first < now - 3000) this.receipts.shift();
    let total = 0,
      lost = 0;
    for (const s of this.receipts)
      if (s.first >= now - 250 && now - s.first >= 6) {
        total += s.h.n;
        lost += s.h.n - s.count;
      }
    // A full queue slows even the quickest picture of the last 125 ms. Jitter and a short silence don't.
    const quickest = list => Math.min(...list.map(s => (s.delay - this.receipts[0].delay) | 0));
    const rise = quickest(this.receipts.filter(s => s.first >= now - 125)) - quickest(this.receipts);
    return {
      trend: Number.isFinite(rise) ? Math.round(rise / 100) : 0,
      loss: total ? Math.round((100 * lost) / total) : 0,
    };
  }
}
