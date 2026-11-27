import './style.css';
import {
  GetProgress, ChangeStatus, CurrentUser, TeklaSync, TeklaClear, TeklaReadGroups,
  GetHistory, GetDailyStats, CreatePanel, UpdatePanel, DeletePanels, PickAttachFile, AttachFile, RetryFileSync, GetMailInfo,
} from '../wailsjs/go/app/App';
import { EventsOn } from '../wailsjs/runtime/runtime';
import { STATUS, STATUS_ORDER } from './status.js';
import { createGrid } from './grid.js';
import { createOverlay } from './overlay.js';
import { createCompare } from './compare.js';
import { createMail } from './mail.js';
import { confirmDialog, panelDialog } from './dialogs.js';
import { createSettings } from './settings.js';
import { toast } from './toast.js';

const $ = (id) => document.getElementById(id);
const esc = (s) =>
  String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const fail = (e) => toast(String(e?.message ?? e), 'error');
let me = ''; // name of the current user, to tell our own changes from other people's

const overlay = createOverlay();
const grid = createGrid($('grid'), {
  onSelectionChange: (n) => { $('selection-count').textContent = `${n} selected`; },
  onError: fail,
});
const mail = createMail({ toast, fail });
const settings = createSettings({ toast, fail });
let mailInfo = { enabled: false, requiresMail: false };
const compare = createCompare({ root: $('view-compare'), overlay, toast, fail });

// ── Static UI built from the status table ──
$('status-actions').innerHTML = STATUS_ORDER.map((st) =>
  `<button data-status="${st}" title="${STATUS[st].label}" class="btn h-6 px-2 text-2xs uppercase tracking-wide ${STATUS[st].action}">${STATUS[st].short}</button>`).join('');

const activeFilters = new Set();
$('filters').innerHTML = STATUS_ORDER.map((st) =>
  `<button data-filter="${st}" aria-pressed="false" class="flex items-center gap-2 rounded-sm border border-transparent px-2 py-1 text-left text-xs text-zinc-400 transition-colors hover:bg-zinc-900 hover:text-zinc-200">
     <span class="h-2 w-2 shrink-0 rounded-sm ${STATUS[st].dot}"></span>
     <span class="truncate">${STATUS[st].label}</span>
   </button>`).join('');

// ── Progress ──
async function refreshProgress() {
  try {
    const p = await GetProgress();
    $('progress-bar').style.width = `${p.percent}%`;
    $('progress-text').textContent = `${p.percent}% · ${p.sent}/${p.total}`;
    $('progress-text').title = `Sent to client: ${p.percent}% (${p.sent} of ${p.total})`;
  } catch (e) { fail(e); }
}
const reloadAll = () => Promise.all([grid.reload(), refreshProgress()]);

// ── Filters / search ──
let searchTimer;
$('search').addEventListener('input', (e) => {
  clearTimeout(searchTimer);
  searchTimer = setTimeout(() => grid.setSearch(e.target.value), 150);
});
$('filters').addEventListener('click', (e) => {
  const btn = e.target.closest('[data-filter]');
  if (!btn) return;
  const st = btn.dataset.filter;
  activeFilters.has(st) ? activeFilters.delete(st) : activeFilters.add(st);
  const on = activeFilters.has(st);
  btn.classList.toggle('bg-zinc-900', on);
  btn.classList.toggle('border-zinc-800', on);
  btn.classList.toggle('text-zinc-100', on);
  btn.classList.toggle('border-transparent', !on);
  btn.classList.toggle('text-zinc-400', !on);
  btn.setAttribute('aria-pressed', String(on));
  grid.setStatuses(activeFilters);
});

// ── Status changes ──
$('status-actions').addEventListener('click', async (e) => {
  const btn = e.target.closest('[data-status]');
  if (!btn) return;
  const ids = grid.selectedIds();
  if (!ids.length) return toast('Select at least one panel', 'warn');
  if (btn.dataset.status === 'sent_to_client' && mailInfo.requiresMail) { // Sent is reached by e-mailing, not by a click
    mail.openSend(ids);
    return;
  }
  try {
    const res = await ChangeStatus(ids, btn.dataset.status);
    toast(`${(res.changes ?? []).length} panel(s) → ${STATUS[btn.dataset.status].label}`, 'ok');
    (res.warnings ?? []).forEach((w) => toast(w, 'warn', true));
    await reloadAll();
  } catch (err) { fail(err); }
});

