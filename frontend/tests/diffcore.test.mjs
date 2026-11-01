import test from 'node:test';
import assert from 'node:assert/strict';
import { splitLines, diffLines, buildItems, foldItems, summarize, intraRange } from '../src/diffcore.js';

function lcs(a, b) {
  const dp = Array.from({ length: a.length + 1 }, () => new Array(b.length + 1).fill(0));
  for (let i = 1; i <= a.length; i++) {
    for (let j = 1; j <= b.length; j++) {
      dp[i][j] = a[i - 1] === b[j - 1] ? dp[i - 1][j - 1] + 1 : Math.max(dp[i - 1][j], dp[i][j - 1]);
    }
  }
  return dp[a.length][b.length];
}

// Rebuilds both sides from the ops and checks they match the inputs.
function check(a, b, opts = {}) {
  const { ops, coarse } = diffLines(a, b, opts);
  const ra = [];
  const rb = [];
  for (const o of ops) {
    if (o.t === 'eq') { ra.push(a[o.a]); rb.push(b[o.b]); }
    else if (o.t === 'del') ra.push(a[o.a]);
    else rb.push(b[o.b]);
  }
  assert.deepEqual(ra, a);
  assert.deepEqual(rb, b);
  return { ops, coarse };
}

test('splitLines handles trailing newlines and CRLF', () => {
  assert.deepEqual(splitLines(''), []);
  assert.deepEqual(splitLines('a\n'), ['a']);
  assert.deepEqual(splitLines('a\r\nb'), ['a', 'b']);
  assert.deepEqual(splitLines('\n'), ['']);
});

test('identical, empty and one-sided inputs', () => {
  assert.equal(summarize(check(['a', 'b'], ['a', 'b']).ops).changes, 0);
  assert.equal(summarize(check([], []).ops).changes, 0);
  assert.equal(summarize(check([], ['x', 'y']).ops).ins, 2);
  assert.equal(summarize(check(['x', 'y'], []).ops).del, 2);
});

test('simple replace produces one del and one ins', () => {
  const s = summarize(check(['a', 'b', 'c'], ['a', 'X', 'c']).ops);
  assert.deepEqual([s.del, s.ins], [1, 1]);
});

test('fuzz: ops rebuild both sides and the script is minimal', () => {
  let seed = 12345;
  const rnd = () => (seed = (seed * 1103515245 + 12345) & 0x7fffffff) / 0x7fffffff;
  for (let round = 0; round < 400; round++) {
    const alpha = 2 + Math.floor(rnd() * 4);
    const mk = () => Array.from({ length: Math.floor(rnd() * 25) }, () => String.fromCharCode(97 + Math.floor(rnd() * alpha)));
    const a = mk();
    const b = mk();
    const { ops, coarse } = check(a, b);
    assert.equal(coarse, false);
    const s = summarize(ops);
    assert.equal(s.del + s.ins, a.length + b.length - 2 * lcs(a, b));
  }
});

test('ignoreWhitespace treats whitespace-only edits as equal', () => {
  const r = check(['a  b', 'c'], ['a b', ' c '], { ignoreWhitespace: true });
  assert.equal(summarize(r.ops).changes, 0);
});

test('falls back to a coarse diff when too many edits are needed', () => {
  const a = Array.from({ length: 300 }, (_, i) => `a${i}`);
  const b = Array.from({ length: 300 }, (_, i) => `b${i}`);
  const r = check(a, b, { maxEdits: 50 });
  assert.equal(r.coarse, true);
  assert.equal(summarize(r.ops).changes, 600);
});

test('large files with a few edits stay fast and precise', () => {
  const a = Array.from({ length: 20000 }, (_, i) => `line ${i}`);
  const b = a.slice();
  b[5000] = 'changed';
  b.splice(12000, 0, 'inserted');
  const t0 = Date.now();
  const r = check(a, b);
  assert.equal(r.coarse, false);
  assert.deepEqual([summarize(r.ops).del, summarize(r.ops).ins], [1, 2]);
  assert.ok(Date.now() - t0 < 2000);
});

test('buildItems groups changes and foldItems collapses unchanged runs', () => {
  const a = Array.from({ length: 30 }, (_, i) => `l${i}`);
  const b = a.slice();
  b[15] = 'X';
  const items = buildItems(check(a, b).ops);
  assert.equal(items.filter((i) => i.k === 'chg').length, 1);
  const folded = foldItems(items, 3);
  const folds = folded.filter((i) => i.k === 'fold');
  assert.equal(folds.length, 2);
  assert.equal(folds[0].hidden.length, 15 - 3);
  assert.equal(folds[1].hidden.length, 30 - 16 - 3);
});

test('intraRange finds the changed middle', () => {
  assert.deepEqual(intraRange('hello world', 'hello brave world'), { s: 6, t: 5 });
  assert.deepEqual(intraRange('abc', 'abc'), { s: 3, t: 0 });
});
