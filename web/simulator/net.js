// The worker: it talks to the Mac, decodes the pictures and, in Safari, shows them too.
import { VIDEO, STATE, PAD, KEY, readState, writeFeedback } from './wire.js';
import { Pictures, after, codec } from './pictures.js';
import { Input } from './input.js';
import { Pacer, Beat } from './pace.js';

const input = new Input(send),
  pictures = new Pictures(decode, reset);
const now = () => performance.now() + origin; // the page's clock
let origin, link, control, lastSend, lastFeedback, deadline, timer, stopped, goodbye;
let decoder, decoded, capture, touch;
let timestamp = 0,
  made = 0;
let pacer, writer, shown; // unset if the page draws
const waiting = new Map(); // what is in the decoder
const trips = [];

const sentence = s => s && s[0].toUpperCase() + s.slice(1) + (s.endsWith('.') ? '' : '.');

// A pass comes from a command, as everything the page does.
async function ask(machine, name) {
  const response = await fetch('/api/run', {
    method: 'POST',
    headers: { 'X-Lynk': '1', 'Content-Type': 'application/json' },
    body: JSON.stringify({ machine, argv: ['simulator', 'pass', name, '--json'] }),
  });
  const text = await response.text();
  if (!response.ok) throw Error(sentence(text.trim().replace(/^it /, machine + ' ')));
  const answer = text
    .split('\n')
    .map(line => (line && JSON.parse(line).out) || '')
    .join('');
  const { pass, error, code } = answer ? JSON.parse(answer) : { error: machine + ' does not answer.' };
  if (!pass) throw Object.assign(Error(sentence(error)), { code });
  return pass;
}

// A new simulator takes a while until it can be used.
async function ready(machine, name) {
  for (let starting; !stopped; starting = true)
    try {
      const pass = await ask(machine, name);
      if (!pass.starting) return pass;
      postMessage({ starting: true });
      await new Promise(done => setTimeout(done, 1000));
    } catch (error) {
      throw starting && error.code === 'server_missing' ? Error('It did not start.') : error;
    }
}

async function connect({ url, hash, token }) {
  const value = Uint8Array.from(atob(hash), c => c.charCodeAt(0));
  link = new WebTransport(url, { serverCertificateHashes: [{ algorithm: 'sha-256', value }] });
  link.closed.then(lost, lost);
  await link.ready;
  const { datagrams } = link;
  datagrams.incomingHighWaterMark = 512;
  const stream = await link.createBidirectionalStream();
  // The standard replaced `writable` with a method.
  const packets = (datagrams.createWritable?.() ?? datagrams.writable).getWriter();
  const lines = stream.writable.getWriter(),
    encoder = new TextEncoder();
  link.send = bytes => packets.write(bytes).catch(lost);
  control = line => lines.write(encoder.encode(line + '\n')).catch(lost);
  read(datagrams.readable, packet);
  let last = '';
  read(stream.readable.pipeThrough(new TextDecoderStream()), text => {
    last += text;
    if (last.endsWith('\n')) stop(JSON.parse(last).bye);
  });
  await control(token);
}

async function read(source, use) {
  try {
    for (const reader = source.getReader(); ;) {
      const { done, value } = await reader.read();
      if (done) return lost();
      use(value);
    }
  } catch {
    lost();
  }
}

function send(bytes) {
  if (!link || stopped) return;
  lastSend = now();
  link.send(bytes);
}

function reset() {
  if (decoder && decoder.state !== 'closed') decoder.close();
  decoder = decoded = undefined;
  waiting.clear();
}

// Safari shows a frame written here a whole refresh sooner than one drawn to a canvas, and the page's thread
// is not involved.
function direct() {
  const generator = new VideoTrackGenerator();
  writer = generator.writable.getWriter();
  pacer = new Pacer(p => p.frame.close());
  postMessage({ track: generator.track }, [generator.track]);
}

const beat = new Beat(at => {
  const frame = pacer?.next(at)?.frame;
  if (!frame) return;
  const { displayWidth: width, displayHeight: height } = frame;
  if (width !== shown?.width || height !== shown.height) postMessage((shown = { width, height }));
  writer.write(frame).catch(() => {});
}, now);

// `why` is what the page shows. Without one the connection was lost.
function stop(why) {
  if (stopped) return;
  stopped = true;
  clearTimeout(timer);
  beat.stop();
  reset();
  pacer?.reset();
  writer?.close().catch(() => {});
  link?.close();
  postMessage({ stopped: why ?? '' });
  self.close();
}
const lost = () => {
  // The last word of the Mac may come right after this.
  goodbye ??= setTimeout(stop, 50);
};