// ── Own panels: add / edit / delete ──
async function addPanel() {
  let created = null;
  const saved = await panelDialog({
    mode: 'create',
    submit: async (v) => {
      if (!created) created = await CreatePanel(v.id, v.title, v.note, v.status);
      if (v.file) await AttachFile(created.panel.id, v.file.id); // a retry after a failed attach never creates twice
    },
  });
  if (!saved || !created) return;
  await reloadAll();
  grid.selectIds([created.panel.id]);
  toast(`Panel ${created.panel.id} added`, 'ok');
  if (created.warning) toast(created.warning, 'warn', true);
}

async function editPanel() {
  const id = grid.anchorId();
  if (!id) return toast('Select a panel to edit', 'warn');
  const panel = grid.getPanel(id);
  if (!panel) return;
  const saved = await panelDialog({
    mode: 'edit',
    panel,
    submit: (v) => UpdatePanel(panel.id, v.title, v.note),
  });
  if (!saved) return;
  await reloadAll();
  toast(`Panel ${id} updated`, 'ok');
}

async function attachFile() {
  const id = grid.anchorId();
  if (!id) return toast('Select a panel first', 'warn');
  try {
    const h = await PickAttachFile();
    if (!h) return; // cancelled
    const name = await AttachFile(id, h.id);
    await reloadAll();
    toast(`Added to ${id}: ${name.replace(/^@[^@]*@/, '')}`, 'ok');
  } catch (err) { fail(err); }
}

async function deletePanels() {
  const ids = grid.selectedIds();
  if (!ids.length) return toast('Select at least one panel', 'warn');
  const ok = await confirmDialog({
    title: ids.length === 1 ? `Delete panel ${ids[0]}?` : `Delete ${ids.length} panels?`,
    message: 'The panel is removed from the tracker. Its files are moved to the 99_Trash folder, not erased. History is kept.\nPanels in “Locked / Hold” need one more confirmation.',
    okLabel: 'Delete',
    danger: true,
  });
  if (!ok) return;
  try {
    const first = await DeletePanels(ids, false);
    let deleted = first.deleted ?? [];
    const warnings = [...(first.warnings ?? [])];
    const blocked = first.blocked ?? [];
    if (blocked.length) {
      const shown = blocked.slice(0, 10).join(', ') + (blocked.length > 10 ? ` … +${blocked.length - 10}` : '');
      const again = await confirmDialog({
        title: `${blocked.length} panel(s) are Locked / Hold`,
        message: `${shown}\n\nThese panels were put on hold on purpose. Delete them anyway?`,
        okLabel: 'Delete anyway',
        danger: true,
      });
      if (again) {
        const second = await DeletePanels(blocked, true);
        deleted = deleted.concat(second.deleted ?? []);
        warnings.push(...(second.warnings ?? []));
      } else {
        toast(`Kept: ${shown}`, 'info');
      }
    }
    if (deleted.length) toast(`Deleted ${deleted.length} panel(s)`, 'ok');
    warnings.forEach((w) => toast(w, 'warn', true));
    grid.clearSelection();
    await reloadAll();
  } catch (err) { fail(err); }
}

$('btn-add').addEventListener('click', addPanel);
$('btn-edit').addEventListener('click', editPanel);
$('btn-attach').addEventListener('click', attachFile);
$('btn-send').addEventListener('click', () => {
  const ids = grid.selectedIds();
  if (!ids.length) return toast('Select at least one panel', 'warn');
  mail.openSend(ids);
});
$('btn-maillog').addEventListener('click', () => mail.openLog(grid.anchorId() ?? ''));
$('btn-retry').addEventListener('click', async () => {
  const ids = grid.selectedIds();
  if (!ids.length) return toast('Select at least one panel', 'warn');
  try {
    const n = await RetryFileSync(ids);
    toast(`File sync queued again for ${n} panel(s)`, 'ok');
  } catch (err) { fail(err); }
});
$('btn-delete').addEventListener('click', deletePanels);

