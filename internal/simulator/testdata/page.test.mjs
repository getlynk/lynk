// The code of web/simulator, run by TestPage.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { Pictures, codec } from '../../../web/simulator/pictures.js';
import { Input } from '../../../web/simulator/input.js';
import { Pacer, Beat } from '../../../web/simulator/pace.js';
import { layout, blurred, button, pixels } from '../../../web/simulator/layout.js';
import { pointers } from '../../../web/simulator/touch.js';
import * as w from '../../../web/simulator/wire.js';

const { KEY, PARITY, begin, move, end } = w;
const vectors = JSON.parse(readFileSync(new URL('vectors.json', import.meta.url)));
const hex = bytes => Buffer.from(bytes).toString('hex');
const unhex = text => new Uint8Array(Buffer.from(text, 'hex'));

// What the Mac does.
function split(picture, chunk) {
  const k = Math.ceil(picture.length / chunk),
    size = Math.ceil(picture.length / k);
  return Array.from({ length: k }, (_, i) => {
    const out = new Uint8Array(size);
    out.set(picture.subarray(i * size, (i + 1) * size));
    return out;
  });
}
function parity(chunks, count) {
  const k = chunks.length;
  return Array.from({ length: count }, (_, p) => {
    const out = new Uint8Array(chunks[0].length);
    w.row(k + p, k).forEach((factor, c) => w.addScaled(out, chunks[c], factor));
    return out;
  });
}
function writeVideo(h, payload) {
  const out = new Uint8Array(w.header + payload.length),
    v = new DataView(out.buffer);
  out.set([w.VIDEO, h.flags]);
  v.setUint16(2, h.epoch);
  v.setUint32(4, h.frame);
  v.setUint32(8, h.base);
  v.setUint32(12, h.capture ?? 0);
  v.setUint32(20, h.size);
  out.set([h.index, h.k, h.n], 24);
  out.set(payload, w.header);
  return out;
}
function readInput(bytes) {
  const v = new DataView(bytes.buffer),
    count = bytes[1],
    seq = v.getUint32(4);
  const samples = Array.from({ length: count }, (_, i) => ({
    seq: seq - count + 1 + i,
    dt: v.getUint16(12 + 11 * i) / 10,
  }));
  return { gesture: v.getUint16(2), seq, samples };
}

test('packets match the ones that the Mac tests with', () => {
  const picture = unhex(vectors.picture),
    chunks = split(picture, 1100);
  assert.deepEqual(chunks.map(hex), vectors.chunks);
  assert.deepEqual(parity(chunks, 2).map(hex), vectors.parity);
  const { payload, ...head } = w.readVideo(unhex(vectors.video));
  const { input, ...header } = vectors.header;
  assert.deepEqual(head, header);
  assert.equal(hex(payload), vectors.chunks[1]);
  assert.equal(w.readVideo(unhex(vectors.video).subarray(1)), undefined);
  assert.equal(hex(w.writeInput(9, 814, vectors.input.samples)), vectors.input.bytes);
  assert.equal(hex(w.writeFeedback(vectors.feedback)), vectors.feedback.bytes);
  const { epoch, received, frame, echo, held } = vectors.state;
  assert.deepEqual(w.readState(unhex(vectors.state.bytes)), { ready: true, epoch, received, frame, echo, held });
});

test('any three of five chunks make the picture', () => {
  const all = [...vectors.chunks, ...vectors.parity].map(unhex),
    picture = unhex(vectors.picture);
  for (let a = 0; a < 5; a++)
    for (let b = a + 1; b < 5; b++) {
      const got = w.recover(
        all.map((c, i) => (i === a || i === b ? undefined : c)),
        3
      );
      assert.deepEqual(Buffer.concat(got).subarray(0, picture.length), Buffer.from(picture));
    }
  assert.equal(w.recover([all[0], undefined, undefined, all[3], undefined], 3), undefined);
});

