import { splitLines, diffLines, buildItems, foldItems, summarize, intraRange } from './diffcore.js';

const CONTEXT = 3;
const MAX_ROWS = 20000;   // hard cap on rendered rows
const SMALL_LINE = 3000;  // longer lines skip intra-line highlighting

function el(tag, cls = '', text) {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text !== undefined) n.textContent = text;
  return n;
}

// Always textContent / text nodes: compared content is never parsed as HTML.
function textCell(text, cls, range) {
  const td = el('td', cls);
  if (!range || text.length > SMALL_LINE || text.length - range.t <= range.s) {
    td.textContent = text;
    return td;
  }
  const end = text.length - range.t;
  const mark = document.createElement('mark');
  mark.textContent = text.slice(range.s, end);
  td.append(document.createTextNode(text.slice(0, range.s)), mark, document.createTextNode(text.slice(end)));
  return td;
}

const num = (i) => (i >= 0 ? String(i + 1) : '');

function splitRow(cur, ai, bi, changed, range) {
  const tr = document.createElement('tr');
  const hasA = ai >= 0;
  const hasB = bi >= 0;
  const clsA = !changed ? '' : hasA ? 'td-del' : 'td-empty';
  const clsB = !changed ? '' : hasB ? 'td-ins' : 'td-empty';
  tr.append(
    el('td', `td-ln ${clsA}`, num(ai)),
    textCell(hasA ? cur.a[ai] : '', `td-txt ${clsA}`, hasA ? range : null),
    el('td', `td-ln ${clsB}`, num(bi)),
    textCell(hasB ? cur.b[bi] : '', `td-txt ${clsB}`, hasB ? range : null),
  );
  return tr;
}

function unifiedRow(cur, ai, bi, sign, range) {
  const tr = document.createElement('tr');
  const cls = sign === '-' ? 'td-del' : sign === '+' ? 'td-ins' : '';
  const text = sign === '+' ? cur.b[bi] : cur.a[ai];
  tr.append(
    el('td', `td-ln ${cls}`, num(ai)),
    el('td', `td-ln ${cls}`, num(bi)),
    el('td', `td-sign ${cls}`, sign === ' ' ? '' : sign),
    textCell(text, `td-txt ${cls}`, range),
  );
  return tr;
}

function itemRows(cur, item, layout) {
  if (item.k === 'eq') {
    return [layout === 'split' ? splitRow(cur, item.a, item.b, false, null) : unifiedRow(cur, item.a, item.b, ' ', null)];
  }
  const { dels, inss } = item;
  const rows = [];
  if (layout === 'split') {
    const n = Math.max(dels.length, inss.length);
    for (let r = 0; r < n; r++) {
      const ai = r < dels.length ? dels[r] : -1;
      const bi = r < inss.length ? inss[r] : -1;
      const range = ai >= 0 && bi >= 0 ? intraRange(cur.a[ai], cur.b[bi]) : null;
      rows.push(splitRow(cur, ai, bi, true, range));
    }
  } else {
    dels.forEach((ai, r) => {
      const bj = r < inss.length ? inss[r] : -1;
      rows.push(unifiedRow(cur, ai, -1, '-', bj >= 0 ? intraRange(cur.a[ai], cur.b[bj]) : null));
    });
    inss.forEach((bi, r) => {
      const aj = r < dels.length ? dels[r] : -1;
      rows.push(unifiedRow(cur, -1, bi, '+', aj >= 0 ? intraRange(cur.a[aj], cur.b[bi]) : null));
    });
  }
  if (rows.length) rows[0].dataset.diff = '1';
  return rows;
}

function foldRow(cur, item, layout) {
  const tr = el('tr', 'td-fold');
  const td = el('td', '', `⋯ ${item.hidden.length} unchanged lines (click to expand)`);
  td.colSpan = 4;
  tr.append(td);
  tr.addEventListener('click', () => {
    const frag = document.createDocumentFragment();
    for (const h of item.hidden) frag.append(...itemRows(cur, h, layout));
    tr.replaceWith(frag);
  });
  return tr;
}

