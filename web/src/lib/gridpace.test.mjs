// The overview's grid at the chain's pace (npm test; node --test): pace.ts, conveyor.ts and blockpace.ts together, as
// RecentBlobs runs them. A beat goes out when the pacer says it is due and the last beat's slide is over, and a slide
// is as long as slide() makes a beat of that many blobs within the pace's share of a block. Through app v11 a block
// comes about every 2.6 s (2.9 s measured) and nothing waits; from v12 one comes every 0.8 s, and with a blob, or a
// full row of them, in every block the grid still takes each block as it comes: none waits a block, none is merged
// with the next, none is lost. With the slide the grid had before (MAX_MS at any pace) the same stream falls behind,
// which is what the pace is for. The modules are TypeScript with no imports, so the test compiles them with the
// project's own TypeScript.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import ts from "typescript";

const load = (file) => {
  const src = readFileSync(new URL(file, import.meta.url), "utf8");
  const js = ts.transpileModule(src, { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2020 } }).outputText;
  return import(`data:text/javascript;base64,${Buffer.from(js).toString("base64")}`);
};
const { Pacer, SPREAD_MS } = await load("./pace.ts");
const { slide, SLIDE_MS, MAX_MS } = await load("./conveyor.ts");
const { paced } = await load("./blockpace.ts");

const COLS = 10;

/**
 * The grid in 25 ms steps, as RecentBlobs' schedule() runs it: arrivals is [ms, height, item][], in the order they
 * come in; a beat goes out once it is due and the slide of the beat before is over; max is the longest a slide may
 * take. Returns the beats: [ms, items].
 */
function grid(arrivals, until, max) {
  const p = new Pacer();
  const beats = [];
  const todo = [...arrivals];
  let sliding = 0;
  for (let now = 0; now <= until; now += 25) {
    while (todo.length && todo[0][0] <= now) {
      const [at, h, item] = todo.shift();
      p.offer(h, item, at);
    }
    if (now < sliding) continue;
    const out = p.take(now);
    if (out.length) {
      beats.push([now, out]);
      sliding = now + slide(out.length, COLS, max).ms;
    }
  }
  return beats;
}

/** blocks 1..n, every ms give or take half of jitter, k blobs in each: the arrivals, and when each block came in */
function stream(n, ms, jitter, k, seed) {
  const rnd = () => (seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0) / 4294967296;
  const arrivals = [], came = new Map();
  for (let h = 1; h <= n; h++) {
    const at = Math.round((h * ms + (rnd() - 0.5) * jitter) / 25) * 25;
    came.set(h, at);
    for (let i = 0; i < k; i++) arrivals.push([at, h, `${h}.${i}`]);
  }
  return { arrivals, came };
}

const heightOf = (item) => Number(item.split(".")[0]);
const blocksOf = (items) => new Set(items.map(heightOf)).size;
/** how long after its oldest block came in a beat went out */
const lagOf = ([t, items], came) => t - came.get(heightOf(items[0]));

test("0.8 s blocks with a full row of blobs in each: a beat a block, none waiting a block, each blob once and in order", () => {
  // the tip's stream brings a block within a quarter of a second of the node having it: every 0.8 s, give or take 125 ms
  const { arrivals, came } = stream(150, 800, 250, 10, 11);
  const max = paced(MAX_MS, 800);
  assert.equal(slide(10, COLS, max).ms, 600);
  const beats = grid(arrivals, 152 * 800, max);
  assert.equal(beats.length, 150, "a beat a block");
  for (const b of beats) {
    assert.equal(blocksOf(b[1]), 1, "a beat of one block");
    assert.equal(b[1].length, 10);
    assert.ok(lagOf(b, came) <= 100, `block ${heightOf(b[1][0])} went out ${lagOf(b, came)} ms after it came in`);
  }
  assert.deepEqual(beats.flatMap(([, items]) => items), arrivals.map(([, , it]) => it), "each once, in order");
});

test("the same stream with the slide of before, MAX_MS at any pace, falls behind: what the pace is for", () => {
  const { arrivals, came } = stream(150, 800, 250, 10, 11);
  assert.equal(slide(10, COLS, MAX_MS).ms, 1000, "a slide longer than a block");
  // run on a while after the last block, for what still waits then
  const beats = grid(arrivals, 160 * 800, MAX_MS);
  assert.ok(beats.length < 150, "blocks pile up and come in together");
  assert.ok(beats.some(([, items]) => blocksOf(items) >= 4), "four blocks in one move");
  assert.ok(Math.max(...beats.map((b) => lagOf(b, came))) > 1600, "more than two blocks behind");
  // nothing is lost even so
  assert.deepEqual(beats.flatMap(([, items]) => items), arrivals.map(([, , it]) => it));
});

test("0.8 s blocks with one blob in each: every blob goes onto the grid the moment it is in", () => {
  const { arrivals, came } = stream(200, 800, 250, 1, 5);
  assert.equal(slide(1, COLS, paced(MAX_MS, 800)).ms, SLIDE_MS, "a lone blob's slide, as at any pace");
  const beats = grid(arrivals, 202 * 800, paced(MAX_MS, 800));
  assert.equal(beats.length, 200);
  for (const b of beats) assert.equal(lagOf(b, came), 0, `block ${heightOf(b[1][0])}`);
});

test("2.9 s blocks: the slide is the one it always was, and a full row in every block still goes out as it comes in", () => {
  const { arrivals, came } = stream(60, 2900, 600, 10, 7);
  assert.equal(paced(MAX_MS, 2900), MAX_MS);
  assert.equal(paced(MAX_MS, 2600), MAX_MS);
  const beats = grid(arrivals, 62 * 2900, paced(MAX_MS, 2900));
  assert.equal(beats.length, 60);
  for (const b of beats) {
    assert.equal(blocksOf(b[1]), 1);
    assert.equal(lagOf(b, came), 0, `block ${heightOf(b[1][0])}`);
  }
});

test("0.8 s blocks read once a second (a page that polls, a scanner that does): the two blocks of one read are two beats", () => {
  // a block is brought by the first read at or after it: every fourth read brings two
  const readOf = (h) => Math.ceil((800 * h) / 1000) * 1000;
  const arrivals = [], came = new Map();
  for (let h = 1; h <= 100; h++) {
    came.set(h, readOf(h));
    for (let i = 0; i < 3; i++) arrivals.push([readOf(h), h, `${h}.${i}`]);
  }
  const beats = grid(arrivals, 82000, paced(MAX_MS, 800));
  assert.equal(beats.length, 100, "a beat a block");
  let second = 0;
  for (const b of beats) {
    assert.equal(blocksOf(b[1]), 1, "a beat of one block");
    const lag = lagOf(b, came);
    assert.ok(lag === 0 || lag === SPREAD_MS, `block ${heightOf(b[1][0])}: ${lag} ms after its read`);
    if (lag) second++;
  }
  assert.equal(second, 20, "the second block of a read, SPREAD_MS after the first and before the next read");
});
