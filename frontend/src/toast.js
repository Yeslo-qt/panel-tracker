const KINDS = {
  ok:    'border-l-emerald-400 text-emerald-200',
  warn:  'border-l-amber-400 text-amber-200',
  error: 'border-l-red-400 text-red-200',
  info:  'border-l-sky-400 text-sky-200',
};

// Sticky toasts stay until clicked (used for duplicate-print warnings).
export function toast(message, kind = 'info', sticky = false) {
  const el = document.createElement('div');
  el.className = `pointer-events-auto cursor-pointer rounded-sm border border-zinc-800 border-l-2 bg-zinc-900 px-3 py-2 text-xs shadow-lg shadow-black/40 ${KINDS[kind] ?? KINDS.info}`;
  el.textContent = message;
  el.addEventListener('click', () => el.remove());
  document.getElementById('toasts').appendChild(el);
  if (!sticky) setTimeout(() => el.remove(), 4500);
}
