// Full class strings on purpose: Tailwind's scanner must see them verbatim.
export const STATUS = {
  ready_to_back_check: { label: 'Ready to Back Check', short: 'BACK CHECK', card: 'border-amber-500 bg-amber-500/15',  badge: 'bg-amber-500 text-slate-900' },
  ready_to_send:       { label: 'Ready to Send',       short: 'READY',      card: 'border-emerald-500 bg-emerald-500/15', badge: 'bg-emerald-500 text-slate-900' },
  sent_to_client:      { label: 'Sent to Client',      short: 'SENT',       card: 'border-violet-500 bg-violet-500/15', badge: 'bg-violet-500 text-white' },
  problem:             { label: 'Problem / Renamed',   short: 'PROBLEM',    card: 'border-red-500 bg-red-500/15',      badge: 'bg-red-500 text-white' },
  hold:                { label: 'Locked / Hold',       short: 'HOLD',       card: 'border-slate-500 bg-slate-500/15',  badge: 'bg-slate-500 text-white' },
};

export const STATUS_ORDER = Object.keys(STATUS);
