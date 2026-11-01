#!/usr/bin/env node
// Privacy scan to run BEFORE the first push (and before later ones):
//
//     node scripts/check-leaks.mjs [extra words to look for...]
//
// It scans exactly the files git would publish (tracked + untracked-but-not-ignored) for:
//   • your OS user name and computer name (detected automatically) plus any words you pass in
//   • personal paths (C:\Users\<name>, /home/<name>, /Users/<name>) and e-mail addresses
//   • common secrets (GitHub / AWS / Slack tokens, private keys, password = "..." assignments)
//   • files that should never be public (databases, drawings, .env, executables, huge files)
// and checks which e-mail your commits will publish.
// Pure Node, no dependencies, read-only. Exit code 1 = something found.

import { execFileSync } from 'node:child_process';
import { readFileSync, statSync } from 'node:fs';
import os from 'node:os';
import path from 'node:path';

const run = (args, cwd) => execFileSync('git', args, { cwd, encoding: 'utf8', maxBuffer: 256 * 1024 * 1024, stdio: ['ignore', 'pipe', 'ignore'] });

let top;
try {
  top = run(['rev-parse', '--show-toplevel']).trim();
} catch {
  console.error('Not inside a git repository. Run "git init" first, then run this script again.');
  process.exit(2);
}

// ── what to look for ──
const IGNORED_TERMS = new Set(['user', 'admin', 'root', 'runner', 'public', 'default', 'guest', 'test', 'claude']);
const terms = new Set();
const addTerm = (t) => { t = (t ?? '').trim(); if (t.length >= 3 && !IGNORED_TERMS.has(t.toLowerCase())) terms.add(t); };
process.argv.slice(2).filter((a) => !a.startsWith('-')).forEach(addTerm);
(process.env.LEAK_TERMS ?? '').split(',').forEach(addTerm);
try { addTerm(os.userInfo().username); } catch { /* ignore */ }
addTerm(os.hostname());

const esc = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
const termRes = [...terms].map((t) => ({ t, re: new RegExp(`(?<![A-Za-z0-9])${esc(t)}(?![A-Za-z0-9])`, 'i') }));

const PATH_OK = new Set(['public', 'default', 'all users', 'user', 'username', 'you', 'yourname', 'name', 'me']);
const EMAIL_OK = /@(users\.noreply\.github\.com|example\.(com|org|net)|localhost)$/i;