/** Mounts a text diff viewer into `root` (hidden until show() is called). */
export function createTextDiff(root) {
  root.classList.add('hidden');
  root.innerHTML = `
    <div class="mb-2 flex flex-wrap items-center gap-2 border-b border-zinc-800 pb-2">
      <span data-r="title" class="font-mono text-2xs font-semibold uppercase tracking-wider text-zinc-300"></span>
      <span data-r="stats" class="font-mono text-2xs tabular-nums text-zinc-500"></span>
      <span class="ml-auto flex flex-wrap items-center gap-2">
        <label class="flex items-center gap-1 text-2xs text-zinc-400"><input type="checkbox" data-r="ws" class="h-3 w-3 rounded-sm border-zinc-600 bg-zinc-900 accent-sky-500"> Ignore whitespace</label>
        <select data-r="layout" class="input h-6 w-auto py-0 text-2xs">
          <option value="split">Side by side</option>
          <option value="unified">Unified</option>
        </select>
        <button data-r="prev" class="btn h-6 px-1.5 text-2xs">◀ Prev <span class="text-zinc-600">P</span></button>
        <button data-r="next" class="btn h-6 px-1.5 text-2xs">Next <span class="text-zinc-600">N</span> ▶</button>
      </span>
    </div>
    <div data-r="notice" class="mb-2 hidden border border-amber-500/30 bg-amber-400/10 px-2 py-1 text-2xs text-amber-300"></div>
    <div data-r="scroll" class="td-wrap overflow-auto border border-zinc-800 bg-zinc-950" style="max-height:70vh"></div>`;

  const q = (name) => root.querySelector(`[data-r="${name}"]`);
  const ui = {
    title: q('title'), stats: q('stats'), ws: q('ws'), layout: q('layout'),
    prev: q('prev'), next: q('next'), notice: q('notice'), scroll: q('scroll'),
  };
  let cur = null;
  let diffRows = [];
  let cursor = -1;

  function notice(text) {
    ui.notice.textContent = text;
    ui.notice.classList.toggle('hidden', !text);
  }

  function paint() {
    if (!cur) return;
    const layout = ui.layout.value;
    const res = diffLines(cur.a, cur.b, { ignoreWhitespace: ui.ws.checked });
    const sum = summarize(res.ops);
    const items = buildItems(res.ops);
    const hunks = items.filter((i) => i.k === 'chg').length;

    ui.title.textContent = `${cur.labelA}  ↔  ${cur.labelB}`;
    ui.stats.textContent = sum.changes === 0
      ? 'no differences'
      : `+${sum.ins} −${sum.del} · ${hunks} change block${hunks === 1 ? '' : 's'}`;
    ui.scroll.replaceChildren();
    diffRows = [];
    cursor = -1;

    if (sum.changes === 0) {
      notice('');
      const empty = cur.a.length === 0 && cur.b.length === 0;
      ui.scroll.append(el('div', 'p-4 text-xs text-zinc-400',
        empty ? 'Both sides are empty.' : ui.ws.checked ? 'No differences (whitespace ignored).' : 'The two sides are identical.'));
      return;
    }

    const table = el('table', 'td-table');
    const cg = document.createElement('colgroup');
    const widths = layout === 'split' ? ['3.5rem', '', '3.5rem', ''] : ['3.5rem', '3.5rem', '1.25rem', ''];
    for (const w of widths) {
      const c = document.createElement('col');
      if (w) c.style.width = w;
      cg.append(c);
    }
    table.append(cg);
    if (layout === 'split') {
      const head = el('thead');
      const tr = el('tr');
      tr.append(el('th', 'td-head'), el('th', 'td-head', cur.labelA), el('th', 'td-head'), el('th', 'td-head', cur.labelB));
      head.append(tr);
      table.append(head);
    }
    const body = el('tbody');
    let rows = 0;
    let truncated = false;
    const frag = document.createDocumentFragment();
    for (const item of foldItems(items, CONTEXT)) {
      if (rows >= MAX_ROWS) { truncated = true; break; }
      if (item.k === 'fold') { frag.append(foldRow(cur, item, layout)); rows++; continue; }
      const trs = itemRows(cur, item, layout);
      frag.append(...trs);
      rows += trs.length;
    }
    body.append(frag);
    table.append(body);
    ui.scroll.append(table);
    diffRows = [...body.querySelectorAll('tr[data-diff]')];

    const msgs = [];
    if (res.coarse) msgs.push('The sides differ too much for a precise diff; the changed region is shown as one replaced block.');
    if (truncated) msgs.push(`Output truncated after ${MAX_ROWS} rows. Compare smaller parts to see the rest.`);
    notice(msgs.join(' '));
  }

  function step(dir) {
    if (!diffRows.length) return false;
    cursor = cursor < 0 ? (dir > 0 ? 0 : diffRows.length - 1) : (cursor + dir + diffRows.length) % diffRows.length;
    diffRows.forEach((r) => r.classList.remove('td-current'));
    const row = diffRows[cursor];
    row.classList.add('td-current');
    row.scrollIntoView({ block: 'center' });
    return true;
  }

  ui.ws.addEventListener('change', paint);
  ui.layout.addEventListener('change', paint);
  ui.prev.addEventListener('click', () => step(-1));
  ui.next.addEventListener('click', () => step(1));

  return {
    show({ labelA, labelB, textA, textB }) {
      cur = { labelA, labelB, a: splitLines(textA), b: splitLines(textB) };
      root.classList.remove('hidden');
      paint();
    },
    hide() { cur = null; root.classList.add('hidden'); },
    step,
    isVisible: () => !root.classList.contains('hidden'),
  };
}