const data = Uint8Array.of(1, 2, 3, 4, 5, 6, 7, 8);
function packet(frame, index, key = false, epoch = 1) {
  const chunks = split(data, 3);
  return writeVideo(
    {
      frame,
      epoch,
      base: key ? frame : frame - 1,
      k: 3,
      n: 4,
      index,
      size: data.length,
      flags: (key ? KEY : 0) | (index === 3 ? PARITY : 0),
    },
    index === 3 ? parity(chunks, 1)[0] : chunks[index]
  );
}
function receiver() {
  const decoded = [];
  const p = new Pictures(
    (h, bytes) => {
      assert.deepEqual(bytes, data);
      assert.equal(h.flags & PARITY, 0);
      decoded.push(h.frame);
    },
    () => (decoded.length = 0)
  );
  const send = (frame, indices, at, key = false, epoch = 1) => {
    for (const i of indices) p.receive(packet(frame, i, key, epoch), at);
  };
  return { p, decoded, send };
}

test('out of order, duplicates, trimmed padding, one loss and late parity', () => {
  const { p, decoded, send } = receiver();
  send(9, [3, 0, 0, 2], 0, true);
  assert.deepEqual(decoded, [9]);
  assert.equal(p.network(8).loss, 25);
  send(9, [1], 10, true);
  assert.equal(p.network(11).loss, 0);
  assert.deepEqual(p.requests(50, 40).missing, []);
});

test('jitter is not a filling queue', () => {
  const trend = delay => {
    const { p } = receiver();
    for (let i = 0; i < 16; i++)
      p.receive(
        writeVideo(
          {
            frame: i + 1,
            epoch: 1,
            base: i + 1,
            k: 1,
            n: 1,
            index: 0,
            size: 8,
            flags: KEY,
            capture: Math.round(i * 16700 - delay(i) * 1000) >>> 0,
          },
          data
        ),
        i * 16.7
      );
    return p.network(251).trend;
  };
  assert.equal(
    trend(i => 20 + [0, 9, 3, 14, 6][i % 5]),
    0
  );
  assert.ok(trend(i => 20 + 4 * i) > 200);
});

test('request after 6 ms or on the next picture, decode late references too', () => {
  const { p, decoded, send } = receiver();
  send(1, [0], 1, true);
  assert.deepEqual(p.requests(6, 40), { key: false, missing: [], next: 7 });
  assert.deepEqual(p.requests(7, 40).missing, [{ frame: 1, need: 2 }]);
  send(1, [1, 2], 10, true);
  send(2, [0, 2], 11);
  send(3, [0], 12);
  assert.deepEqual(p.requests(12, 40).missing, [{ frame: 2, need: 1 }]);
  send(3, [1, 2], 13);
  assert.deepEqual(p.requests(14, 40).missing, []);
  send(2, [3], 18);
  assert.deepEqual(decoded, [1, 2, 3]);
  assert.equal(p.requests(100, 40).key, false);
});

test('a lost picture breaks the chain until repair or a key, even across wrap', () => {
  const { p, decoded, send } = receiver();
  send(0xffffffff, [0, 1, 2], 0, true);
  send(1, [0, 1, 2], 1);
  assert.deepEqual(p.requests(1, 20).missing, [{ frame: 0, need: 255 }]);
  assert.equal(p.requests(60, 20).key, false);
  assert.equal(p.requests(61, 20).key, true);
  send(2, [0], 62, true);
  send(3, [0, 1, 2], 63, true);
  send(2, [1, 2], 64, true);
  assert.equal(p.requests(130, 20).key, false);
  assert.deepEqual(decoded, [0xffffffff, 3]);
  send(8, [0, 1, 2], 140, true, 2);
  send(9, [0, 1, 2], 141, true, 1);
  assert.deepEqual(decoded, [8]);
});

