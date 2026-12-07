/**
 * How fast the chain's blocks come, as a page sees them, and how long a thing a page shows once a block may last at
 * that pace. Through app v11 a block comes about every 2.6 s; from v12 one comes every 0.8 s. Mocha and mainnet change
 * over at different times and one build serves both, so nothing here knows a version: the pace is read off the blocks
 * the page's own tip names (lib/tip.ts feeds it), and what is timed against a block asks for it.
 *
 * - The pace is the middle one of the last SPAN steps between two blocks the tip named, each step the blocks' own
 *   times over the heights between them, so a tip that steps over a block (the polling, once a second) measures the
 *   same pace, and one long step (a chain that halted for an upgrade, a page that was hidden) does not move it.
 * - Until the page has seen two blocks it is BLOCK_MS, the pace through v11: a guess that lasts one block.
 * - paced() keeps what the design gives a light or a move at the pace it was drawn for, and cuts it to LIT of a
 *   block where blocks come faster, so each block's ends before the next one's begins and two blocks read as two.
 * - fitted() is for what begins part of the way into a block (the grid's places come into view one after another):
 *   it ends with the block rather than run into the next.
 *
 * No imports, no clock of its own: its test (blockpace.test.mjs) runs it as it is.
 */

/** a block before the page has measured one: the 2.6 s of a block through app v11 */
export const BLOCK_MS = 2600;
/** the steps the pace is the middle of */
export const SPAN = 8;
/** the part of a block a thing shown once a block may take; the rest it is at rest */
export const LIT = 0.75;
/** nothing shown once a block is cut shorter than this: under it a light is a flicker */
export const LEAST_MS = 300;

export class BlockPace {
  private last: { h: number; t: number } | null = null;
  private steps: number[] = [];

  /** a block the tip named: its height and its own time (ms). A block seen before, or one that cannot be read, is nothing */
  see(height: number, time: number): void {
    if (!Number.isFinite(height) || !Number.isFinite(time)) return;
    const last = this.last;
    if (last && height <= last.h) return;
    this.last = { h: height, t: time };
    if (!last || time <= last.t) return;
    this.steps.push((time - last.t) / (height - last.h));
    if (this.steps.length > SPAN) this.steps.shift();
  }

  /** ms a block takes now: the middle of the last steps, BLOCK_MS before the first */
  ms(): number {
    const n = this.steps.length;
    if (n === 0) return BLOCK_MS;
    const s = [...this.steps].sort((a, b) => a - b);
    return n % 2 ? s[(n - 1) / 2] : (s[n / 2 - 1] + s[n / 2]) / 2;
  }
}

/**
 * How long a thing shown once a block lasts where a block takes blockMs: full, what it was drawn with, while that fits
 * in LIT of a block (every full in use does at 2.6 s); at a faster pace LIT of a block, and never under LEAST_MS.
 */
export function paced(full: number, blockMs: number): number {
  if (!(blockMs > 0)) return full;
  return Math.min(full, Math.max(LEAST_MS, Math.round(blockMs * LIT)));
}

/**
 * How long a thing lasts that begins `after` ms into its block's time on the page (a place of the grid that comes
 * into view that long after its move began): ms while it then ends within the block, otherwise what is left of the
 * block, and never under LEAST_MS, so the last to begin may run that little past the block. Never longer than ms.
 */
export function fitted(ms: number, after: number, blockMs: number): number {
  if (!(blockMs > 0)) return ms;
  return Math.min(ms, Math.max(LEAST_MS, Math.round(blockMs) - after));
}
