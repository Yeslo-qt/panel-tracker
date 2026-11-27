import { SendToClient, ListDispatches, RetryDispatch, CancelDispatch, ConfirmDispatchSent } from '../wailsjs/go/app/App';
import { confirmDialog } from './dialogs.js';

const $ = (id) => document.getElementById(id);
const esc = (s) =>
  String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

const BADGE = {
  queued: 'border-amber-500/30 bg-amber-400/10 text-amber-300',
  sending: 'border-amber-500/30 bg-amber-400/10 text-amber-300',
  sent: 'border-emerald-500/30 bg-emerald-400/10 text-emerald-300',
  failed: 'border-red-500/30 bg-red-400/10 text-red-300',
  unconfirmed: 'border-red-500/30 bg-red-400/10 text-red-300',
  cancelled: 'border-zinc-700 bg-zinc-800/60 text-zinc-400',
};

/** "Send to Client" dialog and the mail log. The panel changes status only after the mail was accepted. */
export function createMail({ toast, fail }) {
  let lastTo = '';
  let logPanel = '';

  function openSend(ids) {
    const dlg = $('dlg-send');
    const form = $('sd-form');
    const f = { to: $('sd-to'), subject: $('sd-subject'), body: $('sd-body'), err: $('sd-error'), send: $('sd-send'), cancel: $('sd-cancel') };
    $('sd-heading').textContent = ids.length === 1 ? `Send ${ids[0]} to the client` : `Send ${ids.length} panels to the client`;
    $('sd-panels').textContent = ids.join(', ');
    f.to.value = lastTo;
    f.subject.value = 'Drawings {panel}';
    f.body.value = 'Hello,\n\nplease find the drawing {panel} attached.\n\nBest regards';
    f.err.textContent = '';

    return new Promise((resolve) => {
      const finish = (value) => {
        form.removeEventListener('submit', onSubmit);
        f.cancel.removeEventListener('click', onCancel);
        dlg.removeEventListener('cancel', onCancel);
        if (dlg.open) dlg.close();
        resolve(value);
      };
      const onCancel = (e) => { if (e) e.preventDefault(); finish(false); };
      const onSubmit = async (e) => {
        e.preventDefault();
        f.err.textContent = '';
        f.send.disabled = true;
        try {
          const res = await SendToClient(ids, f.to.value, f.subject.value, f.body.value);
          const queued = res.queued ?? [];
          const warnings = res.warnings ?? [];
          if (!queued.length) {
            f.err.textContent = warnings.join('\n') || 'Nothing was queued.';
            return;
          }
          warnings.forEach((w) => toast(w, 'warn', true));
          lastTo = f.to.value;
          toast(`${queued.length} message(s) queued. A panel moves to Sent to Client after its mail was accepted.`, 'ok');
          finish(true);
        } catch (err) {
          f.err.textContent = String(err?.message ?? err);
        } finally {
          f.send.disabled = false;
        }
      };
      form.addEventListener('submit', onSubmit);
      f.cancel.addEventListener('click', onCancel);
      dlg.addEventListener('cancel', onCancel);
      dlg.showModal();
      f.to.focus();
    });
  }

  function row(d) {
    const acts = [];
    if (d.status === 'failed' || d.status === 'unconfirmed') acts.push(['retry', 'Send again']);
    if (d.status === 'failed' || d.status === 'unconfirmed') acts.push(['confirm', 'Mark as sent']);
    if (['queued', 'failed', 'unconfirmed'].includes(d.status)) acts.push(['cancel', 'Cancel']);
    const when = new Date(d.sentAt || d.createdAt).toLocaleString();
    return `
      <tr class="align-top hover:bg-zinc-900/60">
        <td class="td whitespace-nowrap font-mono text-2xs tabular-nums text-zinc-500">${esc(when)}</td>
        <td class="td font-mono text-xs font-semibold text-zinc-200">${esc(d.panelId)}</td>
        <td class="td max-w-[14rem] truncate text-2xs text-zinc-400">${esc((d.to ?? []).join(', '))}</td>
        <td class="td"><span class="chip ${BADGE[d.status] ?? ''}">${esc(d.status)}</span>${d.attempts > 1 ? ` <span class="font-mono text-2xs text-zinc-600">×${d.attempts}</span>` : ''}</td>
        <td class="td text-2xs text-red-300">${esc(d.lastError || '')}</td>
        <td class="td whitespace-nowrap text-right">${acts.map(([a, label]) =>
          `<button data-act="${a}" data-id="${d.id}" class="btn h-6 px-1.5 text-2xs">${label}</button>`).join(' ')}</td>
      </tr>`;
  }

  async function refreshLog() {
    try {
      const rows = (await ListDispatches(logPanel, 50)) ?? [];
      $('ml-rows').innerHTML = rows.length ? rows.map(row).join('') : '<tr><td colspan="6" class="px-3 py-4 text-xs text-zinc-500">No messages yet.</td></tr>';
    } catch (e) { fail(e); }
  }

  async function openLog(panelId = '') {
    logPanel = panelId;
    $('ml-title').textContent = panelId ? `Mail log: ${panelId}` : 'Mail log';
    await refreshLog();
    if (!$('dlg-mail').open) $('dlg-mail').showModal();
  }

  $('ml-close').addEventListener('click', () => $('dlg-mail').close());
  $('ml-rows').addEventListener('click', async (e) => {
    const btn = e.target.closest('[data-act]');
    if (!btn) return;
    const id = Number(btn.dataset.id);
    try {
      if (btn.dataset.act === 'retry') {
        const ok = await confirmDialog({
          title: 'Send this message again?',
          message: 'If the first attempt is marked "unconfirmed", the mail may already have reached the client. Send again only after checking the mailbox.',
          okLabel: 'Send again', danger: true,
        });
        if (!ok) return;
        await RetryDispatch(id);
      } else if (btn.dataset.act === 'confirm') {
        await ConfirmDispatchSent(id);
        toast('Recorded as sent; the panel moves to Sent to Client', 'ok');
      } else if (btn.dataset.act === 'cancel') {
        await CancelDispatch(id);
      }
      await refreshLog();
    } catch (err) { fail(err); }
  });

  return { openSend, openLog, refreshLog };
}