test('a picture that got lost whole is asked for once the Mac names it', () => {
  const { p, decoded, send } = receiver();
  p.expect(1, 1, 0);
  assert.deepEqual(p.requests(7, 20).missing, [{ frame: 1, need: 255 }]);
  send(1, [0, 1, 2], 20, true);
  p.expect(1, 1, 30);
  assert.deepEqual(p.requests(40, 20).missing, []);
  p.expect(1, 3, 50);
  assert.deepEqual(p.requests(57, 20).missing, [
    { frame: 2, need: 255 },
    { frame: 3, need: 255 },
  ]);
  send(2, [0, 1, 2], 70);
  send(3, [0, 1, 2], 71);
  assert.deepEqual(decoded, [1, 2, 3]);
  p.expect(2, 4, 90);
  p.expect(1, 9, 91);
  assert.deepEqual(p.requests(97, 20).missing, [{ frame: 4, need: 255 }]);
});

test('repeat at 8 and 24 ms from the newest event, dropping acknowledged history', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const sent = [],
    input = new Input(bytes => sent.push(readInput(bytes)));
  const point = (phase, t) => ({ t, x: 0.4, y: 0.5, phase });
  input.add([point(begin, 0)]);
  t.mock.timers.tick(7);
  assert.equal(sent.length, 1);
  input.add([point(move, 4), point(move, 7)]);
  t.mock.timers.tick(7);
  assert.deepEqual(
    sent.map(p => p.seq),
    [1, 3]
  );
  assert.deepEqual(
    sent[1].samples.map(s => s.dt),
    [7, 3, 0]
  );
  t.mock.timers.tick(1);
  input.confirm(3);
  t.mock.timers.tick(16);
  assert.deepEqual(
    sent.map(p => p.seq),
    [1, 3, 3, 3]
  );
  input.add([point(end, 40)]);
  assert.deepEqual(
    sent.at(-1).samples.map(s => s.seq),
    [4]
  );
});

test('a resting finger is still there, and one that left goes on until the Mac knows', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const sent = [],
    input = new Input(bytes => sent.push(readInput(bytes).seq));
  input.add([{ phase: begin, t: 0, x: 0.4, y: 0.5 }]);
  input.confirm(1);
  const during = ms => {
    sent.length = 0;
    for (let i = 0; i < ms; i++) t.mock.timers.tick(1);
    return sent.length;
  };
  during(1000);
  assert.ok(during(400) >= 3);
  input.add([{ phase: end, t: 1400, x: 0.4, y: 0.5 }]);
  during(24);
  assert.ok(during(400) >= 3);
  assert.equal(sent[0], 2);
  input.confirm(2);
  during(100);
  assert.equal(during(1000), 0);
});

test('keep unconfirmed boundaries without renumbering a long gesture or crossing a new one', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const sent = [],
    input = new Input(bytes => sent.push(readInput(bytes)));
  const phases = [begin, ...Array(50).fill(move), end, begin];
  input.add(phases.map((phase, t) => ({ phase, t, x: 0.2, y: 0.3 })));
  assert.deepEqual(
    sent.map(p => [p.gesture, p.samples[0].seq, p.seq]),
    [
      [1, 1, 1],
      [1, 22, 52],
      [2, 53, 53],
    ]
  );
});

test('a repair can extend n with fresh parity before the original parity arrives', () => {
  const { p, decoded, send } = receiver();
  send(1, [1], 0, true);
  p.requests(6, 20);
  const extra = parity(split(data, 3), 2)[1];
  p.receive(
    writeVideo({ frame: 1, epoch: 1, base: 1, k: 3, n: 5, index: 4, size: data.length, flags: KEY | PARITY }, extra),
    10
  );
  send(1, [3], 12, true);
  assert.deepEqual(decoded, [1]);
});

test('configure AVC from the SPS after an access unit delimiter', () => {
  assert.equal(codec(Uint8Array.of(0, 0, 0, 1, 9, 16, 0, 0, 1, 103, 100, 0, 42)), 'avc1.64002a');
});

