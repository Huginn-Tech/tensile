// conveyor.ts (npm test; node --test): the recent-blobs grid takes a beat's blobs one place at a time. A lone blob
// slides as it did; several come in STEP_MS apart, within MAX_MS however many, and within less where the chain's blocks
// come faster than that (0.8 s from app v12); the oldest comes into view first. The module is TypeScript with no
// imports, so the test compiles it with the project's own TypeScript.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import ts from "typescript";

const load = (file) => {
  const src = readFileSync(new URL(file, import.meta.url), "utf8");
  const js = ts.transpileModule(src, { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2020 } }).outputText;
  return import(`data:text/javascript;base64,${Buffer.from(js).toString("base64")}`);
};
const { slide, frames, enters, SLIDE_MS, STEP_MS, MAX_MS } = await load("./conveyor.ts");

test("a lone blob slides as it always did", () => {
  assert.deepEqual(slide(1, 10), { steps: 1, stepMs: SLIDE_MS, ms: SLIDE_MS });
  assert.deepEqual(slide(0, 10), { steps: 1, stepMs: SLIDE_MS, ms: SLIDE_MS });
});

test("a block of several comes in one place at a time, STEP_MS apart", () => {
  assert.deepEqual(slide(2, 10), { steps: 2, stepMs: STEP_MS, ms: 2 * STEP_MS });
  assert.deepEqual(slide(4, 10), { steps: 4, stepMs: STEP_MS, ms: 4 * STEP_MS });
});

test("however many, the slide stays within MAX_MS and moves at most a row", () => {
  for (let n = 2; n <= 60; n++) {
    const s = slide(n, 10);
    assert.ok(s.ms <= MAX_MS, `n=${n}: ${s.ms} ms`);
    assert.equal(s.steps, Math.min(n, 10));
    assert.equal(s.ms, s.steps * s.stepMs);
  }
});

test("at 0.8 s blocks a slide of several keeps within the pace's share of a block; a lone blob's is as ever", () => {
  // what the grid gives slide() at 0.8 s: paced(MAX_MS, 800), blockpace.test.mjs
  const max = 600;
  assert.deepEqual(slide(1, 10, max), { steps: 1, stepMs: SLIDE_MS, ms: SLIDE_MS });
  assert.deepEqual(slide(2, 10, max), { steps: 2, stepMs: STEP_MS, ms: 2 * STEP_MS });
  assert.deepEqual(slide(4, 10, max), { steps: 4, stepMs: STEP_MS, ms: 600 });
  assert.deepEqual(slide(10, 10, max), { steps: 10, stepMs: 60, ms: 600 });
  for (let n = 2; n <= 60; n++) {
    const s = slide(n, 10, max);
    assert.ok(s.ms <= max, `n=${n}: ${s.ms} ms`);
    assert.ok(s.ms < 800, `n=${n}: over before the next block`);
    assert.equal(s.steps, Math.min(n, 10));
    assert.equal(s.ms, s.steps * s.stepMs);
    // the map's run of bursts for the same beat is timed on slide(n, n, max) (HostMap): within it too
    assert.ok(slide(n, n, max).ms <= max, `n=${n}: the map's run`);
  }
  // its places still come into view the oldest first, the newest last, now 60 ms apart
  const s = slide(10, 10, max);
  assert.equal(enters(9, s), 0);
  assert.equal(enters(0, s), 9 * 60);
  assert.equal(frames(s, 27).length, 11);
});

test("the pace never lengthens a slide: MAX_MS stands at 2.6 s blocks, and where no pace is given", () => {
  for (let n = 1; n <= 60; n++) {
    // paced(MAX_MS, 2600) is MAX_MS
    assert.deepEqual(slide(n, 10, MAX_MS), slide(n, 10), `n=${n}`);
    assert.deepEqual(slide(n, 10, 5000), slide(n, 10), `n=${n}`);
    assert.deepEqual(slide(n, 10, undefined), slide(n, 10), `n=${n}`);
    assert.deepEqual(slide(n, 10, 0), slide(n, 10), `n=${n}`);
    assert.deepEqual(slide(n, 10, NaN), slide(n, 10), `n=${n}`);
  }
});

test("the tape eases into each place, from the slide's reach back to its own", () => {
  const f = frames(slide(3, 10), 27);
  assert.deepEqual(f.map((k) => k.transform), ["translateX(-81px)", "translateX(-54px)", "translateX(-27px)", "translateX(0px)"]);
  assert.deepEqual(f.map((k) => k.offset), [0, 1 / 3, 2 / 3, 1]);
  assert.ok(f.every((k) => typeof k.easing === "string"));
  const one = frames(slide(1, 10), 27);
  assert.deepEqual(one.map((k) => k.transform), ["translateX(-27px)", "translateX(0px)"]);
});

test("the oldest of a beat comes into view first, the newest last; places past its reach at once", () => {
  const s = slide(4, 10);
  assert.deepEqual([3, 2, 1, 0].map((i) => enters(i, s)), [0, STEP_MS, 2 * STEP_MS, 3 * STEP_MS]);
  assert.equal(enters(4, s), 0);
  assert.equal(enters(0, slide(1, 10)), 0);
});
