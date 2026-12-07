// blockpace.ts (npm test; node --test): the chain's pace as a page sees it, and how long a thing shown once a block
// lasts at that pace. The pace is the middle of the last steps between the blocks the tip named, a guess before the
// first; a tip that steps over blocks measures the same, one long step moves nothing, and a chain that changes its
// pace (2.6 s through app v11, 0.8 s from v12) is followed within a few blocks. What is shown once a block keeps its
// length at 2.6 s and ends within the block at 0.8 s, and what begins part of the way into a block ends with it. The
// module is TypeScript with no imports, so the test compiles it with the project's own TypeScript.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import ts from "typescript";

const load = (file) => {
  const src = readFileSync(new URL(file, import.meta.url), "utf8");
  const js = ts.transpileModule(src, { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2020 } }).outputText;
  return import(`data:text/javascript;base64,${Buffer.from(js).toString("base64")}`);
};
const { BlockPace, paced, fitted, BLOCK_MS, SPAN, LIT, LEAST_MS } = await load("./blockpace.ts");

/** n blocks from height `from`, ms apart, the first at t0 */
const feed = (p, from, n, ms, t0 = 1_000_000) => {
  for (let i = 0; i < n; i++) p.see(from + i, t0 + i * ms);
  return p;
};

test("the guess until two blocks are seen, their own pace after", () => {
  const p = new BlockPace();
  assert.equal(p.ms(), BLOCK_MS);
  p.see(100, 1_000_000);
  assert.equal(p.ms(), BLOCK_MS, "one block is no pace");
  p.see(101, 1_000_800);
  assert.equal(p.ms(), 800, "the guess lasts one block");
  assert.equal(feed(new BlockPace(), 100, 30, 2600).ms(), 2600);
  assert.equal(feed(new BlockPace(), 100, 30, 800).ms(), 800);
});

test("a block seen again, an older one and one that cannot be read change nothing", () => {
  const p = feed(new BlockPace(), 100, 5, 800);
  p.see(104, 9_999_999);
  p.see(90, 9_999_999);
  p.see(NaN, 1);
  p.see(105, NaN);
  assert.equal(p.ms(), 800);
  p.see(105, 1_000_000 + 5 * 800);
  assert.equal(p.ms(), 800, "the next block is measured from the last one read");
});

test("a tip that steps over blocks, as a page that polls once a second does at 0.8 s, measures the same pace", () => {
  const p = new BlockPace();
  for (const h of [1, 2, 3, 5, 6, 7, 8, 10, 11, 12, 13, 15]) p.see(h, 5_000_000 + h * 800);
  assert.equal(p.ms(), 800);
});

test("one long step does not move the pace: a chain that halted for an upgrade, a page that was hidden", () => {
  const p = feed(new BlockPace(), 100, SPAN + 1, 800);
  p.see(100 + SPAN + 1, 1_000_000 + SPAN * 800 + 600_000);
  assert.equal(p.ms(), 800, "ten minutes between two blocks");
});

test("the pace follows the chain when it changes: 2.6 s blocks, then 0.8 s", () => {
  const p = feed(new BlockPace(), 100, 20, 2600);
  assert.equal(p.ms(), 2600);
  let h = 119, t = 1_000_000 + 19 * 2600;
  const seen = [];
  for (let i = 0; i < SPAN; i++) {
    h += 1;
    t += 800;
    p.see(h, t);
    seen.push(p.ms());
  }
  // the middle of the last eight steps: the old pace while most of them are old, the new one from the fifth block on
  assert.deepEqual(seen, [2600, 2600, 2600, 1700, 800, 800, 800, 800]);
});

test("what is shown once a block keeps its length at 2.6 s and is over within the block at 0.8 s", () => {
  // the lengths in use: the header's cube 1.8 s, the grid's glow 1.4 s, its longest slide 1 s
  for (const full of [1800, 1400, 1000]) {
    assert.equal(paced(full, 2600), full, `${full} ms at 2.6 s`);
    assert.equal(paced(full, 2900), full, `${full} ms at 2.9 s`);
    assert.equal(paced(full, BLOCK_MS), full, "and before the page has measured a block");
    assert.equal(paced(full, 800), 600, `${full} ms at 0.8 s`);
    assert.ok(paced(full, 800) < 800, "over before the next block");
  }
  assert.equal(paced(1800, 800), Math.round(800 * LIT));
  // at any pace: never longer than it was drawn, never more than LIT of a block, never a flicker
  for (let ms = 100; ms <= 6000; ms += 50) {
    const v = paced(1800, ms);
    assert.ok(v <= 1800 && v >= LEAST_MS, `${ms}: ${v}`);
    assert.ok(v <= Math.max(LEAST_MS, ms * LIT) + 0.5, `${ms}: ${v}`);
  }
  assert.equal(paced(1800, 200), LEAST_MS);
  assert.equal(paced(1800, 0), 1800, "no pace, no cut");
  assert.equal(paced(1800, NaN), 1800);
});

test("what begins part of the way into a block ends with the block: never longer than it was, never a flicker", () => {
  // the grid's glow at 0.8 s, 600 ms, from when its place comes into view
  assert.equal(fitted(600, 0, 800), 600, "from the block's start: its own length");
  assert.equal(fitted(600, 150, 800), 600, "it still ends within the block");
  assert.equal(fitted(600, 300, 800), 500, "what is left of the block");
  assert.equal(fitted(600, 450, 800), 350);
  assert.equal(fitted(600, 540, 800), LEAST_MS, "the last to begin: no shorter, and 40 ms past the block");
  assert.equal(fitted(600, 900, 800), LEAST_MS);
  // at 2.6 s the longest wait of a slide, 0.9 s, leaves the glow's 1.4 s whole
  assert.equal(fitted(1400, 900, 2600), 1400);
  assert.equal(fitted(1400, 900, 2900), 1400);
  assert.equal(fitted(1400, 900, BLOCK_MS), 1400, "and before the page has measured a block");
  for (let after = 0; after <= 1200; after += 30) {
    const v = fitted(600, after, 800);
    assert.ok(v <= 600 && v >= LEAST_MS, `${after}: ${v}`);
    assert.ok(after + v <= Math.max(800, after + LEAST_MS), `${after}: ${v}`);
  }
  assert.equal(fitted(200, 700, 800), 200, "what is shorter than the least is not made longer");
  assert.equal(fitted(600, 300, 0), 600, "no pace, no cut");
  assert.equal(fitted(600, 300, NaN), 600);
});
