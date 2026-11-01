// Pure diff helpers: no DOM, no dependencies, unit-tested with `node --test frontend/tests`.

/** Splits text into lines; a trailing newline does not create an extra empty line. */
export function splitLines(text) {
  if (!text) return [];
  const lines = text.split(/\r\n|\r|\n/);
  if (lines[lines.length - 1] === '') lines.pop();
  return lines;
}

/**
 * Myers O(ND) shortest edit script. Returns ops [{t:'eq'|'del'|'ins', a, b}] in order,
 * or null when more than `maxEdits` edits are needed (caller falls back to a coarse diff).
 */
function myers(a, b, maxEdits) {
  const n = a.length;
  const m = b.length;
  if (n === 0) return b.map((_, j) => ({ t: 'ins', a: -1, b: j }));
  if (m === 0) return a.map((_, i) => ({ t: 'del', a: i, b: -1 }));

  const max = Math.min(n + m, maxEdits);
  const off = max + 1;
  const v = new Int32Array(2 * max + 3);
  const trace = [];
  let found = -1;

  outer: for (let d = 0; d <= max; d++) {
    trace.push(v.slice());
    for (let k = -d; k <= d; k += 2) {
      let x;
      if (k === -d || (k !== d && v[off + k - 1] < v[off + k + 1])) x = v[off + k + 1];
      else x = v[off + k - 1] + 1;
      let y = x - k;
      while (x < n && y < m && a[x] === b[y]) { x++; y++; }
      v[off + k] = x;
      if (x >= n && y >= m) { found = d; break outer; }
    }
  }
  if (found < 0) return null;

  const out = [];
  let x = n;
  let y = m;
  for (let d = found; d >= 0; d--) {
    const vv = trace[d];
    const k = x - y;
    const prevK = (k === -d || (k !== d && vv[off + k - 1] < vv[off + k + 1])) ? k + 1 : k - 1;
    const prevX = vv[off + prevK];
    const prevY = prevX - prevK;
    while (x > prevX && y > prevY) { x--; y--; out.push({ t: 'eq', a: x, b: y }); }
    if (d > 0) {
      if (x === prevX) { y--; out.push({ t: 'ins', a: -1, b: y }); }
      else { x--; out.push({ t: 'del', a: x, b: -1 }); }
    }
  }
  return out.reverse();
}

/**
 * Line diff. Common head/tail are trimmed first, so typical edits are cheap.
 * `coarse` is true when the middle was too different and is reported as one replaced block.
 */
export function diffLines(a, b, { ignoreWhitespace = false, maxEdits = 2000 } = {}) {
  const key = ignoreWhitespace ? (s) => s.replace(/\s+/g, ' ').trim() : (s) => s;
  const ka = a.map(key);
  const kb = b.map(key);
  const n = ka.length;
  const m = kb.length;

  let head = 0;
  while (head < n && head < m && ka[head] === kb[head]) head++;
  let endA = n;
  let endB = m;
  while (endA > head && endB > head && ka[endA - 1] === kb[endB - 1]) { endA--; endB--; }

  const ops = [];
  for (let i = 0; i < head; i++) ops.push({ t: 'eq', a: i, b: i });

  const mid = myers(ka.slice(head, endA), kb.slice(head, endB), maxEdits);
  let coarse = false;
  if (mid) {
    for (const o of mid) ops.push({ t: o.t, a: o.a >= 0 ? o.a + head : -1, b: o.b >= 0 ? o.b + head : -1 });
  } else {
    coarse = true;
    for (let i = head; i < endA; i++) ops.push({ t: 'del', a: i, b: -1 });
    for (let j = head; j < endB; j++) ops.push({ t: 'ins', a: -1, b: j });
  }
  for (let k = 0; k < n - endA; k++) ops.push({ t: 'eq', a: endA + k, b: endB + k });
  return { ops, coarse };
}

/** Groups ops into equal lines and change blocks ({k:'chg', dels:[a idx], inss:[b idx]}). */
export function buildItems(ops) {
  const items = [];
  let i = 0;
  while (i < ops.length) {
    if (ops[i].t === 'eq') {
      items.push({ k: 'eq', a: ops[i].a, b: ops[i].b });
      i++;
      continue;
    }
    const dels = [];
    const inss = [];
    while (i < ops.length && ops[i].t !== 'eq') {
      if (ops[i].t === 'del') dels.push(ops[i].a);
      else inss.push(ops[i].b);
      i++;
    }
    items.push({ k: 'chg', dels, inss });
  }
  return items;
}

/** Collapses long runs of equal lines into {k:'fold', hidden:[...]} keeping `ctx` lines around changes. */
export function foldItems(items, ctx = 3) {
  const out = [];
  let i = 0;
  while (i < items.length) {
    if (items[i].k !== 'eq') { out.push(items[i]); i++; continue; }
    let j = i;
    while (j < items.length && items[j].k === 'eq') j++;
    const run = items.slice(i, j);
    const head = i === 0 ? 0 : ctx;
    const tail = j === items.length ? 0 : ctx;
    if (run.length > head + tail + 1) {
      out.push(...run.slice(0, head));
      out.push({ k: 'fold', hidden: run.slice(head, run.length - tail) });
      out.push(...run.slice(run.length - tail));
    } else {
      out.push(...run);
    }
    i = j;
  }
  return out;
}

export function summarize(ops) {
  let ins = 0;
  let del = 0;
  for (const o of ops) {
    if (o.t === 'ins') ins++;
    else if (o.t === 'del') del++;
  }
  return { ins, del, changes: ins + del };
}

/** Common prefix / suffix lengths of two lines; the middle parts are what actually changed. */
export function intraRange(x, y) {
  const max = Math.min(x.length, y.length);
  let s = 0;
  while (s < max && x[s] === y[s]) s++;
  let t = 0;
  while (t < max - s && x[x.length - 1 - t] === y[y.length - 1 - t]) t++;
  return { s, t };
}
