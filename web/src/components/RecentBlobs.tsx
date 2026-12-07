"use client";
import { memo, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { API_BASE, isDown, lost, noAnswer, onBack, onReach, reach, useApi, type Blob, int, pctOf, bytes, whenUTC, utcWord } from "@/lib/api";
import { blockPace, onBlobs, settledAt, useTip } from "@/lib/tip";
import RollNumber, { reducedMotion } from "@/components/RollNumber";
import Info from "@/components/Info";
import { lane } from "@/lib/status";
import { recheck } from "@/lib/recheck";
import { announce } from "@/lib/mapflash";
import { Pacer, news } from "@/lib/pace";
import { slide, frames, enters, MAX_MS } from "@/lib/conveyor";
import { paced, fitted } from "@/lib/blockpace";

/**
 * The overview's recent blobs: the newest settlements as a grid of squares,
 * one per blob settled on chain, newest first, and a readout of one blob's
 * facts beside it. It is the chain's stream only: Tensile reads a blob at the
 * end of its retention window, hours after it settled, so nothing of its own
 * reading is marked on these squares.
 *
 * The grid reads as text does, newest at the top left, so its reading order
 * is age order. New blobs enter at the top left and everything else moves on
 * by as many places, row by row: each row is a window on one tape, and all
 * five slide together in one move per read, the places that leave a row's
 * right end entering the next row's left. A lone blob slides in in 420 ms; a
 * block's several come in one place at a time, 150 ms apart and within 1 s
 * however many, the oldest first, each glowing for 1.4 s as it comes into
 * view (lib/conveyor.ts). The newest is ringed; nothing else moves.
 *
 * Those are the times at the pace they were drawn for, a block about every
 * 2.6 s (through app v11). From v12 a block comes every 0.8 s, and a move
 * that outlasts a block holds the next one back: each move takes the chain's
 * pace as its beat goes out (blockPace, lib/tip.ts), and its slide and its
 * glow keep within three quarters of a block where that is less (paced,
 * lib/blockpace.ts: 600 ms at 0.8 s), so a blob in every block is a move and
 * a glow a block, each over before the next, and the grid stays with the
 * chain. A lone blob's 420 ms is the same at either pace. Of a block's
 * several the last come into view late in the block (the newest of four
 * at 450 ms), and a glow of 600 ms from there would be cut by the next
 * block's move: each place glows for what is left of the block after it
 * comes into view, and no less than 300 ms (fitted, lib/blockpace.ts).
 *
 * A block that comes in alone moves the grid the moment it is read: the
 * tip brings each block as it is committed, already an even beat. Blocks
 * that come in together (after a stall) go on one at a time, half a second
 * apart or once the one before has slid in, and many at once in one move
 * (lib/pace.ts). Each move is told to the overview's map, whose places of
 * the blobs' endorsers burst with it and whose pill names them
 * (lib/mapflash.ts). The list is read with each blob's
 * endorsers (?endorsers=1), so the grid, the latest blob's card, the burst
 * and the pill read one answer, in the same frame. Of the blocks one read
 * brings after a stall, only the newest bursts and is named: the older come
 * onto the grid quietly. A block that settled within 2 s of the read's
 * newest is no stall's: at v12's 0.8 s two blocks often come in one read,
 * and each bursts and is named in its own move (lib/pace.ts, news).
 *
 * The readout names its blob's state as Tensile has it, in a small label
 * between its heading and its age: in its retention window until Tensile
 * reads it near the end, then available or unavailable, or not read.
 *
 * Under the grid, beside the settlements on record, the share of the blobs
 * Tensile has read that were available: every blob over the whole record,
 * from the network's reading totals on /v1/market (the same in every period;
 * it used to add up every publisher's readings from the whole /v1/publishers
 * list, which grows with every account that ever posted). A blob Tensile did
 * not read counts neither way, as everywhere else.
 *
 * Settled blobs share one tone; the newest and the arrivals are lit with the
 * accent, as is the square under the pointer or focus. While the pointer or
 * focus is on another square, that square alone is lit: the newest lets go of
 * its ring until the reader leaves the grid. A blob's size and the rest are in
 * the readout, for that square.
 *
 * While the pointer is on the grid or a square has focus, the grid holds
 * still: reads go on, and letting go brings what came in in one move.
 *
 * Reading the list: the tip stream brings a new block's rows (onBlobs,
 * lib/tip.ts), so a new blob is on the grid with no read of its own, as its
 * block settles. A page with no stream, or one that missed the rows, reads
 * GET /v1/blobs as soon as the tip names a newest blob the grid does not hold:
 * the tip is the page's one (useTip, lib/tip.ts), so no request of its own,
 * and its latest_blob is the newest blob Tensile has stored. While none
 * arrives the list is not read at all. Besides that, one read
 * every 30 s, for an API whose tip does not name its newest blob and for a
 * chain that stops; and never while the tab is hidden. Each read asks for
 * about as many rows as the last one brought, and the API's total says
 * whether more arrived than the page returned, in which case one more read
 * fills the gap. A square's status is its blob's as the read that brought it
 * found it; a blob still in its retention window then is asked for again,
 * with the whole grid, once its reading is in and once more before its window
 * ends, and twice after the end while the API has no result for it, for a
 * reading the collector stores late (lib/recheck.ts), so a blob Tensile read
 * is not left worded "not read".
 */

const COLS = 10, ROWS = 5, CELLS = COLS * ROWS;
/** the read that needs no word from the tip */
const FALLBACK_MS = 30000;
/** the least time between two reads of the whole grid for its statuses (recheck), so one that fails is not asked every 5 s */
const RECHECK_MS = 30000;
/** an arrival's glow at the pace it was drawn for: globals.css, .rb-glow's 1.4 s */
const GLOW_MS = 1400;

/** at: when the read that brought the blob's record was made; came: when it came in, for a blob that came while the page was open */
type Cell = { b: Blob; seq: number; at: number; came?: number };
type Feed = {
  /** newest arrival first, at most CELLS; seq counts arrivals on this page, the newest highest */
  cells: Cell[];
  /** the next arrival's seq */
  next: number;
  total: number | null;
  loaded: boolean;
  error: string | null;
};
const EMPTY: Feed = { cells: [], next: 0, total: null, loaded: false, error: null };

type Page = { blobs: Blob[]; total: number };

/**
 * a page of the newest blobs; named: with each blob's endorsers (?endorsers=1), for the reads that bring new blobs in
 * after the first, which the map bursts with and its pill names. The first read and the whole grid's re-reads for its
 * statuses go without: fifty blobs' endorsers are some 70 kB the page has no use for there. A new block such a read
 * brings in (one after the page was hidden, as the grid's statuses fell due meanwhile) has its endorsers asked by the
 * map's pill on its own, for that block alone (HostMap).
 */
async function readPage(limit: number, named = false): Promise<Page> {
  const ctl = new AbortController();
  const t = window.setTimeout(() => ctl.abort(), 15000);
  try {
    const r = await reach(`${API_BASE}/v1/blobs?limit=${limit}${named ? "&endorsers=1" : ""}`, { cache: "no-store", signal: ctl.signal });
    if (!r.ok) throw new Error(String(r.status));
    const j = await r.json();
    return { blobs: Array.isArray(j.blobs) ? j.blobs : [], total: typeof j.total === "number" ? j.total : NaN };
  } finally {
    window.clearTimeout(t);
  }
}

/**
 * a page of the newest blobs, read at `at`, into the feed: new ones on top, in the API's order; known ones
 * take any newer reading. extra: arrivals the page had no room for (the API's total says how many),
 * counted so that "N new" and the move stay true, though only the newest CELLS can be shown.
 */
function merge(s: Feed, p: Page, at: number, extra = 0): { feed: Feed; fresh: number } {
  const byHash = new Map(p.blobs.map((b) => [b.promise_hash, b]));
  const known = new Set(s.cells.map((c) => c.b.promise_hash));
  const kept = s.cells.map((c) => {
    const nb = byHash.get(c.b.promise_hash);
    // a re-read without endorsers keeps the ones the square came with
    return nb ? { ...c, b: nb.endorsers || !c.b.endorsers ? nb : { ...nb, endorsers: c.b.endorsers }, at } : c;
  });
  const fresh = p.blobs.filter((b) => !known.has(b.promise_hash)).slice(0, CELLS);
  // a read that left before the stream's last rows came back behind them: the total does not step back
  const total = Number.isFinite(p.total) ? Math.max(p.total, s.total ?? 0) : s.total;
  // the oldest of the new takes the lowest seq, the newest the highest
  const n = fresh.length + (fresh.length ? Math.max(0, extra) : 0);
  const add: Cell[] = fresh.map((b, i) => ({ b, seq: s.next + n - 1 - i, at, came: s.loaded ? at : undefined }));
  return {
    feed: { cells: [...add, ...kept].slice(0, CELLS), next: s.next + n, total, loaded: true, error: null },
    fresh: fresh.length,
  };
}

/** whether the feed holds the blob with this promise hash */
function holds(f: Feed, hash: string): boolean {
  return f.cells.some((c) => c.b.promise_hash === hash);
}

/** whether a square's status may have moved on since the read that brought it (recheck) */
function stale(f: Feed, now: number): boolean {
  return f.cells.some((c) => recheck(c.b, c.at, now));
}

/**
 * The feed, read when the tip names a newest blob it does not hold (mark: the
 * tip's latest_blob, from the shared stream), and otherwise only as the
 * comment at the top says.
 */
function useBlobFeed(mark: string | undefined) {
  const [feed, setFeed] = useState<Feed>(EMPTY);
  const cur = useRef(feed);
  const limit = useRef(CELLS);
  const busy = useRef(false);
  // a read was asked for while one was out
  const again = useRef(false);
  const last = useRef(0);
  // the next read asks for the whole grid, for its statuses (stale); and when the last such read was made
  const whole = useRef(false);
  const lastWhole = useRef(0);
  const markRef = useRef(mark);
  // refusals in a row, and the read that asks again after one; the read the tip's newest blob set off
  const refused = useRef(0);
  const retryT = useRef<number | undefined>(undefined);
  const markT = useRef<number | undefined>(undefined);
  const self = useRef<() => void>(() => {});

  const apply = useCallback((f: Feed) => { cur.current = f; setFeed(f); }, []);

  const read = useCallback(async () => {
    if (document.hidden) return;
    // One read at a time. A blob the tip names while one is out is not lost: the read goes again once it is
    // back, unless what it brought already holds that blob.
    if (busy.current) { again.current = true; return; }
    busy.current = true;
    try {
      do {
        again.current = false;
        const at = Date.now();
        last.current = at;
        const lim = whole.current ? CELLS : limit.current;
        const named = cur.current.loaded && !whole.current;
        if (whole.current) lastWhole.current = at;
        whole.current = false;
        try {
          // the feed as it stands when each answer lands, never as it stood when the read left: the stream's rows
          // may have come in meanwhile, and a read is not to take them back off the grid
          const allNew = (pg: Page) => {
            const known = new Set(cur.current.cells.map((c) => c.b.promise_hash));
            return pg.blobs.length > 0 && pg.blobs.every((b) => !known.has(b.promise_hash));
          };
          // how many settled since the last read, by the API's total
          const since = (pg: Page) => {
            const f = cur.current;
            return f.loaded && f.total != null && Number.isFinite(pg.total) ? pg.total - f.total : 0;
          };
          let page = await readPage(lim, named);
          let delta = since(page);
          // More arrived than the page returned, all of it new: one more read fills the squares. The second
          // page, newest first, holds the first, so it replaces it. A block that settles between the two reads
          // pushes the second page's oldest rows past its end, and its total says so: then once more, rather than
          // leave those blobs off the grid.
          for (let i = 0; i < 2 && cur.current.loaded && allNew(page) && delta > page.blobs.length && page.blobs.length < CELLS; i++) {
            page = await readPage(Math.min(CELLS, delta), named);
            delta = since(page);
          }
          // what even that page had no room for is counted, not shown
          const had = cur.current;
          const extra = had.loaded && allNew(page) ? Math.max(0, delta - page.blobs.length) : 0;
          const { feed: f, fresh } = merge(had, page, at, extra);
          apply(f);
          refused.current = 0;
          // ask next time for about as many as this time brought
          const came = had.loaded ? Math.max(fresh, delta) : 0;
          limit.current = Math.min(CELLS, Math.max(2, Math.ceil(came * 1.5) + 2));
        } catch (e) {
          const msg = e instanceof Error ? e.message : String(e);
          // No answer at all, within the read's 15 s, is the connection's: the grid keeps what it shows, its head
          // says it is reconnecting, and the read goes again as soon as the connection is back (below).
          if (noAnswer(e) || (e instanceof DOMException && e.name === "AbortError")) { lost(); break; }
          // A refusal (429: the site's proxy turned away more pages than it lets through at once) is asked again in
          // 1 to 3 s, at a time of the page's own, and only the third in a row says the API is not answering. Any
          // other failed read is not retried at once: the next blob the tip names, or the slow read, asks again.
          if (msg === "429" && ++refused.current < 3) {
            window.clearTimeout(retryT.current);
            retryT.current = window.setTimeout(() => self.current(), 1000 + Math.random() * 2000);
          } else apply({ ...cur.current, error: msg });
          break;
        }
      } while (again.current && !document.hidden && markRef.current !== undefined && !holds(cur.current, markRef.current));
    } finally {
      busy.current = false;
    }
  }, [apply]);
  self.current = read;

  // the first read; and one as soon as the connection is back after a read that got no answer
  useEffect(() => onBack(() => self.current()), []);
  useEffect(() => {
    read();
    return () => { window.clearTimeout(retryT.current); window.clearTimeout(markT.current); };
  }, [read]);
  // a new block's rows from the tip stream, on the grid with no read. A block the stream did not bring (this page fell
  // behind it, or the block held more rows than an event) shows in the total, and a read fills it: rows laid over a
  // gap would put newer squares under older ones. Every open page sees that gap in the same instant, so the read waits
  // up to half a second of its own, as the mark's below does
  useEffect(() => onBlobs((p) => {
    const f = cur.current;
    if (!f.loaded || document.hidden) return;
    const known = new Set(f.cells.map((c) => c.b.promise_hash));
    const fresh = p.blobs.filter((b) => !known.has(b.promise_hash)).length;
    if (fresh === 0) return;
    if (f.total === null || p.total - f.total !== fresh) { window.clearTimeout(markT.current); markT.current = window.setTimeout(() => self.current(), Math.random() * 500); return; }
    apply(merge(f, p, Date.now()).feed);
  }), [apply]);
  // a read as soon as the tip names a newest blob the feed does not hold, within half a second at a time of the
  // page's own: the stream tells every open page of a blob in the same instant, and all their reads at once would
  // be more than the site's proxy lets through together. The rows it brought may be here by then.
  useEffect(() => {
    markRef.current = mark;
    if (mark === undefined || holds(cur.current, mark)) return;
    window.clearTimeout(markT.current);
    markT.current = window.setTimeout(() => { if (!holds(cur.current, mark)) read(); }, Math.random() * 500);
  }, [mark, read]);
  // the slow read, and one when the page comes back into view if a blob came while it was hidden or the slow
  // read fell due; and a read of the whole grid when a square's status may have moved on since its read (stale)
  useEffect(() => {
    const due = () => {
      const now = Date.now();
      if (now - lastWhole.current >= RECHECK_MS && stale(cur.current, now)) whole.current = true;
      return whole.current || now - last.current >= FALLBACK_MS;
    };
    const t = window.setInterval(() => { if (!document.hidden && due()) read(); }, 5000);
    const onVis = () => {
      if (document.hidden) return;
      const m = markRef.current;
      if (due() || (m !== undefined && !holds(cur.current, m))) read();
    };
    document.addEventListener("visibilitychange", onVis);
    return () => { window.clearInterval(t); document.removeEventListener("visibilitychange", onVis); };
  }, [read]);

  return feed;
}

// ---- words ----

function nth(n: number): string {
  const r10 = n % 10, r100 = n % 100;
  return n + (r10 === 1 && r100 !== 11 ? "st" : r10 === 2 && r100 !== 12 ? "nd" : r10 === 3 && r100 !== 13 ? "rd" : "th");
}
/**
 * "8s ago", "4m ago", "3h 5m ago", "2d ago", by the given clock: short, so the readout's heading, its blob's state
 * label and "settled 3h 5m ago" share one line in the card's width; the settlement's full time is on hover
 */
function liveAgo(t: number, now: number): string {
  const s = Math.floor((now - t) / 1000);
  if (!Number.isFinite(s)) return "";
  if (s < 1) return "just now";
  if (s < 60) return `${s}s ago`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ago`;
  const h = Math.floor(m / 60), rm = m % 60;
  if (h < 24) return rm ? `${h}h ${rm}m ago` : `${h}h ago`;
  return `${Math.floor(h / 24)}d ago`;
}

/**
 * The readout's heading, its state label and its age on one line at the largest of four sizes that fits
 * (globals.css, .rb-read-h[data-fit]): tried from the largest down when the heading mounts, whenever its words change
 * (the age ticks on its own, a pointed blob names itself, the label appears) and whenever the sheet's width does
 */
function useFitHead() {
  const ref = useRef<HTMLHeadingElement>(null);
  useLayoutEffect(() => {
    const h = ref.current;
    if (!h) return;
    const fit = () => {
      for (const f of ["0", "1", "2", "3"]) {
        h.dataset.fit = f;
        const kids = [...h.children], gap = parseFloat(getComputedStyle(h).columnGap) || 0;
        const need = kids.reduce((a, k) => a + k.getBoundingClientRect().width, 0) + gap * Math.max(0, kids.length - 1);
        if (need <= h.getBoundingClientRect().width + 0.5) return;
      }
    };
    fit();
    // the words, not the attribute this sets, so a fit never sets off another
    const mo = new MutationObserver(fit);
    mo.observe(h, { childList: true, characterData: true, subtree: true });
    const ro = new ResizeObserver(fit);
    if (h.parentElement) ro.observe(h.parentElement);
    document.fonts?.ready.then(fit);
    return () => { mo.disconnect(); ro.disconnect(); };
  }, []);
  return ref;
}

/**
 * a blob's age on the observer's clock from when it settled (at, lib/tip.ts, settledAt), every second while it is under
 * a minute old, then every 15 s; stamp is its block's own time, on hover
 */
function Age({ at, stamp, skew }: { at: number; stamp: string; skew: number }) {
  const [now, setNow] = useState(0);
  useEffect(() => {
    let t: number | undefined;
    const tick = () => {
      const n = Date.now() + skew;
      setNow(n);
      const age = n - at;
      t = window.setTimeout(tick, age < 60000 ? 1000 - (Math.max(0, age) % 1000) : 15000);
    };
    tick();
    return () => window.clearTimeout(t);
  }, [at, skew]);
  return now ? <span className="ov-when" title={`Settled ${utcWord(stamp)}`}>settled {liveAgo(at, now)}</span> : null;
}

/**
 * what the grid shows: a snapshot of the feed, and the last move into it. pace is the ms a block took as the move's
 * beat went out (lib/tip.ts, blockPace): its slide and its glow are timed against it, the same from its first frame
 * to its last
 */
type Shown = { cells: Cell[]; total: number | null; move: { id: number; n: number; fresh: Set<string>; pace: number } | null };
const NO_SHOWN: Shown = { cells: [], total: null, move: null };

type PlaceProps = { c: Cell; i: number; fresh: boolean; enter: number; glow: number; on: boolean; tab: boolean; ghost: boolean; onShow: (h: string) => void; onKey: (e: React.KeyboardEvent, i: number) => void; onFocusAt: (i: number) => void; onOpen: (e: React.MouseEvent, href: string) => void };
/**
 * one place on the tape: a real one is the blob's link; a ghost is its copy past a row's end, there
 * only to slide out of view. A place keeps its element from one move to the next and only takes the
 * next blob's attributes; an arrival's glow is the blob's own element, so it is new, and plays once,
 * whenever the blob in the place changes, from when its place comes into view (enter, ms), for the
 * stylesheet's 1.4 s or, where blocks come faster, for glow ms (0: the stylesheet's), which is the place's
 * own: one that comes into view later in a block glows for less. A plain link, with the
 * app's router on a plain click: fifty of Next's links re-rendering on every read were the cost of a
 * move.
 */
const Place = memo(function Place({ c, i, fresh, enter, glow, on, tab, ghost, onShow, onKey, onFocusAt, onOpen }: PlaceProps) {
  const b = c.b;
  const cls = `rb-c${i === 0 ? " rb-newest" : ""}${fresh ? " rb-new" : ""}${on ? " rb-on" : ""}${ghost ? " rb-ghost" : ""}`;
  const timing = enter || glow ? { animationDelay: enter ? `${enter}ms` : undefined, animationDuration: glow ? `${glow}ms` : undefined } : undefined;
  const inner = fresh ? <b key={`g${b.promise_hash}`} className="rb-glow" style={timing} aria-hidden="true" /> : null;
  if (ghost) return <span className={cls} aria-hidden="true">{inner}</span>;
  const href = `/blob/?hash=${b.promise_hash}`;
  return (
    <a href={href} data-i={i} className={cls} role="listitem"
      tabIndex={tab ? 0 : -1}
      aria-label={`${i === 0 ? "Newest blob" : `${nth(i + 1)} newest blob`}: height ${int(b.settlement_height)}, settled ${utcWord(b.settlement_time)}, ${bytes(b.blob_size)}`}
      onClick={(e) => onOpen(e, href)}
      onMouseEnter={() => onShow(b.promise_hash)} onFocus={() => { onShow(b.promise_hash); onFocusAt(i); }}
      onKeyDown={(e) => onKey(e, i)}>
      {inner}
    </a>
  );
});

/**
 * The grid and the readout, as two siblings for the panel's grid to place:
 * the grid in one column, the readout in the next.
 */
export default function RecentBlobs() {
  const tip = useTip(); // the page's one tip: no request of its own
  const skew = tip.data?.server_time && tip.fetchedAt ? Date.parse(tip.data.server_time) - Date.parse(tip.fetchedAt) : 0;
  const mark = tip.data?.latest_blob?.promise_hash;
  const feed = useBlobFeed(mark);
  // this browser not reaching Tensile (lib/api.ts, reached and lost): the head says it is reconnecting, which puts it
  // on no one
  const [away, setAway] = useState(false);
  useEffect(() => { setAway(isDown()); return onReach(setAway); }, []);

  const [pointerIn, setPointerIn] = useState(false);
  const [focusIn, setFocusIn] = useState(false);
  const hold = pointerIn || focusIn;
  const [motion, setMotion] = useState(true);
  useEffect(() => { setMotion(!reducedMotion()); }, []);

  // ---- the snapshot on screen: the feed's first read at once, then what each read brings in, as it comes (pace.ts);
  // what came while the grid was held, or while the page was hidden, in one move ----
  const [shown, setShown] = useState<Shown>(NO_SHOWN);
  const pacer = useRef<Pacer<Cell> | null>(null);
  if (!pacer.current) pacer.current = new Pacer<Cell>();
  const offered = useRef(-1); // the newest arrival handed to the pacer, by seq
  // the first read is on the grid: an empty one too, so the first blobs after it, as on a network whose Fibre has just
  // gone live, come in as arrivals and not as an opening
  const opened = useRef(false);
  const waiting = useRef(0); // blobs in the pacer, not yet on the grid
  const feedRef = useRef(feed);
  feedRef.current = feed;
  const holdRef = useRef(hold);
  holdRef.current = hold;
  const beatT = useRef<number | undefined>(undefined);
  // until when the last beat's slide runs: the next beat waits for it (performance.now() ms)
  const sliding = useRef(0);
  const motionRef = useRef(motion);
  motionRef.current = motion;
  // the blobs of a read's older blocks, which come onto the grid without a burst or a name (a stall's catch-up)
  const quiet = useRef(new Set<string>());
  // a beat: these cells come onto the grid, newest first, with the feed's newest word on every cell shown
  const beat = useCallback((out: Cell[]) => {
    if (out.length === 0) return;
    waiting.current -= out.length;
    // the chain's pace as the beat goes out: what its slide and its glow keep within (the move carries it)
    const pace = blockPace();
    if (motionRef.current) sliding.current = performance.now() + slide(out.length, COLS, paced(MAX_MS, pace)).ms;
    const f = feedRef.current;
    setShown((v) => {
      const byHash = new Map(f.cells.map((c) => [c.b.promise_hash, c]));
      const came = [...out].sort((a, b) => b.seq - a.seq);
      const fresh = new Set(came.map((c) => c.b.promise_hash));
      const cells = [...came, ...v.cells.filter((c) => !fresh.has(c.b.promise_hash))].slice(0, CELLS).map((c) => byHash.get(c.b.promise_hash) ?? c);
      return { cells, total: f.total == null ? null : f.total - waiting.current, move: { id: (v.move?.id ?? 0) + 1, n: came.length, fresh, pace } };
    });
  }, []);
  const schedule = useCallback(() => {
    window.clearTimeout(beatT.current);
    const p = pacer.current!;
    const due = p.due();
    if (due === null || holdRef.current) return;
    // a block that comes while the last one still slides in goes on as it settles, so no slide is cut short
    const at = Math.max(due, sliding.current);
    beatT.current = window.setTimeout(() => {
      if (holdRef.current) return;
      beat(p.take(performance.now()));
      schedule();
    }, Math.max(0, at - performance.now()));
  }, [beat]);
  useEffect(() => {
    if (!feed.loaded) return;
    const p = pacer.current!;
    if (!opened.current) {
      // the first read is on the grid at once, without a move
      opened.current = true;
      offered.current = feed.next - 1;
      setShown({ cells: feed.cells, total: feed.total, move: null });
      return;
    }
    const now = performance.now();
    const came = feed.cells.filter((c) => c.seq > offered.current).sort((a, b) => a.seq - b.seq);
    const top = came.reduce((m, c) => Math.max(m, c.b.settlement_height), 0);
    // an older block of the read is quiet unless it settled just before the newest (lib/pace.ts, news): never
    // through app v11, the block or two before at v12's 0.8 s
    const topAt = Date.parse(came.find((c) => c.b.settlement_height === top)?.b.settlement_time ?? "");
    for (const c of came) {
      if (c.b.settlement_height < top && !news(Date.parse(c.b.settlement_time), topAt)) quiet.current.add(c.b.promise_hash);
      p.offer(c.b.settlement_height, c, now);
    }
    waiting.current += came.length;
    offered.current = Math.max(offered.current, feed.next - 1);
    // the squares on the grid take the feed's newest word (a status read since)
    setShown((v) => {
      const byHash = new Map(feed.cells.map((c) => [c.b.promise_hash, c]));
      return { ...v, cells: v.cells.map((c) => byHash.get(c.b.promise_hash) ?? c), total: feed.total == null ? null : feed.total - waiting.current };
    });
    schedule();
  }, [feed, schedule]);
  // held: no beat; let go: what came in meanwhile in one move
  useEffect(() => {
    if (hold) { window.clearTimeout(beatT.current); return; }
    beat(pacer.current!.flush(performance.now()));
    schedule();
  }, [hold, beat, schedule]);
  // hidden: what waits goes on the grid as the page comes back, in one move, and nothing waits behind the tab
  useEffect(() => {
    const onVis = () => { if (!document.hidden && !holdRef.current) { beat(pacer.current!.flush(performance.now())); schedule(); } };
    document.addEventListener("visibilitychange", onVis);
    return () => { document.removeEventListener("visibilitychange", onVis); window.clearTimeout(beatT.current); };
  }, [beat, schedule]);

  // ---- the move, told to the map as it is drawn: the blobs that just came in, which the map bursts with and its pill
  // names; and once, what the grid opened with, for the pill ----
  const toldFirst = useRef(false);
  useLayoutEffect(() => {
    const mv = shown.move;
    if (mv) {
      const moved = shown.cells.filter((c) => mv.fresh.has(c.b.promise_hash)), blobs = moved.map((c) => c.b);
      const live = blobs.some((b) => !quiet.current.has(b.promise_hash));
      // when the page heard of the move's newest block, the one the map's pill names: the cells of a block stored in two reads came apart
      const top = Math.max(0, ...blobs.map((b) => b.settlement_height));
      const heard = moved.filter((c) => c.b.settlement_height === top).map((c) => c.came).filter((t): t is number => t !== undefined);
      for (const b of blobs) quiet.current.delete(b.promise_hash);
      announce({ id: mv.id, blobs, live, came: heard.length ? Math.max(...heard) : undefined, within: paced(MAX_MS, mv.pace) });
    }
    else if (!toldFirst.current && shown.cells.length) announce({ id: 0, blobs: [shown.cells[0].b], live: false });
    if (shown.cells.length) toldFirst.current = true;
  }, [shown.move?.id, shown.cells.length > 0]); // eslint-disable-line react-hooks/exhaustive-deps

  // ---- the readout's heading on one line, as large as it fits ----
  const headRef = useFitHead();

  // ---- the move: every row's tape slides by the places that came in, together, one place at a time (conveyor.ts) ----
  const gridRef = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const g = gridRef.current, mv = shown.move;
    if (!g || !mv || !motion) return;
    const first = g.querySelectorAll<HTMLElement>(".rb-row:first-child .rb-c");
    const pitch = first.length > 1 ? first[1].offsetLeft - first[0].offsetLeft : 27;
    const s = slide(mv.n, COLS, paced(MAX_MS, mv.pace)), kf = frames(s, pitch);
    g.classList.add("rb-moving");
    const anims = [...g.querySelectorAll<HTMLElement>(".rb-tape")].map((t) => t.animate(kf, { duration: s.ms }));
    const done = window.setTimeout(() => g.classList.remove("rb-moving"), s.ms + 20);
    return () => { window.clearTimeout(done); g.classList.remove("rb-moving"); anims.forEach((a) => a.cancel()); };
  }, [shown.move?.id]); // eslint-disable-line react-hooks/exhaustive-deps

  // ---- pointer, focus and keys ----
  const [sel, setSel] = useState<string | null>(null);
  const [focusAt, setFocusAt] = useState(0);
  const cells = shown.cells;
  const walk = useCallback((e: React.KeyboardEvent, i: number) => {
    const n = gridRef.current?.querySelectorAll("[data-i]").length ?? 0;
    const j = e.key === "ArrowRight" ? i + 1 : e.key === "ArrowLeft" ? i - 1 : e.key === "ArrowDown" ? i + COLS : e.key === "ArrowUp" ? i - COLS
      : e.key === "Home" ? 0 : e.key === "End" ? n - 1 : null;
    if (j == null) return;
    e.preventDefault();
    if (j < 0 || j >= n) return;
    setFocusAt(j);
    gridRef.current?.querySelector<HTMLElement>(`[data-i="${j}"]`)?.focus();
  }, []);
  const onShow = useCallback((h: string) => setSel(h), []);
  const router = useRouter();
  const onOpen = useCallback((e: React.MouseEvent, href: string) => {
    // a plain click stays in the app; a modified or middle click is the browser's
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    router.push(href);
  }, [router]);

  // ---- the readout: the blob under the pointer or focus, else the newest by settlement ----
  const latest = cells.reduce<Blob | null>((m, c) => (!m || c.b.settlement_height > m.settlement_height || (c.b.settlement_height === m.settlement_height && c.b.settlement_tx_index > m.settlement_tx_index) ? c.b : m), null);
  const selAt = sel ? cells.findIndex((c) => c.b.promise_hash === sel) : -1;
  const blob = selAt >= 0 ? cells[selAt].b : latest;
  const isLatest = !!blob && blob.promise_hash === latest?.promise_hash;
  // the moment the page heard of it, on the observer's clock, when it came while the page was open
  const came = blob ? cells.find((c) => c.b.promise_hash === blob.promise_hash)?.came : undefined;
  // the endorsed voting power over the set's total at the promise height: the figure and its bar
  // the blob's state as the Blobs list words it: in its retention window, then what Tensile's reading found. From the
  // feed's own record of it: while the grid holds still under the pointer, reads go on, and a status read since counts
  const st = blob ? lane(feed.cells.find((c) => c.b.promise_hash === blob.promise_hash)?.b ?? blob) : null;
  const vp = blob?.attested_voting_power != null && blob.total_voting_power ? { n: blob.attested_voting_power, of: blob.total_voting_power } : null;
  // no blob on record at all (a network before its first blob): the readout says so rather than wait for one
  const none = feed.loaded && feed.cells.length === 0;

  // every blob Tensile has read over the whole record, by what its reading found: the network's totals, which /v1/market
  // answers in every period from its cached snapshot. An answer without them (an API from before them) shows a dash, as
  // does a stream that failed with nothing on screen, rather than a figure that seems to be loading.
  const market = useApi<{ readings?: { available: number; unavailable: number; not_read: number } }>("/v1/market?window=all", 60000);
  const tot = market.data?.readings;
  const reads = tot ? { ok: tot.available, bad: tot.unavailable, none: tot.not_read } : null;
  const readsOver = !!market.data || !!market.error;
  const read = reads ? reads.ok + reads.bad : 0;
  const avCount = reads && read > 0
    ? <p><b>{int(reads.ok)}</b> of {int(read)} blobs{reads.bad ? <>, {int(reads.bad)} unavailable</> : null}.</p>
    : null;

  const state = feed.error ? "down" : away || !feed.loaded ? "wait" : "live";
  const liveWord = feed.error ? "Not answering" : away ? "Reconnecting" : feed.loaded ? "Live" : "Connecting";
  // the tip names the newest blob from an API that knows to; from one that does not, only the slow read is left
  const liveTitle = feed.error
    ? `The observer API did not answer (${feed.error}); the grid shows the last read.`
    : away ? "This browser is not reaching Tensile right now; the grid shows the last read and fills in once it does."
    : mark
      ? "New blobs come in as their block settles, while this page is open."
      : `New blobs come in every ${FALLBACK_MS / 1000} s while this page is open.`;

  const rows = Array.from({ length: ROWS }, (_, r) => r);
  const mv = shown.move;
  const sl = mv && motion ? slide(mv.n, COLS, paced(MAX_MS, mv.pace)) : null;
  // the glow at the move's pace: the stylesheet's 1.4 s through app v11, less where blocks come faster
  const glowMs = mv ? paced(GLOW_MS, mv.pace) : GLOW_MS;
  return (
    <>
      <div className="rb" data-state={state}>
        <div className="rb-head">
          <h2 className="ov-eyebrow">Recent blobs</h2>
          <span className="rb-live" title={liveTitle}><i className="rb-live-d" aria-hidden="true" />{liveWord}</span>
        </div>
        <div className={`rb-grid${sel ? " rb-pick" : ""}`} ref={gridRef} role="list" aria-label="The newest blobs settled on chain, newest first"
          onPointerEnter={() => setPointerIn(true)}
          onPointerLeave={() => { setPointerIn(false); setSel(null); }}
          onFocus={() => setFocusIn(true)}
          onBlur={(e) => { if (!e.currentTarget.contains(e.relatedTarget as Node)) { setFocusIn(false); setSel(null); } }}>
          {rows.map((r) => (
            <div key={r} className="rb-row" role="presentation">
              <div className="rb-tape" role="presentation">
                {/* the row's places, then the next row's first ten as ghosts, for a move to slide out of view */}
                {Array.from({ length: COLS * 2 }, (_, k) => {
                  const i = r * COLS + k, c = cells[i];
                  const ghost = k >= COLS;
                  if (!c) return ghost ? null : <span key={`p${k}`} className="rb-c rb-empty" aria-hidden="true" />;
                  const fresh = !!sl && mv!.fresh.has(c.b.promise_hash);
                  const enter = sl ? enters(i, sl) : 0;
                  // a place that comes into view late in a fast block glows for what is left of the block, so the
                  // next block's move takes off a glow that is over; 0, the stylesheet's, where 1.4 s fits (2.6 s blocks)
                  const g = fresh ? fitted(glowMs, enter, mv!.pace) : GLOW_MS;
                  return (
                    <Place key={`p${k}`} c={c} i={i} ghost={ghost} onOpen={onOpen}
                      fresh={fresh} enter={enter} glow={g < GLOW_MS ? g : 0} on={sel === c.b.promise_hash}
                      tab={!ghost && i === Math.min(focusAt, cells.length - 1)} onShow={onShow} onKey={walk} onFocusAt={setFocusAt} />
                  );
                })}
              </div>
            </div>
          ))}
        </div>
        {/* two figures under one rule, a full-height line between them: the settlements on record, and how many of
            those Tensile read were available. The first label on two lines; on a phone, where each figure stands
            before its label, on one: the break is not drawn there, and the space after it falls away where it is */}
        <div className="rb-foot">
          <p className="rb-fig">
            {shown.total != null ? <RollNumber value={shown.total} format={int} className="rb-total" /> : <span className="rb-total wait">0,000</span>}
            <span>{shown.total === 1 ? "settlement" : "settlements"}<br className="rb-br" /> on record</span>
          </p>
          <i className="rb-div" aria-hidden="true" />
          <p className="rb-fig">
            {read > 0 ? <span className={`rb-total${reads!.bad === 0 ? " ok" : ""}`}>{pctOf(reads!.ok, read)}</span> : <span className={`rb-total${readsOver ? "" : " wait"}`}>{readsOver ? "—" : "000%"}</span>}
            <span className="rb-avl">available<span className="rb-i"><Info label="Available" solid><p>Of the blobs whose retention window has ended, the share Tensile downloaded in full when it read them, 10 minutes before the window closed.</p>{avCount}</Info></span></span>
          </p>
        </div>
      </div>

      <div className="rb-read">
        <h3 className="rb-read-h" ref={headRef}>
          <span className="ov-eyebrow">{isLatest || !blob ? "Latest blob" : `Blob · ${selAt === 0 ? "newest" : `${nth(selAt + 1)} newest`}`}</span>
          {st && <span className={`rb-st${st.tier === "kept" ? " ok" : st.tier === "hold" || st.tier === "fault" ? " bad" : ""}`} title={st.title}>{st.word}</span>}
          {blob && <Age at={settledAt(blob.settlement_time, blob.settlement_height, came === undefined ? undefined : came + skew)} stamp={blob.settlement_time} skew={skew} />}
        </h3>
        {/* the height as the figure, "Height · time · size" under it; the endorsed share before its bar, the ⅔ a blob
            needs as a bare needle on it (the providers' strip beside it says what the needle is), "Endorsed voting
            power · 48 of 82 validators" under them. The names the lines do not show stay for screen readers */}
        {none ? <p className="rb-none">No blob has settled yet. The first one appears here as it lands.</p> : <dl className="rb-spec" aria-busy={!blob || undefined}>
          <div className="rb-h"><dt>Height</dt><dd><span className={`ov-fig${blob ? "" : " wait"}`}>{blob ? (isLatest ? <RollNumber value={blob.settlement_height} format={int} /> : int(blob.settlement_height)) : "0,000,000"}</span></dd></div>
          <div className="rb-t"><dt className="sr-only">Time</dt><dd>{blob ? whenUTC(blob.settlement_time) : <span className="wait">Sep 00 00:00</span>}</dd></div>
          <div className="rb-size"><dt className="sr-only">Blob size</dt><dd>{blob ? bytes(blob.blob_size) : <span className="wait">00.0 MiB</span>}</dd></div>
          <div className="rb-vp">
            <dt>Endorsed voting power</dt>
            <dd>
              {vp ? pctOf(vp.n, vp.of) : blob ? "—" : <span className="wait">00.00%</span>}
              <span className="rb-meter" aria-hidden="true">
                <span className="rb-bar">{vp && <i style={{ width: `${Math.min(100, Math.max(0, (100 * vp.n) / vp.of))}%` }} />}</span>
                {vp && <span className="rb-q" />}
              </span>
            </dd>
          </div>
          <div className="rb-e"><dt className="sr-only">Endorsements</dt><dd>{blob?.attested_with_rows != null ? <>{int(blob.attested_with_rows)} <span className="ov-of">of {int(blob.validators_with_rows)} validators</span></> : blob ? "—" : <span className="wait">00 of 00</span>}</dd></div>
        </dl>}
        <p className="ov-links">
          {blob ? <Link href={`/blob/?hash=${blob.promise_hash}`}>Blob details <span aria-hidden="true">→</span></Link> : <span className={none ? "rb-nolink" : "wait"} aria-hidden="true">Blob details →</span>}
          <Link href="/blobs/">All blobs <span aria-hidden="true">→</span></Link>
        </p>
      </div>
    </>
  );
}
