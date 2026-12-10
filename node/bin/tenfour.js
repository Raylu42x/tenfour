#!/usr/bin/env node
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { TenfourNode, PRIORITIES } from '../src/node.js';
import { startWeb } from '../src/web.js';

const HELP = `tenfour — offline-first encrypted alert mesh

  tenfour init --account NAME --device NAME     start a new network on this device
  tenfour join CODE --device NAME [--account NAME]
                                                join with an invite code (--account only
                                                for new-account invites)
  tenfour run                                   run the node (keep this running)
  tenfour send TITLE [MESSAGE] [-p low|normal|high|critical] [--to NAME,NAME] [--strict] [--ttl HOURS]
  tenfour ack ALERT_ID [read|10-4]              mark an alert read / 10-4
  tenfour invite [--account NAME [--admin]]     invite code for another of your devices,
                                                or (--account) for a new person/account
  tenfour status                                accounts, devices, recent alerts
  tenfour peer add HOST:PORT                    always try this address (e.g. a relay)
  tenfour public-addr HOST:PORT                 address others can reach this device at
  tenfour on-alert 'COMMAND'                    run a shell command on every alert
  tenfour install                               start automatically at login (macOS launchd)

  Options: --data DIR (default ~/.tenfour or $TENFOUR_HOME)`;

const args = process.argv.slice(2);
const flags = {};
const pos = [];
for (let i = 0; i < args.length; i++) {
  const a = args[i];
  if (a === '-p') flags.priority = args[++i];
  else if (a.startsWith('--')) {
    const k = a.slice(2);
    if (['strict', 'admin', 'help'].includes(k)) flags[k] = true; else flags[k] = args[++i];
  } else pos.push(a);
}
const dir = path.resolve(flags.data || process.env.TENFOUR_HOME || path.join(os.homedir(), '.tenfour'));
const cmd = pos.shift();

const die = (m) => { console.error('error: ' + m); process.exit(1); };

// When the node is running, writes go through it so only one process appends
// to this device's log. When it isn't, we write directly; it syncs on next run.
async function viaDaemon(p, body) {
  const cfg = (() => { try { return JSON.parse(fs.readFileSync(path.join(dir, 'config.json'), 'utf8')); } catch { return {}; } })();
  try {
    const r = await fetch(`http://127.0.0.1:${cfg.webPort || 47480}${p}`, {
      method: body ? 'POST' : 'GET', headers: { 'content-type': 'application/json', 'x-tenfour': '1' }, body: body ? JSON.stringify(body) : undefined,
      signal: AbortSignal.timeout(3000),
    });
    const j = await r.json();
    if (!r.ok) die(j.error);
    return j;
  } catch (err) {
    if (err.cause?.code === 'ECONNREFUSED' || err.name === 'TimeoutError') return null;
    throw err;
  }
}
const offline = () => new TenfourNode(dir, { alarm: false, discovery: false });

function lockOrDie() {
  const lock = path.join(dir, 'run.lock');
  try {
    const pid = Number(fs.readFileSync(lock, 'utf8'));
    if (pid && pid !== process.pid) { try { process.kill(pid, 0); die(`already running (pid ${pid})`); } catch (e) { if (e.code === 'EPERM') die(`already running (pid ${pid})`); } }
  } catch {}
  fs.writeFileSync(lock, String(process.pid));
  process.on('exit', () => { try { if (fs.readFileSync(lock, 'utf8') === String(process.pid)) fs.unlinkSync(lock); } catch {} });
}

