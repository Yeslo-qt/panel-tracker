import { ListPanels, OpenPanelFile } from '../wailsjs/go/app/App';
import { STATUS } from './status.js';

const esc = (s) =>
  String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

const RING = ['bg-sky-500/5', 'ring-1', 'ring-inset', 'ring-sky-500/50'];

const COLS = 'grid-cols-[6.5rem_minmax(0,1fr)_8.5rem] lg:grid-cols-[6.5rem_minmax(0,1fr)_9rem_4.5rem_8rem]';
const ROW = `group relative grid w-full ${COLS} items-center gap-2 border-b border-zinc-800/70 px-3 py-1.5 text-left transition-colors hover:bg-zinc-900 focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-inset focus-visible:ring-sky-500/60`;

const HEAD = `
  <div class="sticky top-0 z-10 grid ${COLS} items-center gap-2 border-b border-zinc-800 bg-zinc-950/95 px-3 py-1.5 backdrop-blur">
    <span class="label-xs">Panel</span>
    <span class="label-xs">Title</span>
    <span class="label-xs">Status</span>
    <span class="label-xs hidden text-right lg:block">Files</span>
    <span class="label-xs hidden text-right lg:block">Updated</span>
  </div>`;

// Marker for the state of the files: moving (pending, maybe retrying) or failed.
function fsMarker(p) {
  if (p.fsState === 'failed') {
    return `<span class="text-2xs text-red-400" title="${esc(`File sync failed: ${p.fsError || 'unknown error'}. Select the panel and press Retry files.`)}">⚠</span>`;
  }
  if (p.fsState === 'pending') {
    const why = p.fsError ? ` (retrying after: ${p.fsError})` : '';
    return `<span class="animate-pulse text-2xs text-amber-300" title="${esc(`Moving files…${why}`)}">⏳</span>`;
  }
  return '';
}

// Marker for an unfinished e-mail: being sent, or needing attention.
function mailMarker(p) {
  switch (p.dispatch) {
    case 'queued':
    case 'sending':
      return '<span class="animate-pulse text-2xs text-violet-300" title="E-mail is being sent…">✉</span>';
    case 'unconfirmed':
      return '<span class="text-2xs text-red-400" title="Unconfirmed: check the mailbox, then open Mail log">✉?</span>';
    case 'failed':
      return '<span class="text-2xs text-red-400" title="E-mail failed: open Mail log">✉⚠</span>';
    default:
      return '';
  }
}

function whenText(ms) {
  if (!ms) return '';
  return new Date(ms).toLocaleString(undefined, {
    month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit',
  });
}

function rowHtml(p) {
  const s = STATUS[p.status] ?? STATUS.hold;
  const tip = [s.label, p.title, p.note].filter(Boolean).join('\n');
  const when = whenText(p.updatedAt);
  const who = p.updatedBy ? `${p.updatedBy} · ${new Date(p.updatedAt).toLocaleString()}` : 'nobody yet';
  return `<button data-id="${esc(p.id)}" title="${esc(tip)}" class="${ROW}">
      <span class="absolute inset-y-0 left-0 w-0.5 ${s.bar}"></span>
      <span class="flex min-w-0 items-center gap-1.5">
        <span class="truncate font-mono text-xs font-semibold tracking-wide text-zinc-100">${esc(p.id)}</span>
        ${p.manual ? '<span class="text-2xs text-zinc-500" title="Created by hand">✎</span>' : ''}
      </span>
      <span class="flex min-w-0 items-center gap-2">
        <span class="truncate text-xs ${p.title ? 'text-zinc-300' : 'text-zinc-600'}">${esc(p.title || '—')}</span>
        ${p.note ? '<span class="shrink-0 text-2xs text-zinc-600" title="Has a note">●</span>' : ''}
      </span>
      <span class="flex items-center gap-1.5">
        <span class="chip ${s.chip}">${s.short}</span>
      </span>
      <span class="hidden items-center justify-end gap-1.5 lg:flex">
        ${p.files
          ? `<span class="font-mono text-2xs tabular-nums text-zinc-400" title="${p.files} file(s)">${p.files}<span class="text-zinc-600">f</span></span>`
          : '<span class="font-mono text-2xs text-zinc-600" title="No file yet">—</span>'}
        ${fsMarker(p)}${mailMarker(p)}
      </span>
      <span class="hidden truncate text-right font-mono text-2xs tabular-nums text-zinc-600 lg:block" title="${esc(who)}">${esc(when)}</span>
    </button>`;
}