const RULES = [
  { id: 'windows-user-path', re: /[A-Za-z]:[\\/]Users[\\/]([^\\/\s"'`<>%*:]+)/g, ok: (m) => PATH_OK.has(m[1].toLowerCase()) },
  { id: 'unix-user-path', re: /(?:^|[\s"'(=:])\/(?:home|Users)\/([A-Za-z0-9._-]+)/g, ok: (m) => PATH_OK.has(m[1].toLowerCase()) },
  { id: 'email', re: /[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}/g, ok: (m) => EMAIL_OK.test(m[0]), skipFiles: /(^|\/)(package-lock\.json|go\.sum)$/ },
  { id: 'github-token', re: /\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{30,}\b|github_pat_[A-Za-z0-9_]{30,}/g, secret: true },
  { id: 'aws-key', re: /\bAKIA[0-9A-Z]{16}\b/g, secret: true },
  { id: 'slack-token', re: /\bxox[baprs]-[A-Za-z0-9-]{10,}/g, secret: true },
  { id: 'api-key', re: /\bsk-[A-Za-z0-9_-]{20,}\b/g, secret: true },
  { id: 'private-key', re: /-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP )?PRIVATE KEY-----/g, secret: true },
  { id: 'credential-assignment', re: /\b(?:password|passwd|secret|token|api[_-]?key)\b\s*[:=]\s*["'][^"'\s]{8,}["']/gi, secret: true },
];

const BAD_PATHS = [
  { re: /(^|\/)node_modules\//, why: 'dependencies (should be ignored)' },
  { re: /\.(db|db-wal|db-shm|sqlite3?)$/i, why: 'database (contains history and user names)' },
  { re: /\.(dwg|dxf|pdf|ifc)$/i, why: 'drawing / model file (confidential?)' },
  { re: /(^|\/)\.env(\.|$)(?!example)/i, why: 'environment file with secrets' },
  { re: /\.(exe|dll|pfx|p12|pem|key)$/i, why: 'binary or key material' },
  { re: /(^|\/)(id_rsa|id_ed25519)/i, why: 'SSH key' },
  { re: /(^|\/)(00_Inbox|0[1-5]_[^/]+|99_Trash)\//, why: 'runtime drawing folder' },
];

const BINARY_EXT = /\.(png|jpe?g|gif|ico|icns|webp|woff2?|ttf|otf|zip|gz|7z)$/i;
const MAX_BYTES = 5 * 1024 * 1024;

const findings = [];
const warnings = [];
const mask = (s) => (s.length <= 6 ? '***' : `${s.slice(0, 3)}…(${s.length} chars)`);

const files = run(['ls-files', '-z', '--cached', '--others', '--exclude-standard'], top).split('\0').filter(Boolean);

for (const rel of files) {
  const norm = rel.replace(/\\/g, '/');
  for (const b of BAD_PATHS) if (b.re.test(norm)) findings.push(`${norm}: ${b.why}`);

  let size;
  try { size = statSync(path.join(top, rel)).size; } catch { continue; } // deleted but still indexed
  if (size > MAX_BYTES) warnings.push(`${norm}: ${(size / 1048576).toFixed(1)} MB (very large for a repository)`);
  if (BINARY_EXT.test(norm) || size > MAX_BYTES) continue;

  let text;
  try { text = readFileSync(path.join(top, rel), 'utf8'); } catch { continue; }
  if (text.includes('\0')) continue;

  const lines = text.split(/\r?\n/);
  lines.forEach((line, i) => {
    const where = `${norm}:${i + 1}`;
    for (const { t, re } of termRes) if (re.test(line)) findings.push(`${where}: contains "${t}"`);
    for (const rule of RULES) {
      if (rule.skipFiles && rule.skipFiles.test(norm)) continue;
      for (const m of line.matchAll(rule.re)) {
        if (rule.ok && rule.ok(m)) continue;
        findings.push(`${where}: ${rule.id} ${rule.secret ? mask(m[0]) : `"${m[0].trim()}"`}`);
      }
    }
  });
}

// ── git identity: the e-mail every commit publishes ──
const NOREPLY = /@users\.noreply\.github\.com$/i;
let email = '';
try { email = run(['config', 'user.email'], top).trim(); } catch { /* unset */ }
if (!email) warnings.push('git user.email is not set. Use your GitHub noreply address: git config user.email "ID+USERNAME@users.noreply.github.com"');
else if (!NOREPLY.test(email)) warnings.push(`git user.email is "${email}": every commit will publish it. Prefer your GitHub noreply address (GitHub → Settings → Emails).`);
try {
  const past = new Set(run(['log', '--format=%ae%n%ce'], top).split('\n').map((s) => s.trim()).filter(Boolean));
  for (const e of past) if (!NOREPLY.test(e)) warnings.push(`existing commit history already contains the e-mail "${e}". Rewrite history before publishing (git rebase / filter-repo) or start a fresh repository.`);
} catch { /* no commits yet */ }

// ── report ──
console.log(`Scanned ${files.length} file(s) that git would publish. Looking for: ${[...terms].map((t) => `"${t}"`).join(', ') || '(no personal words)'}`);
if (warnings.length) { console.log('\nWarnings:'); warnings.forEach((w) => console.log(`  ! ${w}`)); }
if (findings.length) {
  console.log('\nProblems:');
  findings.slice(0, 200).forEach((f) => console.log(`  ✗ ${f}`));
  if (findings.length > 200) console.log(`  … and ${findings.length - 200} more`);
  console.log('\nFix these (or add the files to .gitignore) before you push.');
  process.exit(1);
}
console.log(warnings.length ? '\nNo leaks found in files, but read the warnings above.' : '\nOK: nothing personal or secret found.');