try {
  if (!cmd || flags.help || cmd === 'help') { console.log(HELP); process.exit(0); }

  if (cmd === 'init') {
    if (!flags.account || !flags.device) die('need --account NAME and --device NAME');
    const n = TenfourNode.init(dir, { account: flags.account, device: flags.device });
    console.log(`New network created. This device is "${flags.device}" in account "${flags.account}" (admin).\nData: ${dir}\nNext: tenfour run`);
    void n;
  } else if (cmd === 'join') {
    if (!pos[0] || !flags.device) die('need CODE and --device NAME');
    TenfourNode.join(dir, pos[0], { device: flags.device, account: flags.account });
    console.log(`Joined. Now run "tenfour run" — membership is confirmed once this device syncs with any member.`);
  } else if (cmd === 'run') {
    lockOrDie();
    const cfgPeek = offline();
    const webUrl = `http://127.0.0.1:${cfgPeek.config.webPort}`;
    const node = new TenfourNode(dir, { webUrl });
    await node.start();
    await startWeb(node, node.config.webPort);
    node.log(`open ${webUrl}`);
    const bye = async () => { await node.stop(); process.exit(0); };
    process.on('SIGINT', bye);
    process.on('SIGTERM', bye);
  } else if (cmd === 'send') {
    if (!pos[0]) die('need a TITLE');
    if (flags.priority && !PRIORITIES.includes(flags.priority)) die('priority must be ' + PRIORITIES.join('|'));
    const body = { title: pos[0], message: pos[1] || '', priority: flags.priority || 'normal', to: flags.to ? flags.to.split(',').map((s) => s.trim()) : null, strict: !!flags.strict, ttlHours: Number(flags.ttl) || 72 };
    const r = (await viaDaemon('/api/send', body)) || offline().sendAlert(body);
    console.log('sent ' + r.id);
  } else if (cmd === 'ack') {
    const body = { id: pos[0], level: pos[1] || '10-4' };
    if (!(await viaDaemon('/api/receipt', body))) offline().sendReceipt(body.id, body.level);
    console.log('ok');
  } else if (cmd === 'invite') {
    const body = flags.account ? { kind: 'account', accountName: flags.account, role: flags.admin ? 'admin' : 'member' } : { kind: 'device' };
    const r = await viaDaemon('/api/invite', body);
    console.log(r ? r.code : offline().createInvite(body));
    console.error('\nOn the new device:  tenfour join <code> --device NAME' + (flags.account ? ` --account "${flags.account}"` : ''));
  } else if (cmd === 'status') {
    const v = (await viaDaemon('/api/state')) || offline().view();
    console.log(`me: ${v.me.accountName} / ${v.me.deviceName} ${v.me.member ? '' : '(not confirmed yet — needs to sync)'}`);
    for (const a of v.accounts) {
      console.log(`\n${a.name} [${a.role}]`);
      for (const d of a.devices.filter(Boolean)) console.log(`  ${d.revoked ? '✗' : d.online ? '●' : '○'} ${d.name}${d.me ? ' (this device)' : ''}  ${d.id}`);
    }
    console.log('\nrecent alerts:');
    for (const al of v.alerts.slice(0, 10)) {
      console.log(`  [${al.priority}] ${al.title} — ${al.from.account}/${al.from.deviceName}  id=${al.id}`);
      console.log('     ' + al.receipts.map((r) => `${r.deviceName}:${r.level}`).join('  '));
    }
  } else if (cmd === 'peer' && pos[0] === 'add') {
    if (!/^.+:\d+$/.test(pos[1] || '')) die('need HOST:PORT');
    const n = offline(); n.config.peers = [...new Set([...n.config.peers, pos[1]])]; n.saveConfig();
    console.log('added (restart the node to apply)');
  } else if (cmd === 'public-addr') {
    const n = offline(); n.config.publicAddr = pos[0] || null; n.saveConfig(); console.log('saved (restart the node to apply)');
  } else if (cmd === 'on-alert') {
    const n = offline(); n.config.onAlert = pos[0] || null; n.saveConfig(); console.log('saved (restart the node to apply)');
  } else if (cmd === 'install') {
    if (os.platform() !== 'darwin') die('install currently supports macOS only; on Linux use a systemd unit running "tenfour run"');
    const script = fileURLToPath(import.meta.url);
    const plist = path.join(os.homedir(), 'Library/LaunchAgents/com.tenfour.node.plist');
    const esc = (s) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;');
    fs.writeFileSync(plist, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>com.tenfour.node</string>
  <key>ProgramArguments</key><array><string>${esc(process.execPath)}</string><string>${esc(script)}</string><string>run</string><string>--data</string><string>${esc(dir)}</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>10</integer>
  <key>StandardOutPath</key><string>${esc(path.join(dir, 'tenfour.log'))}</string>
  <key>StandardErrorPath</key><string>${esc(path.join(dir, 'tenfour.log'))}</string>
</dict></plist>
`);
    console.log(`wrote ${plist}\nload it with:  launchctl bootstrap gui/$(id -u) ${plist}`);
  } else {
    console.log(HELP); process.exit(1);
  }
} catch (err) {
  die(err.message);
}
