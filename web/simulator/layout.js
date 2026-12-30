// Where the simulator and its controls go. The simulator gets the most room it can have,
// and the controls the strip that its shape leaves free.
export const button = 48;
const gap = 12,
  strip = button + gap,
  least = button + 6;

// Two things side by side in `free` more than the first one needs: how far the first is from the start,
// and the space between them.
function share(free) {
  const space = Math.min(gap, (free - button) / 3);
  return [Math.min(free / 2, free - button - 2 * space), space];
}

// How long the picture's long side has to be for a screen with `n` pixels there.
// More than 2,034 costs the Mac another 1.5 ms and is hard to see. The picture's shape changes a hair with its size,
// which must not change the size again: `now` stays a little longer.
export const pixels = (n, now) => [1392, 1740].find(size => size >= n * (size === now ? 0.96 : 0.97)) ?? 2034;

// Safari on a folded iPhone Duo blurs the top of the page and reports no inset for it.
// Its clock is beside the page then, which makes the page narrower than the window. An iPhone on its side
// has that too, but its page is wide.
const blur = 70;
export const blurred = (agent, width, height, window) =>
  /iPhone/.test(agent) && height > width && window - width >= least ? blur : 0;

// `page` has width, height and what the phone keeps for its clock and bars on each side.
// Nothing may lie under the first `blurred` pixels, also when the simulator could fill the page.
export function layout(page, ratio, buttons) {
  const { width: W, height: H, left, right, bottom, blurred = 0 } = page;
  const top = Math.max(page.top, blurred);
  const long = buttons * strip - gap;
  let height = Math.min(H, W / ratio),
    width = height * ratio;
  // It has about the shape of the page, as on the same model of phone.
  if (!blurred && W - width < least && H - height < least)
    return {
      mode: 'over',
      width,
      height,
      x: (W - width) / 2,
      y: (H - height) / 2,
      strip: { x: W - button - gap, y: Math.min(H - bottom - gap - long, H * 0.62 - long / 2) },
    };
  const margin = W >= 1000 && !right ? 16 : 0;
  const wide = W - left - right,
    tall = H - top - 2 * margin;
  height = Math.min(tall, wide / ratio);
  width = height * ratio;
  const beside = wide - width,
    below = H - top - Math.max(bottom, gap) - height;
  const y = top + margin + (tall - height) / 2,
    low = H - Math.max(bottom, gap) - long;
  // An iPhone Duo keeps a column for its clock. Apps put their buttons under it.
  if (right - left >= least)
    return {
      mode: 'side',
      width,
      height,
      x: left + beside / 2,
      y,
      strip: { x: W - right / 2 - button / 2 - 6, y: low },
    };
  if (beside >= least) {
    const [start, space] = share(beside),
      x = left + start;
    return {
      mode: 'side',
      width,
      height,
      x,
      y,
      strip: { x: x + width + space, y: Math.min(low, y + height - gap - long) },
    };
  }
  if (below >= least) {
    const [start, space] = share(below);
    return {
      mode: 'below',
      width,
      height,
      x: left + beside / 2,
      y: top + start,
      strip: { x: (W - long) / 2, y: top + start + height + space },
    };
  }
  return {
    mode: 'over',
    width,
    height,
    x: left + beside / 2,
    y,
    strip: { x: W - button - gap, y: Math.min(low, H * 0.62 - long / 2) },
  };
}
