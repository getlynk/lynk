// The packets between this page and the Mac. All numbers are big-endian, times are microseconds that wrap.
export const VIDEO = 1,
  INPUT = 2,
  STATE = 3,
  FEEDBACK = 4,
  PAD = 5;
export const KEY = 1,
  PARITY = 2,
  HELD = 4;
export const header = 27,
  begin = 0,
  move = 1,
  end = 2;

// A picture is cut into k chunks, and a few more are worked out from them: any k of all n are enough.
// Reed-Solomon in GF(256) with polynomial 0x11d and the Cauchy matrix of klauspost/reedsolomon.
const exp = new Uint8Array(512),
  log = new Uint8Array(256);
for (let i = 0, x = 1; i < 255; i++) {
  exp[i] = exp[i + 255] = x;
  log[x] = i;
  x = (x << 1) ^ (x & 128 ? 0x11d : 0);
}
const multiply = (a, b) => (a && b ? exp[log[a] + log[b]] : 0);
const inverse = a => exp[255 - log[a]];
export const row = (r, k) => Uint8Array.from({ length: k }, (_, c) => (r < k ? Number(r === c) : inverse(r ^ c)));

export function addScaled(out, input, factor) {
  if (!factor) return;
  const shift = log[factor];
  for (let i = 0; i < out.length; i++) if (input[i]) out[i] ^= exp[log[input[i]] + shift];
}

// Of the n chunks some are missing. Returns the first k, or undefined if there are too few.
export function recover(chunks, k) {
  const missing = [];
  for (let i = 0; i < k; i++) if (!chunks[i]) missing.push(i);
  if (!missing.length) return chunks.slice(0, k);
  const spare = [];
  for (let i = k; i < chunks.length && spare.length < missing.length; i++) if (chunks[i]) spare.push(i);
  if (spare.length < missing.length) return;
  // Move the known chunks across, then solve the small system that is left.
  const right = spare.map(r => {
    const out = chunks[r].slice(),
      factors = row(r, k);
    for (let c = 0; c < k; c++) if (chunks[c]) addScaled(out, chunks[c], factors[c]);
    return out;
  });
  const left = spare.map(r => {
    const factors = row(r, k);
    return Uint8Array.from(missing, c => factors[c]);
  });
  for (let i = 0; i < missing.length; i++) {
    const pivot = left.findIndex((r, j) => j >= i && r[i]);
    [left[i], left[pivot]] = [left[pivot], left[i]];
    [right[i], right[pivot]] = [right[pivot], right[i]];
    const scale = inverse(left[i][i]);
    left[i] = left[i].map(v => multiply(v, scale));
    right[i] = right[i].map(v => multiply(v, scale));
    for (let j = 0; j < missing.length; j++) {
      const factor = left[j][i];
      if (j === i || !factor) continue;
      addScaled(left[j], left[i], factor);
      addScaled(right[j], right[i], factor);
    }
  }
  const out = chunks.slice(0, k);
  missing.forEach((c, i) => (out[c] = right[i]));
  return out;
}

const view = bytes => new DataView(bytes.buffer, bytes.byteOffset, bytes.length);

export function readVideo(bytes) {
  if (bytes.length < header || bytes[0] !== VIDEO) return;
  const v = view(bytes);
  const h = {
    flags: bytes[1],
    epoch: v.getUint16(2),
    frame: v.getUint32(4),
    base: v.getUint32(8), // the earlier picture that this one builds on
    capture: v.getUint32(12),
    size: v.getUint32(20),
    index: bytes[24],
    k: bytes[25],
    n: bytes[26],
    payload: bytes.subarray(header),
  };
  if (!h.k || h.k > h.n || h.index >= h.n || !h.size || h.size > 2 ** 21) return;
  if (h.payload.length === Math.ceil(h.size / h.k)) return h;
}

// Samples come oldest first with consecutive numbers up to `seq`. Their t is in ms, x and y from 0 to 1. `other`
// is where the second finger is, while it is down.
export function writeInput(gesture, seq, samples) {
  const out = new Uint8Array(12 + 11 * samples.length),
    v = view(out),
    newest = samples.at(-1);
  out[0] = INPUT;
  out[1] = samples.length;
  v.setUint16(2, gesture);
  v.setUint32(4, seq);
  v.setUint32(8, Math.round(newest.t * 1000) >>> 0);
  samples.forEach((s, i) => {
    const at = 12 + 11 * i;
    v.setUint16(at, Math.min(65535, Math.round((newest.t - s.t) * 10)));
    v.setUint16(at + 2, Math.round(s.x * 65535));
    v.setUint16(at + 4, Math.round(s.y * 65535));
    out[at + 6] = s.phase | (s.other ? 4 : 0);
    v.setUint16(at + 7, Math.round((s.other?.x ?? 0) * 65535));
    v.setUint16(at + 9, Math.round((s.other?.y ?? 0) * 65535));
  });
  return out;
}

// The Mac says which touches it has and which picture is its newest, and sends back the newest time of this page
// with how long it `held` it.
export function readState(bytes) {
  if (bytes.length !== 20 || bytes[0] !== STATE) return;
  const v = view(bytes);
  return {
    ready: !!(bytes[1] & 1),
    epoch: v.getUint16(2),
    received: v.getUint32(4),
    frame: v.getUint32(8),
    echo: v.getUint32(12),
    held: v.getUint32(16),
  };
}

// `missing` has up to 16 pictures and how many more chunks each needs.
export function writeFeedback(f) {
  const out = new Uint8Array(20 + 5 * f.missing.length),
    v = view(out);
  out[0] = FEEDBACK;
  out[1] = f.key ? KEY : 0;
  v.setUint16(2, f.epoch);
  v.setUint32(4, f.complete);
  v.setUint32(8, f.decoded);
  v.setUint32(12, f.time);
  v.setInt16(16, Math.max(-32768, Math.min(32767, f.trend)));
  out[18] = f.loss;
  out[19] = f.missing.length;
  f.missing.forEach((m, i) => {
    v.setUint32(20 + 5 * i, m.frame);
    out[24 + 5 * i] = m.need;
  });
  return out;
}