export function createGrid(root, { onSelectionChange, onError }) {
  const state = { panels: [], selected: new Set(), anchor: null, search: '', statuses: new Set(), seq: 0 };

  const notify = () => onSelectionChange(state.selected.size);

  function paintSelection() {
    root.querySelectorAll('[data-id]').forEach((el) => {
      const on = state.selected.has(el.dataset.id);
      RING.forEach((c) => el.classList.toggle(c, on));
    });
  }

  function render() {
    const empty = state.search || state.statuses.size
      ? 'No panels match the current filter.'
      : 'No panels yet. Use “+ Add panel”, or drop a drawing into the 00_Inbox folder.';
    root.innerHTML = HEAD + (state.panels.length
      ? state.panels.map(rowHtml).join('')
      : `<p class="px-3 py-8 text-center text-xs text-zinc-600">${empty}</p>`);
    paintSelection();
  }

  async function reload() {
    const seq = ++state.seq; // drop out-of-order responses while typing in search
    try {
      const panels = await ListPanels(state.search, [...state.statuses]);
      if (seq !== state.seq) return;
      state.panels = panels ?? [];
      const present = new Set(state.panels.map((p) => p.id));
      state.selected = new Set([...state.selected].filter((id) => present.has(id)));
      render();
      notify();
    } catch (e) {
      onError(e);
    }
  }

  function rangeTo(id) {
    const ids = state.panels.map((p) => p.id);
    const a = ids.indexOf(state.anchor);
    const b = ids.indexOf(id);
    if (a < 0 || b < 0) return [id];
    return ids.slice(Math.min(a, b), Math.max(a, b) + 1);
  }

  root.addEventListener('click', (e) => {
    const el = e.target.closest('[data-id]');
    if (!el) return;
    const id = el.dataset.id;
    const multi = e.ctrlKey || e.metaKey;
    if (e.shiftKey && state.anchor) {
      const range = rangeTo(id);
      state.selected = multi ? new Set([...state.selected, ...range]) : new Set(range);
    } else if (multi) {
      state.selected.has(id) ? state.selected.delete(id) : state.selected.add(id);
      state.anchor = id;
    } else {
      state.selected = new Set([id]);
      state.anchor = id;
    }
    paintSelection();
    notify();
  });

  root.addEventListener('dblclick', (e) => {
    const el = e.target.closest('[data-id]');
    if (el) OpenPanelFile(el.dataset.id).catch(onError);
  });

  // applyEvent patches ONE row from a database event (no reload). Returns false when the caller
  // should reload instead (unknown panel, filtered view, created / deleted / resync).
  function applyEvent(ev) {
    if (ev.kind !== 'status_changed' && ev.kind !== 'fs_state') return false;
    const p = state.panels.find((x) => x.id === ev.panelId);
    if (!p) return false;
    if (ev.kind === 'status_changed') {
      if (ev.version <= p.version) return true; // we already know this (or a newer) state
      Object.assign(p, { status: ev.to, version: ev.version, fsState: ev.fsState || 'pending', fsError: '', updatedBy: ev.actor || p.updatedBy });
      if (state.statuses.size && !state.statuses.has(p.status)) return false; // leaves the filtered view
    } else {
      if (ev.version < p.version) return true;
      Object.assign(p, { fsState: ev.fsState, fsError: ev.fsError || '' });
    }
    const el = root.querySelector(`[data-id="${CSS.escape(p.id)}"]`);
    if (!el) return false;
    const holder = document.createElement('div');
    holder.innerHTML = rowHtml(p).trim();
    el.replaceWith(holder.firstElementChild);
    paintSelection();
    return true;
  }

  return {
    reload,
    applyEvent,
    setSearch(v) { state.search = v.trim(); return reload(); },
    setStatuses(set) { state.statuses = new Set(set); return reload(); },
    selectedIds: () => [...state.selected],
    visibleIds: () => state.panels.map((p) => p.id),
    getPanel: (id) => state.panels.find((p) => p.id === id),
    anchorId: () => (state.selected.has(state.anchor) ? state.anchor : [...state.selected][0] ?? null),
    selectAll() { state.selected = new Set(state.panels.map((p) => p.id)); paintSelection(); notify(); },
    selectIds(ids) {
      const present = new Set(state.panels.map((p) => p.id));
      state.selected = new Set(ids.filter((id) => present.has(id)));
      state.anchor = [...state.selected][0] ?? null;
      paintSelection();
      notify();
    },
    clearSelection() { state.selected.clear(); paintSelection(); notify(); },
  };
}
