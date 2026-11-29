import { GetMailSecretStatus, SaveMailSecret, DeleteMailSecret, OpenLogsFolder } from '../wailsjs/go/app/App';
import { confirmDialog } from './dialogs.js';

const $ = (id) => document.getElementById(id);

const KINDS = [
  { kind: 'smtp', state: 'smtpPassword', title: 'SMTP password', env: 'PT_SMTP_PASSWORD' },
  { kind: 'graph', state: 'graphClientSecret', title: 'Graph client secret', env: 'PT_GRAPH_CLIENT_SECRET' },
];

// The backend reports only presence and origin; a value is never read back into the UI.
const SOURCE = {
  env: { label: 'environment', chip: 'border-sky-500/30 bg-sky-400/10 text-sky-300' },
  'credential-manager': { label: 'stored', chip: 'border-emerald-500/30 bg-emerald-400/10 text-emerald-300' },
  none: { label: 'not set', chip: 'border-zinc-700 bg-zinc-800/60 text-zinc-500' },
};

const STORE_OK = 'border border-zinc-800 bg-zinc-950 px-2 py-1.5 text-2xs text-zinc-500';
const STORE_BAD = 'border border-amber-500/30 bg-amber-400/10 px-2 py-1.5 text-2xs text-amber-300';

function rowHtml(k, state) {
  const src = SOURCE[state?.source] ?? SOURCE.none;
  const present = !!state?.present;
  return `<div data-kind="${k.kind}" data-present="${present}" class="border border-zinc-800 bg-zinc-950/50">
    <div class="flex items-center justify-between gap-2 border-b border-zinc-800 px-3 py-2">
      <div class="min-w-0">
        <div class="text-xs font-medium text-zinc-200">${k.title}</div>
        <div class="font-mono text-2xs text-zinc-600">${k.env}</div>
      </div>
      <span class="chip ${present ? src.chip : SOURCE.none.chip}">${present ? src.label : SOURCE.none.label}</span>
    </div>
    <div class="flex items-center gap-2 px-3 py-2">
      <input type="password" data-role="value" autocomplete="new-password" spellcheck="false"
             placeholder="${present ? 'Replace stored value' : 'New value'}"
             class="input h-7 font-mono text-xs" />
      <button data-act="save" class="btn btn-primary h-7">Save</button>
      <button data-act="delete" class="btn btn-danger h-7">Delete</button>
    </div>
  </div>`;
}

/** Mail credentials dialog: save/delete secrets in the OS store, never display them. */
export function createSettings({ toast, fail }) {
  const dlg = $('dlg-settings');
  const rows = $('st-rows');
  let available = false;
  let last = null;

  function render(st) {
    last = st;
    available = !!st.storeAvailable;
    $('st-store').textContent = available
      ? 'Credential store available. Values are stored per Windows user and are never shown again.'
      : 'Credential store is unavailable on this platform. Configure the PT_* variables instead.';
    $('st-store').className = available ? STORE_OK : STORE_BAD;
    rows.innerHTML = KINDS.map((k) => rowHtml(k, st[k.state])).join('');
    for (const box of rows.querySelectorAll('[data-kind]')) {
      const present = box.dataset.present === 'true';
      box.querySelector('[data-role="value"]').disabled = !available;
      box.querySelector('[data-act="save"]').disabled = !available;
      box.querySelector('[data-act="delete"]').disabled = !available || !present;
    }
  }

  async function refresh() {
    try {
      render(await GetMailSecretStatus());
    } catch (e) {
      fail(e);
    }
  }

  rows.addEventListener('click', async (e) => {
    const btn = e.target.closest('[data-act]');
    if (!btn) return;
    const box = btn.closest('[data-kind]');
    const kind = box.dataset.kind;
    const input = box.querySelector('[data-role="value"]');

    if (btn.dataset.act === 'save') {
      const value = input.value; // passwords are not trimmed
      if (!value) return toast('Enter a value first', 'warn');
      btn.disabled = true;
      try {
        await SaveMailSecret(kind, value);
        input.value = '';
        await refresh();
        const stateKey = KINDS.find((k) => k.kind === kind)?.state;
        if (last?.[stateKey]?.source === 'env') {
          toast('Stored, but the environment / .env value still wins until it is removed.', 'warn', true);
        } else {
          toast('Secret saved. Restart the app to apply it.', 'ok');
        }
      } catch (err) { fail(err); }
      return;
    }

    const ok = await confirmDialog({
      title: 'Delete the stored secret?',
      message: 'The value is removed from Windows Credential Manager. An environment or .env value, if present, keeps working.',
      okLabel: 'Delete',
      danger: true,
    });
    if (!ok) return;
    btn.disabled = true;
    try {
      await DeleteMailSecret(kind);
      await refresh();
      toast('Stored secret deleted', 'ok');
    } catch (err) { fail(err); }
  });

  $('st-close').addEventListener('click', () => dlg.close());
  $('st-logs').addEventListener('click', async () => {
    try { await OpenLogsFolder(); } catch (e) { fail(e); }
  });

  return {
    async open() {
      if (!dlg.open) dlg.showModal();
      await refresh();
    },
  };
}
