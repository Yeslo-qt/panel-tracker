// Full class strings on purpose: Tailwind's scanner must see them verbatim.
// Palette: muted fills (…-400/10) with a thin border (…-500/30) and a solid marker, no acid colors.
export const STATUS = {
  ready_to_back_check: {
    label: 'Ready to Back Check',
    short: 'BACK CHECK',
    dot: 'bg-amber-400',
    bar: 'bg-amber-400/70',
    chip: 'border-amber-500/30 bg-amber-400/10 text-amber-300',
    action: 'border-amber-500/30 bg-amber-400/10 text-amber-300 hover:border-amber-400/50 hover:bg-amber-400/20 hover:text-amber-200',
  },
  ready_to_send: {
    label: 'Ready to Send',
    short: 'READY',
    dot: 'bg-emerald-400',
    bar: 'bg-emerald-400/70',
    chip: 'border-emerald-500/30 bg-emerald-400/10 text-emerald-300',
    action: 'border-emerald-500/30 bg-emerald-400/10 text-emerald-300 hover:border-emerald-400/50 hover:bg-emerald-400/20 hover:text-emerald-200',
  },
  sent_to_client: {
    label: 'Sent to Client',
    short: 'SENT',
    dot: 'bg-violet-400',
    bar: 'bg-violet-400/70',
    chip: 'border-violet-500/30 bg-violet-400/10 text-violet-300',
    action: 'border-violet-500/30 bg-violet-400/10 text-violet-300 hover:border-violet-400/50 hover:bg-violet-400/20 hover:text-violet-200',
  },
  problem: {
    label: 'Problem / Renamed',
    short: 'PROBLEM',
    dot: 'bg-red-400',
    bar: 'bg-red-400/70',
    chip: 'border-red-500/30 bg-red-400/10 text-red-300',
    action: 'border-red-500/30 bg-red-400/10 text-red-300 hover:border-red-400/50 hover:bg-red-400/20 hover:text-red-200',
  },
  hold: {
    label: 'Locked / Hold',
    short: 'HOLD',
    dot: 'bg-zinc-500',
    bar: 'bg-zinc-600',
    chip: 'border-zinc-600/50 bg-zinc-500/10 text-zinc-400',
    action: 'border-zinc-600/50 bg-zinc-500/10 text-zinc-400 hover:border-zinc-500 hover:bg-zinc-500/20 hover:text-zinc-300',
  },
};

export const STATUS_ORDER = Object.keys(STATUS);
