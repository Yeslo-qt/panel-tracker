import { STATUS, STATUS_ORDER } from './status.js';
import { PickAttachFile } from '../wailsjs/go/app/App';

const $ = (id) => document.getElementById(id);

$('pd-status').innerHTML = STATUS_ORDER
  .map((st) => `<option value="${st}">${STATUS[st].label}</option>`).join('');

function fmtSize(n) {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}

/** Yes/No dialog. Resolves true only when the user confirms. */
export function confirmDialog({ title, message, okLabel = 'OK', danger = false }) {
  const dlg = $('dlg-confirm');
  const ok = $('cf-ok');
  const cancel = $('cf-cancel');
  $('cf-title').textContent = title;
  $('cf-message').textContent = message;
  ok.textContent = okLabel;
  ok.className = `rounded px-3 py-1.5 text-sm font-medium ${danger ? 'bg-red-600 hover:bg-red-500' : 'bg-sky-600 hover:bg-sky-500'}`;

  return new Promise((resolve) => {
    const finish = (value) => {
      ok.removeEventListener('click', onOk);
      cancel.removeEventListener('click', onCancel);
      dlg.removeEventListener('cancel', onCancel);
      if (dlg.open) dlg.close();
      resolve(value);
    };
    const onOk = () => finish(true);
    const onCancel = (e) => { if (e) e.preventDefault(); finish(false); };
    ok.addEventListener('click', onOk);
    cancel.addEventListener('click', onCancel);
    dlg.addEventListener('cancel', onCancel);
    dlg.showModal();
    cancel.focus();
  });
}

/**
 * Add / edit panel dialog. When adding, the user may also choose a file from the computer.
 * `submit(values)` performs the real work ({id, title, note, status, file}) and may throw; the error
 * is shown inside the dialog and the dialog stays open. Resolves true when saved, false when cancelled.
 */
export function panelDialog({ mode, panel, submit }) {
  const dlg = $('dlg-panel');
  const form = $('pd-form');
  const f = {
    id: $('pd-id'), title: $('pd-title'), note: $('pd-note'), status: $('pd-status'),
    err: $('pd-error'), save: $('pd-save'), cancel: $('pd-cancel'),
    pick: $('pd-file-pick'), clear: $('pd-file-clear'), fileName: $('pd-file-name'),
  };
  $('pd-heading').textContent = mode === 'create' ? 'Add panel' : `Edit ${panel.id}`;
  f.id.value = panel?.id ?? '';
  f.id.disabled = mode === 'edit';
  f.title.value = panel?.title ?? '';
  f.note.value = panel?.note ?? '';
  f.status.value = STATUS_ORDER[0];
  $('pd-status-row').classList.toggle('hidden', mode === 'edit');
  $('pd-file-row').classList.toggle('hidden', mode === 'edit');
  f.err.textContent = '';

  let picked = null;
  const paintFile = () => {
    f.fileName.textContent = picked ? `${picked.name} (${fmtSize(picked.size)})` : 'nothing chosen';
    f.clear.classList.toggle('hidden', !picked);
  };
  paintFile();

  return new Promise((resolve) => {
    const finish = (value) => {
      form.removeEventListener('submit', onSubmit);
      f.cancel.removeEventListener('click', onCancel);
      f.pick.removeEventListener('click', onPick);
      f.clear.removeEventListener('click', onClear);
      dlg.removeEventListener('cancel', onCancel);
      if (dlg.open) dlg.close();
      resolve(value);
    };
    const onCancel = (e) => { if (e) e.preventDefault(); finish(false); };
    const onPick = async () => {
      f.err.textContent = '';
      try {
        const h = await PickAttachFile();
        if (h) { picked = h; paintFile(); }
      } catch (err) {
        f.err.textContent = String(err?.message ?? err);
      }
    };
    const onClear = () => { picked = null; paintFile(); };
    const onSubmit = async (e) => {
      e.preventDefault();
      f.err.textContent = '';
      f.save.disabled = true;
      try {
        await submit({ id: f.id.value.trim(), title: f.title.value, note: f.note.value, status: f.status.value, file: picked });
        finish(true);
      } catch (err) {
        f.err.textContent = String(err?.message ?? err);
      } finally {
        f.save.disabled = false;
      }
    };
    form.addEventListener('submit', onSubmit);
    f.cancel.addEventListener('click', onCancel);
    f.pick.addEventListener('click', onPick);
    f.clear.addEventListener('click', onClear);
    dlg.addEventListener('cancel', onCancel);
    dlg.showModal();
    (mode === 'create' ? f.id : f.title).focus();
  });
}
