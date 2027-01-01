import { pointers } from './touch.js';
import { Pacer } from './pace.js';
import { layout, blurred, pixels } from './layout.js';

const $ = id => document.getElementById(id);
const canvas = $('canvas'),
  video = $('video'),
  strip = $('strip'),
  notice = $('notice'),
  wait = $('wait');
const context = canvas.getContext('2d', { alpha: false });
const query = new URLSearchParams(location.search);
const machine = query.get('on') ?? '',
  name = query.get('name') ?? '';
document.title = name;
document.querySelector('[name=apple-mobile-web-app-title]').content = name;
wait.querySelector('h1').textContent = name;

// `pacer` is unset while the worker shows the pictures itself, in the video.
let worker, pacer, touch, request, size, asked, since, slow, android, starting, live;
const release = pointers(
  document.querySelector('main'),
  $('screen'),
  () => touch && size,
  points => worker.postMessage({ points }),
  () => control({ pose: 'home' }),
  () => android
);
const control = message => worker?.postMessage({ control: message });

function say(text, retry) {
  notice.hidden = !text;
  notice.disabled = !retry;
  notice.textContent = text + (retry ? ' Tap to try again.' : '');
  $('shot').disabled = !!text;
  wait.querySelector('p').textContent = text;
  wait.querySelector('button').hidden = !retry;
  wait.toggleAttribute('data-still', !!retry);
}

function put(element, styles) {
  for (const [key, value] of Object.entries(styles))
    element.style[key] = typeof value === 'number' ? value + 'px' : value;
}
function place() {
  const style = getComputedStyle(document.body),
    inset = side => parseFloat(style['padding-' + side]) || 0;
  const width = innerWidth,
    height = innerHeight,
    ratio = size ? size.width / size.height : 402 / 874;
  const at = layout(
    {
      width,
      height,
      left: inset('left'),
      right: inset('right'),
      top: inset('top'),
      bottom: inset('bottom'),
      blurred: blurred(navigator.userAgent, width, height, outerWidth),
    },
    ratio,
    strip.querySelectorAll(':scope > :not([hidden])').length
  );
  document.body.dataset.mode = live ? at.mode : 'wait';
  // A picture as large as the page has the phone's own corners.
  const whole = at.width >= width - 1 && at.height >= height - 1;
  const round = android ? 0.07 : ratio > 0.6 && ratio < 1.6 ? 0.1 : 0.137; // Android's clock is closer to the corner
  const corner = whole ? 0 : at.width * round * Math.min(1, 1 / ratio);
  put($('screen'), {
    width: at.width,
    height: at.height,
    transform: `translate(${at.x}px,${at.y}px)`,
    borderRadius: corner,
  });
  put(notice, { left: at.x + at.width / 2, top: at.y + at.height / 2 });
  if (live) put(strip, { transform: `translate(${at.strip.x}px,${at.strip.y}px)` });
  put($('grip'), { top: at.strip.y + strip.offsetHeight / 2 - 44 });
  const sharp = pixels(Math.max(at.width, at.height) * devicePixelRatio, asked);
  if (size && sharp !== asked) control({ size: (asked = sharp) });
}

function shown({ width, height }) {
  // Turned or folded: what the finger lies on is somewhere else now.
  if (size && Math.abs((width * size.height) / height / size.width - 1) > 0.01) release();
  size = { width, height };
  since ??= performance.now();
  clearTimeout(slow);
  if (!live) for (const meta of document.querySelectorAll('[name=theme-color]')) meta.content = '#000000';
  live = true; // also when the connection is lost later
  place();
  say('');
}

function paint(now) {
  request = requestAnimationFrame(paint);
  // `now` is when the screen refreshes, even if this runs a little later.
  if (!pacer) return worker.postMessage({ refresh: now });
  const frame = pacer.next(now)?.frame;
  if (!frame) return;
  const { displayWidth: width, displayHeight: height } = frame;
  if (width !== size?.width || height !== size.height) {
    canvas.width = width;
    canvas.height = height;
    shown({ width, height });
  }
  context.drawImage(frame, 0, 0);
  frame.close();
}

