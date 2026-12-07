/**
 * The overview's recent-blobs grid moves like a conveyor: the blobs a beat brings (a block's, all settled at one
 * moment) come in one at a time, STEP_MS apart, in one slide that eases at each place, rather than in one jump of
 * several places. A lone blob slides in SLIDE_MS as it always did. The first place moves the moment the beat is drawn,
 * so nothing comes later than before; a beat of many shortens its steps so the whole slide stays within MAX_MS, and
 * the grid keeps up with the chain: that is well inside a block through app v11 (about 2.6 s). From v12 a block comes
 * every 0.8 s, and a slide of six blobs or more (0.9 to 1 s) would outlast it: a block that comes while the last one
 * still slides goes on as it settles, so with that many blobs in every block the grid fell 0.1 to 0.2 s further
 * behind at each one, until four blocks waited and came in one move. The grid therefore gives slide() the longest a
 * slide may take at the chain's pace (lib/blockpace.ts, paced(MAX_MS, a block's ms): MAX_MS at 2.6 s, 600 ms at
 * 0.8 s), and a beat of many shortens its steps to that. Nothing is read for it: the grid's one read per block brings
 * the beat, and the slide is the tapes' transform alone.
 */

/** a lone blob's slide */
export const SLIDE_MS = 420;
/** one place of a beat of several */
export const STEP_MS = 150;
/** the longest slide, however many places */
export const MAX_MS = 1000;
/** each step's ease, the lone slide's own: quick off, settling into its place */
const EASE = "cubic-bezier(.2, .8, .2, 1)";

export type Slide = { steps: number; stepMs: number; ms: number };

/**
 * the slide of a beat of n blobs on a grid cols wide: a row's tape moves at most cols places. max is the longest a
 * slide of several may take, MAX_MS or less where blocks come faster than it; a lone blob's is SLIDE_MS at any pace
 */
export function slide(n: number, cols: number, max: number = MAX_MS): Slide {
  const steps = Math.max(1, Math.min(n, cols));
  if (steps === 1) return { steps, stepMs: SLIDE_MS, ms: SLIDE_MS };
  const within = max > 0 ? Math.min(max, MAX_MS) : MAX_MS;
  const stepMs = Math.max(1, Math.min(STEP_MS, Math.floor(within / steps)));
  return { steps, stepMs, ms: steps * stepMs };
}

/** a row's tape over the slide, from `steps` places back to its place: one keyframe a place, each eased */
export function frames(s: Slide, pitch: number): Keyframe[] {
  return Array.from({ length: s.steps + 1 }, (_, k) => ({
    transform: `translateX(${-(s.steps - k) * pitch}px)`,
    offset: k / s.steps,
    easing: EASE,
  }));
}

/**
 * when the place i of the grid (0 the newest) comes into view after the slide starts, in ms: the oldest of the beat
 * first, the newest last; a place past the slide's reach is in view from the start
 */
export function enters(i: number, s: Slide): number {
  return i < s.steps ? (s.steps - 1 - i) * s.stepMs : 0;
}