function packet(bytes) {
  const at = now();
  if (bytes[0] === VIDEO) {
    if (pictures.receive(bytes, at)) schedule(at);
  } else if (bytes[0] === STATE) {
    const state = readState(bytes);
    if (!state) return;
    if (state.echo) {
      const rtt = ((Math.round(at * 1000) - state.echo) | 0) - state.held;
      if (rtt >= 0 && rtt < 5e6) trips.push({ at, ms: rtt / 1000 });
      while (trips[0]?.at < at - 5000) trips.shift();
    }
    input.confirm(state.received);
    if (state.ready) {
      pictures.expect(state.epoch, state.frame, at);
      schedule(at);
    }
    if (state.ready !== touch) postMessage({ touch: (touch = state.ready) });
  }
}

function schedule(at = now()) {
  if (stopped) return;
  const { key, missing, next } = pictures.requests(at, trips.length ? Math.min(...trips.map(t => t.ms)) : 50);
  if (key || missing.length || at - lastFeedback >= 50) {
    lastFeedback = at;
    const { epoch, complete } = pictures;
    send(
      writeFeedback({ epoch, complete, decoded, time: Math.round(at * 1000), key, missing, ...pictures.network(at) })
    );
  } else if (at - lastSend >= 20) send(Uint8Array.of(PAD)); // keeps the phone's Wi-Fi awake
  const due = Math.min(lastSend + 20, lastFeedback + 50, next);
  if (timer && deadline <= due) return;
  clearTimeout(timer);
  deadline = due;
  timer = setTimeout(
    () => {
      timer = null;
      schedule();
    },
    Math.max(0, Math.ceil(due - now()))
  );
}

function decode(h, data) {
  // It hangs or cannot keep up. Start over with a new one, and a picture that needs no earlier one.
  if (waiting.size > 40) return pictures.start(h.epoch);
  if (!decoder) {
    decoder = new VideoDecoder({ output, error: () => stop('This browser could not show the pictures.') });
    decoder.configure({ codec: codec(data), optimizeForLatency: true });
  }
  waiting.set(++timestamp, h);
  const type = h.flags & KEY ? 'key' : 'delta';
  decoder.decode(new EncodedVideoChunk({ type, timestamp, data, transfer: [data.buffer] }));
}

function output(frame) {
  const h = waiting.get(frame.timestamp);
  waiting.delete(frame.timestamp);
  if (!h || (decoded != null && !after(h.frame, decoded))) return frame.close();
  decoded = h.frame;
  // The Mac's clock without its wraps.
  made += ((h.capture - (capture ?? h.capture)) | 0) / 1000;
  capture = h.capture;
  const picture = { frame, flags: h.flags, madeAt: made };
  if (pacer) pacer.add(picture, now());
  else postMessage(picture, [frame]);
}

onmessage = async ({ data }) => {
  if (data.origin != null) {
    origin = performance.timeOrigin - data.origin;
    try {
      if (!globalThis.WebTransport || !globalThis.VideoDecoder)
        throw Error('This browser is too old. It needs Safari 26.4, Chrome or Edge.');
      if (globalThis.VideoTrackGenerator) direct();
      const pass = await ready(data.machine, data.name);
      if (stopped) return;
      if (pass.link) return postMessage({ link: pass.link });
      postMessage({ folds: !!pass.folds, back: !!pass.back });
      lastSend = lastFeedback = -Infinity;
      await connect(pass);
      const hevc = { codec: 'hvc1.1.6.L93.B0', optimizeForLatency: true };
      if ((await VideoDecoder.isConfigSupported(hevc).catch(() => ({}))).supported) control('{"codec":"hevc"}');
      schedule();
    } catch (error) {
      stop(link ? data.machine + ' cannot be reached from here.' : error.message);
    }
  } else if (data.refresh) beat.tick(data.refresh);
  else if (data.points) input.add(data.points);
  else if (data.control) control?.(JSON.stringify(data.control));
  else if (data.draw) {
    // The page could not play the video, so it draws.
    beat.stop();
    pacer?.reset();
    writer?.close().catch(() => {});
    pacer = writer = undefined;
    control?.('{"key":true}'); // the last picture went to the video
  } else if (data.stop) stop();
};