test('configure HEVC hvc1 from Annex B VPS and SPS', () => {
  const hevc = Uint8Array.of(
    0,
    0,
    0,
    1,
    0x40,
    0x01,
    0x0c,
    0x01,
    0,
    0,
    0,
    1,
    0x42,
    0x01,
    0x01,
    0x01,
    0x60,
    0x00,
    0x00,
    0x03,
    0x00,
    0xb0,
    0x00,
    0x00,
    0x03,
    0x00,
    0x00,
    0x03,
    0x00,
    0x5d,
    0xa0
  );
  assert.equal(codec(hevc), 'hvc1.1.6.L93.B0');
});

test('a refresh referencing the last decoded picture can skip a lost delta', () => {
  const { p, decoded, send } = receiver();
  send(1, [0, 1, 2], 0, true);
  send(4, [0, 1, 2], 10);
  p.receive(writeVideo({ epoch: 1, frame: 3, base: 1, k: 1, n: 1, index: 0, size: data.length }, data), 11);
  assert.deepEqual(decoded, [1, 3, 4]);
  assert.deepEqual(p.requests(100, 20).missing, []);
});

const frame = 1000 / 60;
// One picture per frame, each `delay(i)` ms on the way, on a 60 Hz screen that is `ahead` ms off.
// Returns what was shown at each refresh.
function run(delay, { seconds = 6, ahead = 5, refresh = frame, memory, misses, late } = {}) {
  const dropped = [],
    shown = [],
    pacer = new Pacer(p => dropped.push(p.i), memory);
  let i = 0;
  for (let t = ahead, n = 0; t < seconds * 1000; t += refresh, n++) {
    if (misses?.(n)) continue;
    for (; i * frame + delay(i) <= t; i++) pacer.add({ i, madeAt: i * frame }, i * frame + delay(i));
    shown.push(pacer.next(t + (late?.(n) ?? 0))?.i);
  }
  return { shown, dropped, repeats: shown.slice(4).filter(i => i == null).length };
}
const steps = list =>
  list
    .filter(i => i != null)
    .slice(1)
    .map((v, k, all) => (k ? v - all[k - 1] : 1));

test('uneven arrival becomes one picture per refresh', () => {
  const { shown, dropped, repeats } = run(i => 30 + ((i * 7919) % 13));
  assert.ok(steps(shown.slice(20)).every(s => s === 1));
  assert.ok(shown.slice(20).every(i => i != null));
  assert.ok(dropped.length <= 1 && repeats <= 2, dropped + ' ' + repeats);
});

test('a single late picture costs one refresh and no lag', () => {
  const { shown, dropped, repeats } = run(i => (i === 200 ? 70 : 30));
  assert.deepEqual([repeats, dropped.length], [2, 2]);
  assert.equal(shown[260] - shown[180], 80);
});

test('after a stall the delay goes back down slowly and without a jump', () => {
  const { shown } = run(i => 30 + (i >= 120 && i < 126 ? (126 - i) * frame : 0), { seconds: 40, memory: 12 });
  const wait = k => k - shown[k];
  assert.equal(wait(2300), wait(100));
  assert.ok(steps(shown.slice(200)).every(s => s <= 2));
});

test('the slow first picture and a single long stall leave no lag', () => {
  const slow = i => 30 + (i === 0 ? 130 : i >= 600 && i < 612 ? (612 - i) * frame : 0);
  const { shown } = run(slow, { seconds: 20 }),
    wait = k => k - shown[k];
  assert.ok(wait(90) <= 2 && wait(630) <= 3, wait(90) + ' ' + wait(630));
});

test('long stalls that keep coming back do not hold the picture back for more than 80 ms', () => {
  const { shown } = run(
    i => {
      const at = (i * frame) % 1000;
      return 30 + (at < 300 ? 300 - at : 0);
    },
    { seconds: 15 }
  );
  const waits = shown.slice(300).flatMap((i, k) => (i == null ? [] : [k + 300 - i]));
  assert.ok(waits.sort((a, b) => a - b)[waits.length >> 1] <= 8);
});