// ── Tekla ──
async function teklaCall(fn, label) {
  const ids = grid.selectedIds();
  if (!ids.length) return toast('Select at least one panel', 'warn');
  try {
    const n = await fn(ids);
    toast(`${label}: ${n} panel(s)`, 'ok');
  } catch (err) { fail(err); }
}
$('btn-tekla-write').addEventListener('click', () => teklaCall((ids) => TeklaSync('write', ids), 'Written to Tekla'));
$('btn-tekla-update').addEventListener('click', () => teklaCall((ids) => TeklaSync('update', ids), 'Updated in Tekla'));
$('btn-tekla-clear').addEventListener('click', () => teklaCall((ids) => TeklaClear(ids), 'Cleared in Tekla'));
$('btn-tekla-groups').addEventListener('click', async () => {
  try {
    const ids = (await TeklaReadGroups()) ?? [];
    grid.selectIds(ids);
    toast(`Tekla selection: ${ids.length} panel(s)`, 'info');
  } catch (err) { fail(err); }
});

// ── Overlay for tracked panels ──
const panelItem = (id) => ({ id: `panel:${id}`, label: id, url: `/drawing/${encodeURIComponent(id)}` });

function openOverlay() {
  const sel = grid.selectedIds();
  const list = sel.length > 1 ? sel : grid.visibleIds(); // iterate the selection, or the whole filtered grid
  const primary = grid.anchorId() ?? list[0];
  if (!primary) return toast('No panels to compare', 'warn');
  if (!overlay.open(panelItem(primary), list.map(panelItem))) toast('Need at least two panels to compare', 'warn');
}
$('btn-overlay').addEventListener('click', openOverlay);
$('btn-settings').addEventListener('click', () => settings.open());

// ── History tab ──
async function loadHistory() {
  try {
    const [rows, stats] = await Promise.all([GetHistory(200, ''), GetDailyStats('')]);
    $('history-stats').innerHTML = (stats ?? []).length
      ? stats.map((d) => `<div class="border border-zinc-800 bg-zinc-900 px-3 py-2">
          <div class="truncate text-2xs font-semibold uppercase tracking-wider text-zinc-500">${esc(d.actor)}</div>
          <div class="mt-1 font-mono text-sm tabular-nums text-zinc-100">${d.panels} <span class="text-2xs font-normal text-zinc-500">panels</span></div>
          <div class="font-mono text-2xs tabular-nums text-zinc-600">${d.changes} changes</div>
        </div>`).join('')
      : '<div class="text-xs text-zinc-500">No status changes today.</div>';
    $('history-rows').innerHTML = (rows ?? []).map((r) => `
      <tr class="hover:bg-zinc-900/60">
        <td class="td whitespace-nowrap font-mono text-2xs tabular-nums text-zinc-500">${esc(new Date(r.timestamp).toLocaleString())}</td>
        <td class="td text-xs text-zinc-300">${esc(r.actor)}</td>
        <td class="td font-mono text-2xs uppercase tracking-wide text-zinc-400">${esc(r.action)}</td>
        <td class="td font-mono text-2xs text-zinc-200">${esc(r.panelId)}</td>
        <td class="td font-mono text-2xs text-zinc-400">${r.from || r.to ? `${esc(r.from)} → ${esc(r.to)}` : ''}</td>
        <td class="td text-2xs text-zinc-500">${esc(r.details)}</td>
      </tr>`).join('');
  } catch (e) { fail(e); }
}

// ── Tabs ──
let tab = 'grid';
function showTab(name) {
  tab = name;
  for (const t of ['grid', 'history', 'compare']) $(`view-${t}`).classList.toggle('hidden', t !== name);
  const tools = $('grid-tools');
  tools.classList.toggle('hidden', name !== 'grid');
  tools.classList.toggle('flex', name === 'grid');
  document.querySelectorAll('.tab').forEach((b) => {
    const on = b.dataset.tab === name;
    b.classList.toggle('border-sky-500', on);
    b.classList.toggle('bg-zinc-900', on);
    b.classList.toggle('text-zinc-100', on);
    b.classList.toggle('border-transparent', !on);
    b.classList.toggle('text-zinc-400', !on);
  });
  if (name === 'history') loadHistory();
  if (name === 'compare') compare.onShow();
}
document.querySelectorAll('.tab').forEach((b) => b.addEventListener('click', () => showTab(b.dataset.tab)));

