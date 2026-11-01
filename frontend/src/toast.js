const KINDS = {
  ok:    'border-emerald-500 bg-emerald-950 text-emerald-100',
  warn:  'border-amber-500 bg-amber-950 text-amber-100',
  error: 'border-red-500 bg-red-950 text-red-100',
  info:  'border-sky-500 bg-sky-950 text-sky-100',
};

// Sticky toasts stay until clicked (used for duplicate-print warnings).
export function toast(message, kind = 'info', sticky = false) {
  const el = document.createElement('div');
  el.className = `pointer-events-auto cursor-pointer rounded-md border-l-4 px-3 py-2 text-sm shadow-lg ${KINDS[kind] ?? KINDS.info}`;
  el.textContent = message;
  el.addEventListener('click', () => el.remove());
  document.getElementById('toasts').appendChild(el);
  if (!sticky) setTimeout(() => el.remove(), 4500);
}
