#!/usr/bin/env node
// Privacy scan to run BEFORE every push:
//
//     node scripts/check-leaks.mjs [--history] [extra words to look for...]
//
// It scans exactly the files git would publish (tracked + untracked-but-not-ignored) for:
//   • your OS user name and computer name (detected automatically) plus any words you pass in
//   • personal paths (C:\Users\<name>, /home/<name>, /Users/<name>) and e-mail addresses
//   • secrets: GitHub / AWS / Slack tokens, private keys, password = "..." assignments,
//     PT_*_PASSWORD / SECRET / TOKEN / KEY = value, and URLs that carry a user name and password
//   • files that should never be public (databases, drawings, .env, executables, huge files)
// and checks which e-mail your commits will publish.
//
// --history also reads EVERY line ever added in EVERY commit and every file name ever committed:
// a secret that was deleted later is still public once pushed.
// Pure Node, no dependencies, read-only. Exit code 1 = something found.

import { execFileSync } from 'node:child_process';
import { readFileSync, statSync } from 'node:fs';
import os from 'node:os';
import path from 'node:path';

const run = (args, cwd) => execFileSync('git', args, { cwd, encoding: 'utf8', maxBuffer: 512 * 1024 * 1024, stdio: ['ignore', 'pipe', 'ignore'] });

let top;
try {
  top = run(['rev-parse', '--show-toplevel']).trim();
} catch {
  console.error('Not inside a git repository. Run "git init" first, then run this script again.');
  process.exit(2);
}

const args = process.argv.slice(2);
const wantHistory = args.includes('--history');

// ── what to look for ──
const IGNORED_TERMS = new Set(['user', 'admin', 'root', 'runner', 'public', 'default', 'guest', 'test', 'claude']);
const terms = new Set();
const addTerm = (t) => { t = (t ?? '').trim(); if (t.length >= 3 && !IGNORED_TERMS.has(t.toLowerCase())) terms.add(t); };
args.filter((a) => !a.startsWith('-')).forEach(addTerm);
(process.env.LEAK_TERMS ?? '').split(',').forEach(addTerm);
try { addTerm(os.userInfo().username); } catch { /* ignore */ }
addTerm(os.hostname());

const esc = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
const termRes = [...terms].map((t) => ({ t, re: new RegExp(`(?<![A-Za-z0-9])${esc(t)}(?![A-Za-z0-9])`, 'i') }));

