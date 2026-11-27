import {
  ListPanels, PickCompareFile, PickCompareFolder, CompareFolders, ReadCompareText, GetCompareLimits,
} from '../wailsjs/go/app/App';
import { createTextDiff } from './textdiff.js';

const esc = (s) =>
  String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

function fmtBytes(n) {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}

const KIND_NAME = { image: 'drawings/images', text: 'text or code', folder: 'folders' };
const LABEL = { added: 'Added', removed: 'Removed', modified: 'Modified', same: 'Unchanged' };
const BADGE = {
  added: 'border-emerald-500/30 bg-emerald-400/10 text-emerald-300',
  removed: 'border-red-500/30 bg-red-400/10 text-red-300',
  modified: 'border-amber-500/30 bg-amber-400/10 text-amber-300',
  same: 'border-zinc-700 bg-zinc-800/60 text-zinc-400',
};

const INPUT = 'input';
const BTN = 'btn h-6';

function operandHtml(key, title) {
  return `
    <div data-side="${key}" class="border border-zinc-800 bg-zinc-900/40">
      <div class="flex items-center justify-between gap-2 border-b border-zinc-800 bg-zinc-950/60 px-3 py-2">
        <span class="font-mono text-2xs font-semibold uppercase tracking-widest text-zinc-400">${title}</span>
        <select data-role="type" class="input h-6 w-auto py-0 text-2xs">
          <option value="panel">Panel drawing</option>
          <option value="file">File (text, code, image)</option>
          <option value="folder">Folder / project</option>
          <option value="text">Pasted text</option>
        </select>
      </div>
      <div class="p-3">
        <div data-pane="panel">
          <input data-role="panel" list="cmp-panels" placeholder="Panel number, e.g. N001" autocomplete="off" class="${INPUT} font-mono uppercase">
          <p class="mt-1 text-2xs text-zinc-600">Uses the drawing file tracked for this panel.</p>
        </div>
        <div data-pane="file" class="hidden">
          <div class="flex items-center gap-2"><button data-role="pick-file" class="${BTN}">Choose file…</button><span data-role="file-label" class="truncate font-mono text-2xs text-zinc-400"></span></div>
          <p class="mt-1 text-2xs text-zinc-600">Read-only. Documentation, code, configs, PNG/JPG/SVG drawings.</p>
        </div>
        <div data-pane="folder" class="hidden">
          <div class="flex items-center gap-2"><button data-role="pick-folder" class="${BTN}">Choose folder…</button><span data-role="folder-label" class="truncate font-mono text-2xs text-zinc-400"></span></div>
          <p class="mt-1 text-2xs text-zinc-600">Compares whole projects file by file (build folders and .git are skipped).</p>
        </div>
        <div data-pane="text" class="hidden">
          <input data-role="label" placeholder="Label (optional)" class="${INPUT} mb-2">
          <textarea data-role="text" rows="10" spellcheck="false" placeholder="Paste documentation, code, notes…" class="${INPUT} font-mono text-xs"></textarea>
          <p data-role="count" class="mt-1 font-mono text-2xs text-zinc-600"></p>
        </div>
      </div>
    </div>`;
}

