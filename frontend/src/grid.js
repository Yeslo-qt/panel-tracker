import { ListPanels, OpenPanelFile } from '../wailsjs/go/app/App';
import { STATUS } from './status.js';

const esc = (s) =>
  String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

const RING = ['ring-2', 'ring-sky-400', 'ring-offset-2', 'ring-offset-slate-900'];

// Marker for the state of the files: moving (pending, maybe retrying) or failed.
function fsMarker(p) {
  if (p.fsState === 'failed') {
    return `<span class="absolute bottom-1.5 left-1.5 text-xs text-red-400" title="${esc(`File sync failed: ${p.fsError || 'unknown error'}. Select the panel and press Retry files.`)}">⚠</span>`;
  }
  if (p.fsState === 'pending') {
    const why = p.fsError ? ` (retrying after: ${p.fsError})` : '';
    return `<span class="absolute bottom-1.5 left-1.5 animate-pulse text-xs text-amber-300" title="${esc(`Moving files…${why}`)}">⏳</span>`;
  }
  return '';
}

// Marker for an unfinished e-mail: being sent, or needing attention.
function mailMarker(p) {
  switch (p.dispatch) {
    case 'queued':
    case 'sending':
      return '<span class="absolute bottom-1.5 left-6 animate-pulse text-xs text-violet-300" title="E-mail is being sent…">✉</span>';
    case 'unconfirmed':
      return '<span class="absolute bottom-1.5 left-6 text-xs text-red-400" title="Unconfirmed: check the mailbox, then open Mail log">✉?</span>';
    case 'failed':
      return '<span class="absolute bottom-1.5 left-6 text-xs text-red-400" title="E-mail failed: open Mail log">✉⚠</span>';
    default:
      return '';
  }
}

function cardHtml(p) {
  const s = STATUS[p.status] ?? STATUS.hold;
  const tip = [s.label, p.title, p.note].filter(Boolean).join('\n');
  return `<button data-id="${esc(p.id)}" title="${esc(tip)}"
      class="relative select-none rounded-lg border-2 px-2 py-3 text-left transition hover:brightness-125 ${s.card}">
      <div class="text-lg font-semibold tracking-wide">${esc(p.id)}</div>
      ${p.title ? `<div class="truncate text-[11px] text-slate-300">${esc(p.title)}</div>` : ''}
      <span class="mt-1 inline-block rounded px-1.5 py-0.5 text-[10px] font-semibold ${s.badge}">${s.short}</span>
      ${p.files ? `<span class="absolute right-1.5 top-1 text-[10px] text-slate-300" title="${p.files} file(s)">📎${p.files}</span>` : '<span class="absolute right-1.5 top-1 text-xs text-slate-400" title="No file yet">∅</span>'}
      ${p.manual ? '<span class="absolute bottom-1.5 right-1.5 text-[10px] text-sky-300" title="Created by hand">✎</span>' : ''}
      ${fsMarker(p)}
      ${mailMarker(p)}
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
    root.innerHTML = state.panels.length
      ? state.panels.map(cardHtml).join('')
      : '<p class="col-span-full text-slate-400">No panels yet. Use “+ Add panel”, or drop a drawing into the 00_Inbox folder.</p>';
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

  // applyEvent patches ONE card from a database event (no reload). Returns false when the caller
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
    holder.innerHTML = cardHtml(p).trim();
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