test('silences that keep coming back stay hidden once the queue covers them', () => {
  const stall = i => {
    const at = (i * frame) % 500;
    return 30 + (at < 60 ? 60 - at : 0);
  };
  const { shown } = run(stall);
  assert.ok(shown.slice(150).every(i => i != null));
});

test('a screen at 120 Hz shows each picture twice, a slightly faster one repeats rarely', () => {
  const twice = run(() => 30, { refresh: frame / 2, ahead: 8 }).shown.slice(20, 200);
  assert.equal(twice.filter(i => i != null).length, 90);
  const { shown } = run(() => 30, { refresh: 1000 / 60.5, seconds: 10 });
  assert.ok(shown.slice(5).filter(i => i == null).length <= 7);
});

test('a missed refresh does not make the queue longer', () => {
  const { shown } = run(() => 30, { misses: n => n > 60 && n < 200 && n % 9 === 0 });
  assert.ok(shown[180] - shown[50] >= 130 + Math.floor(130 / 9) - 1);
});

test('refreshes that run late leave no gap and no longer queue', () => {
  const { shown } = run(() => 30, { late: n => (n * 7919) % 7 });
  assert.ok(shown.slice(5).every(i => i != null));
  assert.ok(steps(shown.slice(5)).every(s => s === 1));
});

test('a lone key picture is shown at once and a held one does not hold back the others', () => {
  const pacer = new Pacer(() => {});
  pacer.add({ i: 0, flags: 1, madeAt: 0 }, 150);
  assert.equal(pacer.next(155).i, 0);
  for (let i = 1, t = 175; i < 600; i++, t += frame) {
    const flags = i % 20 ? 0 : 4;
    pacer.add({ flags, madeAt: i * frame }, i * frame + (flags ? 40 : 30));
    pacer.next(i * frame + 42);
  }
  assert.ok(pacer.delay < 32, pacer.delay);
});

// Runs the page's callbacks [when it runs, its timestamp] on a clock of its own.
function beats(t, calls, end) {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  let now = 0;
  const shown = [],
    beat = new Beat(
      at => shown.push({ at, alone: beat.alone > 0, now }),
      () => now
    );
  for (; now < end; now += 0.5) {
    if (Number.isInteger(now) && now) t.mock.timers.tick(1);
    while (calls.length && calls[0][0] <= now) beat.tick(calls.shift()[1]);
  }
  beat.stop();
  return shown;
}
const page = (n, late = () => 0) =>
  Array.from({ length: n }, (_, i) => [100 + i * frame + late(i), 100 + i * frame + late(i)]);

test('steady refreshes pass through', t => {
  const shown = beats(t, page(100), 100 + 99.5 * frame);
  assert.equal(shown.length, 100);
  assert.ok(shown.every((s, i) => !s.alone && Math.abs(s.at - 100 - i * frame) < 1));
});

test('a refresh the page misses is shown all the same', t => {
  const shown = beats(
    t,
    page(100).filter((_, i) => i % 30 !== 20),
    100 + 99.5 * frame
  );
  assert.equal(shown.length, 100);
  assert.deepEqual(
    shown.flatMap((s, i) => (s.alone ? [i] : [])),
    [20, 50, 80]
  );
  assert.ok(shown.every((s, i) => Math.abs(s.at - 100 - i * frame) < 1 && s.now - s.at < 8));
});

test('one that comes late is not shown twice', t => {
  const shown = beats(
    t,
    page(100, i => (i % 30 === 20 ? 11 : 0)),
    100 + 99.5 * frame
  );
  assert.equal(shown.length, 100);
  assert.ok(shown.every((s, i) => Math.abs(s.at - 100 - i * frame) < 2));
});

test('it follows the page to another phase and stops with it', t => {
  const shown = beats(
    t,
    page(200, i => (i > 50 ? 6 : 0)),
    100 + 199.5 * frame + 1000
  );
  assert.ok(Math.abs(shown.findLast(s => !s.alone).at - 106 - 199 * frame) < 1);
  assert.ok(shown.filter(s => s.alone).length >= 30 && shown.length <= 232);
});