/** Compare workspace: two free-form sides, viewer chosen by what the sides are. Strictly read-only. */
export function createCompare({ root, overlay, toast, fail }) {
  root.innerHTML = `
    <p class="mb-3 max-w-4xl text-xs leading-relaxed text-zinc-500">Compare anything, read-only: two drawings, two text files or pasted snippets (documentation, code), or two whole project folders. Nothing you pick is ever changed.</p>
    <div class="grid gap-3 lg:grid-cols-2">${operandHtml('a', 'A · base')}${operandHtml('b', 'B · compared')}</div>
    <div class="mt-3 flex flex-wrap items-center gap-2">
      <button data-r="run" class="btn btn-primary h-7">Compare <span class="font-mono text-2xs text-sky-400/60">Ctrl+Enter</span></button>
      <button data-r="swap" class="${BTN}">⇄ Swap sides</button>
    </div>
    <div class="mt-4">
      <div data-r="folder" class="mb-3 hidden"></div>
      <div data-r="textdiff"></div>
    </div>
    <datalist id="cmp-panels"></datalist>`;

  const q = (name) => root.querySelector(`[data-r="${name}"]`);
  const textDiff = createTextDiff(q('textdiff'));
  const folderBox = q('folder');
  let limits = { maxTextBytes: 2 * 1024 * 1024 };
  GetCompareLimits().then((l) => { limits = l; }).catch(() => {});

  const blank = () => ({ type: 'panel', panel: '', file: null, folder: null, text: '', label: '' });
  const sides = { a: blank(), b: blank() };
  const ui = {};
  for (const k of ['a', 'b']) {
    const box = root.querySelector(`[data-side="${k}"]`);
    const r = (role) => box.querySelector(`[data-role="${role}"]`);
    ui[k] = {
      type: r('type'), panel: r('panel'), fileLabel: r('file-label'), folderLabel: r('folder-label'),
      label: r('label'), text: r('text'), count: r('count'), panes: [...box.querySelectorAll('[data-pane]')],
    };
    ui[k].type.addEventListener('change', () => { sides[k].type = ui[k].type.value; syncUi(k); });
    ui[k].panel.addEventListener('input', () => { sides[k].panel = ui[k].panel.value; });
    ui[k].label.addEventListener('input', () => { sides[k].label = ui[k].label.value; });
    ui[k].text.addEventListener('input', () => { sides[k].text = ui[k].text.value; updateCount(k); });
    r('pick-file').addEventListener('click', async () => {
      try { const h = await PickCompareFile(); if (h) { sides[k].file = h; syncUi(k); } } catch (e) { fail(e); }
    });
    r('pick-folder').addEventListener('click', async () => {
      try { const h = await PickCompareFolder(); if (h) { sides[k].folder = h; syncUi(k); } } catch (e) { fail(e); }
    });
  }

  function updateCount(k) {
    const bytes = new TextEncoder().encode(sides[k].text).length;
    const over = bytes > limits.maxTextBytes;
    ui[k].count.textContent = `${fmtBytes(bytes)} of ${fmtBytes(limits.maxTextBytes)} allowed`;
    ui[k].count.className = `mt-1 font-mono text-2xs ${over ? 'text-red-400' : 'text-zinc-600'}`;
  }

  function syncUi(k) {
    const s = sides[k];
    const u = ui[k];
    u.type.value = s.type;
    u.panes.forEach((p) => p.classList.toggle('hidden', p.dataset.pane !== s.type));
    u.panel.value = s.panel;
    u.fileLabel.textContent = s.file ? `${s.file.name} · ${fmtBytes(s.file.size)}` : 'No file chosen';
    u.folderLabel.textContent = s.folder ? s.folder.path : 'No folder chosen';
    u.label.value = s.label;
    u.text.value = s.text;
    updateCount(k);
  }
  syncUi('a');
  syncUi('b');

  // ── describing a side ──
  async function resolveSide(s, name) {
    switch (s.type) {
      case 'panel': {
        const id = s.panel.trim().toUpperCase();
        if (!id) throw new Error(`${name}: enter a panel number`);
        return { kind: 'image', label: id, item: { id: `panel:${id}`, label: id, url: `/drawing/${encodeURIComponent(id)}` } };
      }
      case 'file': {
        const h = s.file;
        if (!h) throw new Error(`${name}: choose a file`);
        if (h.content === 'image') {
          return { kind: 'image', label: h.name, item: { id: `file:${h.id}`, label: h.name, url: `/compare/${h.id}` } };
        }
        const t = await ReadCompareText(h.id, '');
        return { kind: 'text', label: h.name, text: t.text };
      }
      case 'folder': {
        if (!s.folder) throw new Error(`${name}: choose a folder`);
        return { kind: 'folder', label: s.folder.name, handle: s.folder };
      }
      case 'text': {
        const bytes = new TextEncoder().encode(s.text).length;
        if (bytes > limits.maxTextBytes) {
          throw new Error(`${name}: pasted text is ${fmtBytes(bytes)}, the limit is ${fmtBytes(limits.maxTextBytes)}`);
        }
        return { kind: 'text', label: s.label.trim() || `Pasted text ${name}`, text: s.text };
      }
      default:
        throw new Error('Unknown selection type');
    }
  }

  function showTextDiff(labelA, labelB, textA, textB) {
    textDiff.show({ labelA, labelB, textA, textB });
    q('textdiff').scrollIntoView({ block: 'nearest' });
  }

  // ── folder comparison ──
  const fstate = { diff: null, A: null, B: null, filter: new Set(['added', 'removed', 'modified']), visible: [], cursor: -1 };

  function sizeText(e) {
    if (e.status === 'added') return fmtBytes(e.sizeB);
    if (e.status === 'removed') return fmtBytes(e.sizeA);
    return e.sizeA === e.sizeB ? fmtBytes(e.sizeA) : `${fmtBytes(e.sizeA)} → ${fmtBytes(e.sizeB)}`;
  }

  function renderFolder() {
    const d = fstate.diff;
    folderBox.classList.remove('hidden');
    folderBox.innerHTML = `
      <div class="mb-2 flex flex-wrap items-center gap-3 text-xs">
        <span class="font-mono text-2xs font-semibold uppercase tracking-wider text-zinc-300">${esc(fstate.A.name)} ↔ ${esc(fstate.B.name)}</span>
        <span class="font-mono text-2xs tabular-nums text-zinc-500">${d.added} added · ${d.removed} removed · ${d.modified} modified · ${d.same} unchanged</span>
        <span class="ml-auto flex flex-wrap gap-3 text-2xs text-zinc-400">
          ${Object.keys(LABEL).map((k) => `<label class="flex items-center gap-1"><input type="checkbox" data-filter="${k}" class="h-3 w-3 rounded-sm border-zinc-600 bg-zinc-900 accent-sky-500" ${fstate.filter.has(k) ? 'checked' : ''}> ${LABEL[k]}</label>`).join('')}
        </span>
      </div>
      <div class="max-h-[40vh] overflow-auto border border-zinc-800">
        <table class="w-full text-left text-xs"><tbody data-r="rows"></tbody></table>
      </div>
      <p class="mt-1 text-2xs text-zinc-600">Click a file to compare it. ] and [ jump to the next and previous file.</p>`;
    paintRows();
  }

  function paintRows() {
    fstate.visible = fstate.diff.entries.filter((e) => fstate.filter.has(e.status));
    const body = folderBox.querySelector('[data-r="rows"]');
    body.innerHTML = fstate.visible.length
      ? fstate.visible.map((e, i) => `
        <tr data-i="${i}" class="cursor-pointer border-b border-zinc-800/70 hover:bg-zinc-900 ${i === fstate.cursor ? 'bg-zinc-900' : ''}">
          <td class="w-24 px-2 py-1"><span class="chip ${BADGE[e.status]}">${LABEL[e.status]}</span></td>
          <td class="px-2 py-1 font-mono text-2xs text-zinc-300">${esc(e.path)}</td>
          <td class="whitespace-nowrap px-2 py-1 text-right font-mono text-2xs tabular-nums text-zinc-500">${esc(sizeText(e))}</td>
        </tr>`).join('')
      : '<tr><td class="px-3 py-4 text-xs text-zinc-500">No files match the filters.</td></tr>';
  }

  folderBox.addEventListener('change', (e) => {
    const cb = e.target.closest('[data-filter]');
    if (!cb) return;
    if (cb.checked) fstate.filter.add(cb.dataset.filter); else fstate.filter.delete(cb.dataset.filter);
    fstate.cursor = -1;
    paintRows();
  });
  folderBox.addEventListener('click', (e) => {
    const tr = e.target.closest('tr[data-i]');
    if (!tr) return;
    selectRow(Number(tr.dataset.i));
  });

  function selectRow(i) {
    fstate.cursor = i;
    paintRows();
    const row = folderBox.querySelector(`tr[data-i="${i}"]`);
    if (row) row.scrollIntoView({ block: 'nearest' });
    openEntry(fstate.visible[i]);
  }

  function stepFile(dir) {
    const n = fstate.visible.length;
    if (!fstate.diff || !n) return false;
    selectRow(fstate.cursor < 0 ? (dir > 0 ? 0 : n - 1) : (fstate.cursor + dir + n) % n);
    return true;
  }

  async function openEntry(e) {
    const { A, B } = fstate;
    if (e.kind === 'image') {
      if (e.status === 'added' || e.status === 'removed') {
        toast(`${e.path} exists only in ${e.status === 'added' ? 'B' : 'A'}`, 'info');
        return;
      }
      const item = (side, h) => ({
        id: `f:${h.id}:${e.path}`, label: `${side}: ${e.path}`, url: `/compare/${h.id}?p=${encodeURIComponent(e.path)}`,
      });
      overlay.open(item('A', A), [item('B', B)]);
      return;
    }
    try {
      const [ta, tb] = await Promise.all([
        e.status === 'added' ? { text: '' } : ReadCompareText(A.id, e.path),
        e.status === 'removed' ? { text: '' } : ReadCompareText(B.id, e.path),
      ]);
      showTextDiff(`A: ${e.path}`, `B: ${e.path}`, ta.text, tb.text);
    } catch (err) {
      textDiff.hide();
      fail(err);
    }
  }

  async function runFolders(A, B) {
    const diff = await CompareFolders(A.handle.id, B.handle.id);
    Object.assign(fstate, { diff, A: A.handle, B: B.handle, cursor: -1 });
    textDiff.hide();
    renderFolder();
    if (!diff.entries.length) toast('Both folders are empty', 'info');
    else if (!diff.added && !diff.removed && !diff.modified) toast('The folders are identical', 'ok');
  }

  // ── run ──
  async function run() {
    try {
      const A = await resolveSide(sides.a, 'A');
      const B = await resolveSide(sides.b, 'B');
      if (A.kind !== B.kind) {
        throw new Error(`Cannot compare ${KIND_NAME[A.kind]} (A) with ${KIND_NAME[B.kind]} (B). Pick two of the same kind: drawings or images, text or code, or folders.`);
      }
      folderBox.classList.add('hidden');
      fstate.diff = null;
      textDiff.hide();
      if (A.kind === 'image') {
        if (!overlay.open(A.item, [B.item])) throw new Error('Pick two different drawings');
      } else if (A.kind === 'text') {
        showTextDiff(A.label, B.label, A.text, B.text);
      } else {
        await runFolders(A, B);
      }
    } catch (err) {
      fail(err);
    }
  }

  function swap() {
    [sides.a, sides.b] = [sides.b, sides.a];
    syncUi('a');
    syncUi('b');
  }

  q('run').addEventListener('click', run);
  q('swap').addEventListener('click', swap);

  return {
    run,
    async onShow() {
      try {
        const list = (await ListPanels('', [])) ?? [];
        root.querySelector('#cmp-panels').innerHTML =
          list.map((p) => `<option value="${esc(p.id)}"></option>`).join('');
      } catch (e) { fail(e); }
    },
    /** Returns true when the key was used. */
    handleKey(e) {
      if (e.key === ']') return stepFile(1);
      if (e.key === '[') return stepFile(-1);
      if (e.key === 'n' || e.key === 'N') return textDiff.step(1);
      if (e.key === 'p' || e.key === 'P') return textDiff.step(-1);
      return false;
    },
  };
}