// ── Hotkeys (ignored while typing, in dialogs, or while the overlay owns the keyboard) ──
document.addEventListener('keydown', (e) => {
  if (overlay.isOpen() || document.querySelector('dialog[open]')) return;
  const typing = e.target.matches('input, textarea, select');

  if (tab === 'compare') {
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') { e.preventDefault(); compare.run(); return; }
    if (!typing && compare.handleKey(e)) e.preventDefault();
    return;
  }
  if (typing || tab !== 'grid') return;

  const k = e.key.toLowerCase();
  if ((e.ctrlKey || e.metaKey) && k === 'a') { e.preventDefault(); grid.selectAll(); }
  else if (e.ctrlKey || e.metaKey || e.altKey) return;
  else if (e.key === 'Escape') grid.clearSelection();
  else if (k === 'o') openOverlay();
  else if (k === 'n') { e.preventDefault(); addPanel(); }
  else if (k === 'e') { e.preventDefault(); editPanel(); }
  else if (k === 'a') { e.preventDefault(); attachFile(); }
  else if (e.key === 'Delete') deletePanels();
});

// ── Backend events (file watcher) ──
EventsOn('watcher:event', (ev) => {
  if (ev.type === 'duplicate_print') toast(ev.message, 'error', true);
  else if (ev.type === 'panel_registered') { toast(ev.message, 'ok'); reloadAll(); }
  else toast(ev.message, 'warn', true);
});

// ── Live updates from PostgreSQL (LISTEN/NOTIFY → Go → here) ──
// Every committed change of every client arrives as "panel:event". A status or file-state change
// patches one card in place; everything else (and any resync after a reconnect) reloads the grid.
let reloadTimer;
const reloadSoon = () => { clearTimeout(reloadTimer); reloadTimer = setTimeout(reloadAll, 250); };

EventsOn('panel:event', (ev) => {
  if (ev.kind === 'dispatch') { // an e-mail changed state
    const bad = /^(failed|unconfirmed)/.test(ev.message || '');
    toast(`${ev.panelId}: mail ${ev.message}`, bad ? 'error' : 'info', bad);
    reloadSoon();
    if ($('dlg-mail').open) mail.refreshLog();
    return;
  }
  if (ev.kind === 'intake') { // a file arrived in a drop folder
    const bad = /(failed|rejected)/.test(ev.message || '');
    toast(`Drop folder: ${ev.message}`, bad ? 'warn' : 'info', bad);
    reloadSoon();
    return;
  }
  const who = ev.actor && ev.actor !== me ? ` (${ev.actor})` : '';
  if (ev.kind === 'status_changed' && (ev.actor !== me || ev.actor === 'automation')) {
    toast(`${ev.panelId} → ${STATUS[ev.to]?.label ?? ev.to}${who}`, ev.actor === 'automation' ? 'warn' : 'info');
  }
  if (ev.kind === 'fs_state' && ev.fsState === 'failed') {
    toast(`Files of ${ev.panelId} could not be moved: ${ev.fsError || 'unknown error'}`, 'error', true);
  }
  if (grid.applyEvent(ev)) {
    if (ev.kind === 'status_changed') refreshProgress();
  } else {
    reloadSoon();
  }
  if (tab === 'history') loadHistory();
});

// ── Boot ──
CurrentUser().then((u) => { me = u; $('user').textContent = u || '—'; }).catch(fail);
GetMailInfo().then((i) => {
  mailInfo = i;
  $('btn-send').classList.toggle('hidden', !i.enabled);
  $('btn-maillog').classList.toggle('hidden', !i.enabled);
}).catch(fail);
showTab('grid');
reloadAll();