const none = { left: 0, right: 0, top: 0, bottom: 0 };
const pages = {
  'Duo, Safari': { ...none, width: 382, height: 580, blurred: 70 },
  'Duo, home screen': { ...none, width: 466, height: 678, right: 84, bottom: 34 },
  'open Duo, Safari': { ...none, width: 951, height: 585, bottom: 34 },
  'open Duo, home screen': { ...none, width: 951, height: 669, right: 84, bottom: 34 },
  'open Duo upright, Safari': { ...none, width: 669, height: 867, bottom: 34 },
  'iPhone, Safari': { ...none, width: 402, height: 714 },
  'iPhone, home screen': { ...none, width: 402, height: 874, top: 62, bottom: 34 },
  'iPhone on its side': { ...none, width: 750, height: 402, left: 62, right: 62, bottom: 21 },
  computer: { ...none, width: 1440, height: 900 },
};
const shapes = { iPhone: 402 / 874, Duo: 466 / 678, 'open Duo': 951 / 669, 'iPhone on its side': 874 / 402 };

test('nothing leaves the page and the controls cover the simulator only when they must', () => {
  for (const [name, page] of Object.entries(pages))
    for (const [shape, ratio] of Object.entries(shapes)) {
      const buttons = 5,
        l = layout(page, ratio, buttons),
        what = name + ' with ' + shape;
      const long = buttons * 60 - 12,
        [w, h] = l.mode === 'below' ? [long, button] : [button, long];
      const inside = (x, y, width, height) =>
        x >= -0.01 && y >= -0.01 && x + width <= page.width + 0.01 && y + height <= page.height + 0.01;
      assert.ok(inside(l.x, l.y, l.width, l.height), what + ': simulator ' + JSON.stringify(l));
      assert.ok(inside(l.strip.x, l.strip.y, w, h), what + ': controls ' + JSON.stringify(l));
      assert.ok(Math.min(l.y, l.strip.y) >= (page.blurred ?? 0), what + ': blurred ' + JSON.stringify(l));
      const apart = l.strip.x >= l.x + l.width || l.strip.y >= l.y + l.height;
      assert.equal(apart, l.mode !== 'over', what + ' ' + JSON.stringify(l));
    }
});

test('only Safari on a folded iPhone Duo blurs the top of the page', () => {
  assert.equal(blurred('iPhone', 382, 580, 466), 70);
  for (const [name, ...page] of [
    ['Duo, home screen', 'iPhone', 466, 678, 466],
    ['open Duo', 'iPhone', 951, 537, 951],
    ['iPhone', 'iPhone', 402, 714, 402],
    ['iPhone on its side', 'iPhone', 750, 402, 874],
    ['computer with a sidebar', 'Macintosh', 700, 900, 1000],
  ])
    assert.equal(blurred(...page), 0, name);
});

test('an iPhone is as tall as the page, and the same model fills it', () => {
  const { iPhone, Duo } = shapes;
  assert.equal(layout(pages['Duo, Safari'], iPhone, 3).height, 510);
  assert.equal(layout(pages['Duo, home screen'], iPhone, 3).height, 678);
  assert.equal(layout(pages['iPhone, Safari'], iPhone, 3).height, 714);
  const same = layout(pages['Duo, home screen'], Duo, 5);
  assert.deepEqual([same.mode, Math.round(same.width), same.height], ['over', 466, 678]);
  assert.equal(layout(pages['iPhone, home screen'], iPhone, 3).mode, 'over');
});

test('the picture has as many pixels as the screen shows, up to a limit', () => {
  assert.deepEqual([580, 580 * 2, 580 * 3, 678 * 3, 874 * 3].map(pixels), [1392, 1392, 1740, 2034, 2034]);
  assert.deepEqual([1794.4, 1792.8].map(n => pixels(n, 1740)), [1740, 1740]);
  assert.equal(pixels(1830, 1740), 2034);
});