const PATH_OK = new Set(['public', 'default', 'all users', 'user', 'username', 'you', 'yourname', 'name', 'me']);
const EMAIL_OK = /@(users\.noreply\.github\.com|example\.(com|org|net)|localhost)$/i;
// Documented throw-away values; anything else that looks like user:password@ is reported.
const SAFE_CREDENTIALS = new Set(['panel:panel', 'user:password', 'user:pass', 'username:password', 'user:xxxxx']);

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
  // Settings named PT_<something>_PASSWORD, _SECRET, _TOKEN or _KEY that are given a real value.
  // Empty values and obvious placeholders (dots, <angle brackets>, ${vars}) are fine in templates.
  { id: 'env-secret', re: /\bPT_[A-Z0-9_]*(?:PASSWORD|SECRET|TOKEN|KEY)[A-Z0-9_]*\s*=\s*(?!['"]?\s*$)(?!<)([^\s#'"]+)/g, secret: true,
    ok: (m) => /^[.<$%{*]|^x{3,}$|^your/i.test(m[1]) },
  // A URL that carries a user name and a password before the host name.
  { id: 'url-credentials', re: /\b[a-z][a-z0-9+.-]*:\/\/([^\s:@\/'"`]+):([^\s@\/'"`]+)@/gi, secret: true,
    ok: (m) => SAFE_CREDENTIALS.has(`${m[1]}:${m[2]}`.toLowerCase()) },
];

const BAD_PATHS = [
  { re: /(^|\/)node_modules\//, why: 'dependencies (should be ignored)' },
  { re: /\.(db|db-wal|db-shm|db-journal|sqlite3?)$/i, why: 'database (contains history and user names)' },
  { re: /\.(dwg|dxf|pdf|ifc)$/i, why: 'drawing / model file (confidential?)' },
  { re: /\.(eml|msg)$/i, why: 'e-mail file (the Send to Client test folder)' },
  { re: /\.(tmp|part|crdownload|bak)$/i, why: 'temporary / partial file' },
  { re: /(^|\/)\.env(\.|$)(?!example)/i, why: 'environment file with secrets' },
  { re: /\.(exe|dll|pfx|p12|pem|key)$/i, why: 'binary or key material' },
  { re: /(^|\/)(id_rsa|id_ed25519)/i, why: 'SSH key' },
  { re: /(^|\/)(00_Inbox|0[1-5]_[^/]+|99_Trash|_outbox|logs)\//, why: 'runtime drawing / mail / log folder' },
];

const BINARY_EXT = /\.(png|jpe?g|gif|ico|icns|webp|woff2?|ttf|otf|zip|gz|7z)$/i;
const MAX_BYTES = 5 * 1024 * 1024;

const findings = [];
const warnings = [];
const mask = (s) => (s.length <= 6 ? '***' : `${s.slice(0, 3)}…(${s.length} chars)`);

// One line of text → findings. `where` is what the reader needs to find it again.
function scanLine(text, where, file) {
  for (const { t, re } of termRes) if (re.test(text)) findings.push(`${where}: contains "${t}"`);
  for (const rule of RULES) {
    if (rule.skipFiles && rule.skipFiles.test(file)) continue;
    for (const m of text.matchAll(rule.re)) {
      if (rule.ok && rule.ok(m)) continue;
      findings.push(`${where}: ${rule.id} ${rule.secret ? mask(m[0]) : `"${m[0].trim()}"`}`);
    }
  }
}

function checkPath(norm, where) {
  for (const b of BAD_PATHS) if (b.re.test(norm)) findings.push(`${where}: ${b.why}`);
}

// ── files git would publish ──
const files = run(['ls-files', '-z', '--cached', '--others', '--exclude-standard'], top).split('\0').filter(Boolean);
for (const rel of files) {
  const norm = rel.replace(/\\/g, '/');
  checkPath(norm, norm);

  let size;
  try { size = statSync(path.join(top, rel)).size; } catch { continue; } // deleted but still indexed
  if (size > MAX_BYTES) warnings.push(`${norm}: ${(size / 1048576).toFixed(1)} MB (very large for a repository)`);
  if (BINARY_EXT.test(norm) || size > MAX_BYTES) continue;

  let text;
  try { text = readFileSync(path.join(top, rel), 'utf8'); } catch { continue; }
  if (text.includes('\0')) continue;
  text.split(/\r?\n/).forEach((line, i) => scanLine(line, `${norm}:${i + 1}`, norm));
}

// ── the whole history (--history) ──
let commits = 0;
if (wantHistory) {
  try {
    const names = new Set(run(['log', '--all', '--name-only', '--format='], top).split('\n').map((s) => s.trim()).filter(Boolean));
    for (const n of names) checkPath(n, `history, file ${n}`);

    const patch = run(['log', '--all', '-p', '-U0', '--no-color', '--format=@@commit %h'], top);
    let commit = '';
    let file = '';
    const reported = new Set();
    const before = findings.length;
    for (const line of patch.split('\n')) {
      if (line.startsWith('@@commit ')) { commit = line.slice(9); commits++; continue; }
      if (line.startsWith('+++ ')) { file = line.slice(4).replace(/^b\//, ''); continue; }
      if (!line.startsWith('+') || BINARY_EXT.test(file)) continue;
      const start = findings.length;
      scanLine(line.slice(1), `history ${commit} ${file}`, file);
      for (let i = start; i < findings.length; i++) { // the same text in many commits is reported once
        const key = findings[i].replace(/^history \w+ /, '');
        if (reported.has(key)) { findings.splice(i, 1); i--; } else reported.add(key);
      }
    }
    if (findings.length === before && commits === 0) warnings.push('no commits yet: nothing to check in the history');
  } catch {
    warnings.push('could not read the git history');
  }
}

// ── git identity: the e-mail every commit publishes ──
const NOREPLY = /@users\.noreply\.github\.com$/i;
let email = '';
try { email = run(['config', 'user.email'], top).trim(); } catch { /* unset */ }
if (!email) warnings.push('git user.email is not set. Use your GitHub noreply address: git config user.email "ID+USERNAME@users.noreply.github.com"');
else if (!NOREPLY.test(email)) warnings.push(`git user.email is "${email}": every commit will publish it. Prefer your GitHub noreply address (GitHub → Settings → Emails).`);
try {
  const past = new Set(run(['log', '--all', '--format=%ae%n%ce'], top).split('\n').map((s) => s.trim()).filter(Boolean));
  for (const e of past) if (!NOREPLY.test(e)) warnings.push(`existing commit history already contains the e-mail "${e}". Rewrite history before publishing (git rebase / filter-repo) or start a fresh repository.`);
} catch { /* no commits yet */ }

// ── report ──
console.log(`Scanned ${files.length} file(s) that git would publish${wantHistory ? ` and ${commits} commit(s) of history` : ''}. Looking for: ${[...terms].map((t) => `"${t}"`).join(', ') || '(no personal words)'}`);
if (!wantHistory) console.log('Tip: run with --history to check every past commit as well.');
if (warnings.length) { console.log('\nWarnings:'); warnings.forEach((w) => console.log(`  ! ${w}`)); }
if (findings.length) {
  console.log('\nProblems:');
  findings.slice(0, 200).forEach((f) => console.log(`  ✗ ${f}`));
  if (findings.length > 200) console.log(`  … and ${findings.length - 200} more`);
  console.log('\nFix these (or add the files to .gitignore) before you push. A problem marked "history" is already inside past commits:');
  console.log('removing the file now is not enough; see docs/ARCHITECTURE.md → publishing, or start a fresh repository.');
  process.exit(1);
}
console.log(warnings.length ? '\nNo leaks found, but read the warnings above.' : '\nOK: nothing personal or secret found.');