function show(track) {
  video.hidden = !track;
  canvas.hidden = !!track;
  video.srcObject = track ? new MediaStream([track]) : null;
  pacer = track ? undefined : new Pacer(p => p.frame.close());
  // Safari can refuse to play in Low Power Mode. Then draw here.
  if (track)
    video.play().catch(() => {
      if (!worker || !video.srcObject) return;
      worker.postMessage({ draw: true });
      show();
    });
}

function stop(why) {
  if (!worker) return;
  release();
  worker.postMessage({ stop: true });
  worker.onmessage = e => e.data.frame?.close();
  worker = undefined;
  cancelAnimationFrame(request);
  clearTimeout(slow);
  video.srcObject = null;
  pacer?.reset();
  // A phone changes networks now and then. Only what fails at once needs a person.
  const again = why === '' && performance.now() - since > 5000;
  size = asked = since = starting = undefined;
  if (again && !document.hidden) start();
  else say(why || 'The connection was lost.', true);
}

function start() {
  if (worker || document.hidden) return;
  say('Connecting…');
  slow = setTimeout(say, 4000, `${machine} gets ready. The first time takes a little longer.`);
  touch = false;
  worker = new Worker('./net.js', { type: 'module' });
  worker.onmessage = ({ data }) => {
    if (data.frame) pacer?.add(data, performance.now());
    else if (data.track) show(data.track);
    else if (data.width) shown(data);
    else if (data.stopped != null) stop(data.stopped);
    else if (data.starting) {
      if (starting) return;
      starting = true;
      clearTimeout(slow);
      say(`Starting on ${machine}…`);
      slow = setTimeout(say, 45_000, `Still starting on ${machine}. The first one of a kind takes a few minutes.`);
    } else if (data.link) {
      clearTimeout(slow);
      say('Opening…');
      location.replace(data.link);
    }
    else if (data.touch != null) {
      touch = data.touch;
      if (!touch) release();
    } else if (data.folds != null) {
      strip.querySelector('[data-pose=fold]').hidden = !data.folds;
      strip.querySelector('[data-pose=back]').hidden = !(android = data.back);
      place();
    }
  };
  worker.onerror = () => stop('The page did not load.');
  show();
  worker.postMessage({ origin: performance.timeOrigin, machine, name });
  request = requestAnimationFrame(paint);
}

// Over the simulator, the controls leave by themselves.
let leaving;
function open(on) {
  clearTimeout(leaving);
  document.body.toggleAttribute('data-open', on);
  $('grip').ariaExpanded = on;
  // Not while someone goes through them with the keyboard.
  if (on) leaving = setTimeout(() => open(!!strip.querySelector(':focus-visible')), 4000);
}
$('grip').onclick = e => {
  open(true);
  if (!e.detail) strip.querySelector('a').focus();
};
strip.addEventListener('keydown', e => {
  if (e.key !== 'Escape' || document.body.dataset.mode !== 'over') return;
  open(false);
  $('grip').focus();
});
document.querySelector('main').addEventListener('pointerdown', () => open(false), true);
strip.addEventListener('click', ({ target }) => {
  let { pose } = target.closest('button')?.dataset ?? {};
  if (!pose) return;
  // The open screen of an iPhone Duo is a little squarer than the closed one.
  if (pose === 'fold')
    pose = size && Math.max(size.width, size.height) / Math.min(size.width, size.height) < 1.44 ? 'closed' : 'open';
  release();
  control({ pose });
  open(true);
});
$('shot').onclick = async () => {
  const picture = Object.assign(document.createElement('canvas'), size);
  picture.getContext('2d').drawImage(video.hidden ? canvas : video, 0, 0, size.width, size.height);
  const blob = await new Promise(done => picture.toBlob(done));
  const file = new File([blob], name + '.png', { type: blob.type });
  if (navigator.canShare?.({ files: [file] }) && matchMedia('(pointer: coarse)').matches)
    return navigator.share({ files: [file] }).catch(() => {});
  const link = Object.assign(document.createElement('a'), { href: URL.createObjectURL(file), download: file.name });
  link.click();
  setTimeout(() => URL.revokeObjectURL(link.href), 10_000);
};
notice.onclick = wait.querySelector('button').onclick = start;
addEventListener('resize', place);
document.addEventListener('visibilitychange', () => (document.hidden ? stop('Paused.') : start()));
addEventListener('pagehide', () => stop('Paused.'));
addEventListener('pageshow', start);
place();
start();