function finger(android = false) {
  const sent = [],
    screen = {
      getBoundingClientRect: () => ({
        x: 50,
        y: 0,
        left: 50,
        right: 150,
        top: 0,
        bottom: 200,
        width: 100,
        height: 200,
      }),
    };
  const area = { setPointerCapture() {}, addEventListener() {} };
  globalThis.addEventListener ??= () => {};
  let homes = 0;
  pointers(
    area,
    screen,
    () => true,
    points => sent.push(...points),
    () => homes++,
    () => android
  );
  const event = (type, x, y, more) =>
    area['on' + type]({
      type,
      pointerId: 1,
      button: 0,
      isPrimary: true,
      clientX: x,
      clientY: y,
      timeStamp: performance.now(),
      preventDefault() {},
      ...more,
    });
  return { sent, event, homes: () => homes };
}

test('two fingers pinch, and the first one goes on alone', () => {
  const { sent, event } = finger();
  const second = (type, x, y) => event(type, x, y, { pointerId: 2, isPrimary: false, pointerType: 'touch' });
  const places = () => sent.splice(0).map(s => [s.phase, s.x, s.y, s.other?.x, s.other?.y]);
  event('pointerdown', 100, 100);
  second('pointerdown', 100, 150);
  second('pointermove', 100, 180);
  event('pointermove', 100, 50);
  const [a, b, c, d] = places();
  assert.deepEqual([a[0], a[3], b[0], c[0], d[0]], [begin, undefined, move, move, move]);
  assert.ok(b[2] === a[2] && c[2] === a[2] && d[2] < a[2] && c[4] > b[4] && d[4] === c[4]);
  second('pointerup', 100, 180);
  event('pointermove', 100, 75);
  second('pointermove', 100, 185);
  event('pointerup', 100, 75);
  assert.deepEqual(
    places().map(p => [p[0], p[3]]),
    [
      [move, undefined],
      [move, undefined],
      [end, undefined],
    ]
  );
  event('pointerdown', 100, 100, { altKey: true });
  event('pointermove', 100, 50);
  const [, e, f] = places();
  assert.ok(e[4] === 1 - e[2] && f[4] === 1 - f[2] && f[4] > e[4]);
  event('pointerup', 100, 50);
  assert.notEqual(places()[0][3], undefined);
});

test('a swipe from beside the simulator starts just inside and never goes back', () => {
  const { sent, event } = finger();
  event('pointerdown', 35, 100);
  for (const x of [45, 51, 53, 80]) event('pointermove', x, 100);
  event('pointermove', 50, 100);
  event('pointerup', 50, 100);
  assert.deepEqual(
    sent.map(p => [p.phase, Math.round(p.x * 1000)]),
    [
      [0, 22],
      [1, 22],
      [1, 22],
      [1, 30],
      [1, 300],
      [1, 0],
      [2, 0],
    ]
  );
});

test('a touch far from the simulator does nothing', () => {
  const { sent, event } = finger();
  event('pointerdown', 5, 100);
  event('pointerup', 5, 100);
  assert.equal(sent.length, 0);
});

test('a swipe up from the bottom edge goes home, a tap there does not', () => {
  const { sent, event, homes } = finger();
  event('pointerdown', 100, 199);
  event('pointerup', 100, 198);
  assert.equal(homes(), 0);
  event('pointerdown', 100, 199);
  event('pointermove', 100, 150);
  event('pointerup', 100, 100);
  assert.equal(homes(), 1);
  assert.equal(sent.length, 0);
});

test('Android gets touches up to its edges, for its own gestures', () => {
  const { sent, event, homes } = finger(true);
  event('pointerdown', 50, 199);
  event('pointerup', 50, 20);
  assert.equal(homes(), 0);
  assert.deepEqual([sent.length, sent[0].x, sent[0].y], [2, 0, 0.995]);
});
