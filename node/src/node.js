// A tenfour node: one per device. Every node is equal — it stores, verifies,
// relays and (if it is a recipient) alarms. There is no server.
import fs from 'node:fs';
import path from 'node:path';
import net from 'node:net';
import { EventEmitter } from 'node:events';
import {
  b64, unb64, sha256, canonical, sign, verify, newSignKeys, newBoxKeys,
  deviceIdFor, randomBytes, sealFor, openSealed,
} from './crypto.js';
import { Store } from './store.js';
import { computeMembership, shareMode, stubOf, MEMBERSHIP_TYPES } from './membership.js';
import { Channel, networkTag } from './transport.js';
import { Discovery, lanAddresses } from './discovery.js';
import { Alarm } from './alarm.js';

export const LEVELS = ['none', 'received', 'shown', 'read', '10-4'];
export const PRIORITIES = ['low', 'normal', 'high', 'critical'];
const MAX_ENTRY_BYTES = 64 * 1024;
const PRESENCE_EVERY = 15_000;
const RESYNC_EVERY = 60_000;
const DEFAULT_CONFIG = { port: 47474, webPort: 47480, peers: [], publicAddr: null, discovery: true, alarm: true, onAlert: null };

const readJson = (f, d) => { try { return JSON.parse(fs.readFileSync(f, 'utf8')); } catch { return d; } };
function writeJsonAtomic(file, obj, mode = 0o600) {
  const tmp = file + '.tmp';
  fs.writeFileSync(tmp, JSON.stringify(obj, null, 2), { mode });
  fs.renameSync(tmp, file);
}

function entryId(e) {
  const { id, ...rest } = e;
  return b64(sha256(canonical(rest)));
}
function signingBytes(e) {
  const { id, sig, ...rest } = e;
  return canonical(rest);
}
const isPrivateIp = (ip) => /^(10\.|127\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|169\.254\.|100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.|fe80:|fc|fd|::1$)/i.test(ip);

export class TenfourNode extends EventEmitter {
  constructor(dir, opts = {}) {
    super();
    this.dir = dir;
    this.opts = { alarm: true, discovery: true, ...opts };
    this.log = opts.log || ((m) => console.log(new Date().toISOString(), m));
    this.id = readJson(path.join(dir, 'identity.json'), null);
    if (!this.id) throw new Error(`No identity in ${dir}. Run "tenfour init" or "tenfour join" first.`);
    this.config = { ...DEFAULT_CONFIG, ...readJson(path.join(dir, 'config.json'), {}) };
    this.networkKey = unb64(this.id.networkKey);
    this.me = this.id.deviceId;
    this.store = new Store(dir);
    this.conns = new Map();     // deviceId -> Channel
    this.dialing = new Map();   // "host:port" -> Channel (in progress or open)
    this.lastDial = new Map();  // "host:port" -> ms
    this.pending = new Map();   // author -> [entries waiting for that author's first entry]
    this.presence = new Map(Object.entries(readJson(path.join(dir, 'presence.json'), {})));
    this.receipts = new Map();  // alertId -> Map(deviceId -> level index)
    this.decrypted = new Map();
    this.lastRing = new Map();
    for (const e of this.store.all()) if (e.type === 'receipt') this._indexReceipt(e);
    this.mem = computeMembership(this.store, this.id.networkGenesis);
  }

  saveConfig() { writeJsonAtomic(path.join(this.dir, 'config.json'), this.config, 0o644); }

  // ---------- creating a network / joining one ----------

  static init(dir, { account, device }) {
    fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
    if (fs.existsSync(path.join(dir, 'identity.json'))) throw new Error(`${dir} already has an identity`);
    const keys = { sign: newSignKeys(), box: newBoxKeys() };
    const deviceId = deviceIdFor(keys.sign.pub);
    const e = { v: 1, author: deviceId, seq: 1, prev: null, ts: Date.now(), type: 'genesis', audience: null, carry: 'any', expires: null,
      body: { accountName: account, deviceName: device, keys: { sign: keys.sign.pub, box: keys.box.pub } } };
    e.sig = sign(keys.sign, signingBytes(e));
    e.id = entryId(e);
    writeJsonAtomic(path.join(dir, 'identity.json'), { deviceId, deviceName: device, ...keys, networkKey: b64(randomBytes(32)), networkGenesis: e.id });
    new Store(dir).append(e);
    return new TenfourNode(dir, { alarm: false, discovery: false });
  }

  static join(dir, code, { device, account }) {
    const inv = decodeInvite(code);
    fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
    if (fs.existsSync(path.join(dir, 'identity.json'))) throw new Error(`${dir} already has an identity`);
    const keys = { sign: newSignKeys(), box: newBoxKeys() };
    const deviceId = deviceIdFor(keys.sign.pub);
    const e = { v: 1, author: deviceId, seq: 1, prev: null, ts: Date.now(), type: 'join', audience: null, carry: 'any', expires: null,
      body: { invite: inv.i, token: inv.t, deviceName: device, accountName: account || undefined, keys: { sign: keys.sign.pub, box: keys.box.pub } } };
    e.sig = sign(keys.sign, signingBytes(e));
    e.id = entryId(e);
    writeJsonAtomic(path.join(dir, 'identity.json'), { deviceId, deviceName: device, ...keys, networkKey: inv.k, networkGenesis: inv.g });
    writeJsonAtomic(path.join(dir, 'config.json'), { peers: inv.p || [] }, 0o644);
    new Store(dir).append(e);
    return new TenfourNode(dir, { alarm: false, discovery: false });
  }

  // ---------- writing to my own log ----------

  _append(type, body, { audience = null, carry = 'any', expires = null } = {}) {
    const last = this.store.last(this.me);
    const e = { v: 1, author: this.me, seq: last ? last.seq + 1 : 1, prev: last ? last.id : null, ts: Date.now(),
      type, audience, carry, expires, body };
    e.sig = sign(this.id.sign, signingBytes(e));
    e.id = entryId(e);
    if (!this._accept(e, null)) throw new Error('failed to store own entry');
    return e;
  }

  myAccount() { return this.mem.accountOf(this.me); }

  createInvite({ kind = 'device', role = 'member', accountName, ttlHours = 72 } = {}) {
    if (!this.mem.isActive(this.me)) throw new Error('this device is not a confirmed member yet (sync first)');
    if (kind === 'account' && this.mem.accounts.get(this.myAccount()).role !== 'admin') throw new Error('only admin accounts can invite new accounts');
    const token = b64(randomBytes(24));
    const e = this._append('invite', { kind, role, accountName, tokenHash: b64(sha256(token)), expires: Date.now() + ttlHours * 3600_000 });
    const port = this.boundPort || this.config.port;
    const peers = [...new Set([...lanAddresses().map((a) => `${a.address}:${port}`), ...(this.config.publicAddr ? [this.config.publicAddr] : []), ...this.config.peers])];
    return encodeInvite({ k: this.id.networkKey, g: this.id.networkGenesis, i: e.id, t: token, p: peers });
  }

  revokeDevice(deviceId) { return this._append('revoke', { device: deviceId }); }

  resolveAccounts(names) {
    return names.map((n) => {
      const hit = [...this.mem.accounts.values()].find((a) => a.id === n || a.name.toLowerCase() === String(n).toLowerCase());
      if (!hit) throw new Error(`unknown account: ${n}`);
      return hit.id;
    });
  }

  sendAlert({ title, message = '', priority = 'normal', to = null, strict = false, ttlHours = 72 }) {
    if (!title) throw new Error('title required');
    if (!PRIORITIES.includes(priority)) throw new Error('priority must be one of ' + PRIORITIES.join(', '));
    if (!this.mem.isActive(this.me)) throw new Error('this device is not a confirmed member yet (sync first)');
    const mine = this.myAccount();
    const audience = to && to.length ? [...new Set([...this.resolveAccounts(to), mine])] : null;
    const devs = audience ? audience.flatMap((a) => this.mem.activeDevicesOf(a)) : [...this.mem.devices.values()].filter((d) => !d.revoked);
    const sealed = sealFor(devs.map((d) => ({ id: d.id, box: d.box })), { author: this.me, title, message, priority, sentAt: Date.now() });
    return this._append('alert', { sealed }, {
      audience, carry: audience && strict ? 'audience' : 'any', expires: Date.now() + ttlHours * 3600_000,
    });
  }

  receiptLevel(alertId, dev = this.me) { return this.receipts.get(alertId)?.get(dev) ?? 0; }

  sendReceipt(alertId, level) {
    const idx = LEVELS.indexOf(level);
    if (idx < 1) throw new Error('level must be one of ' + LEVELS.slice(1).join(', '));
    const alert = this.store.getById(alertId);
    if (!alert || alert.withheld || alert.type !== 'alert') throw new Error('unknown alert');
    if (this.receiptLevel(alertId) >= idx) return null;
    // Receipts travel under the same rules as the alert they answer.
    return this._append('receipt', { alert: alertId, level }, { audience: alert.audience, carry: alert.carry, expires: alert.expires });
  }

  readAlert(e) {
    if (this.decrypted.has(e.id)) return this.decrypted.get(e.id);
    const c = openSealed({ id: this.me, box: this.id.box }, e.body?.sealed);
    const ok = c && c.author === e.author && typeof c.title === 'string' ? c : null;
    if (ok) this.decrypted.set(e.id, ok);
    return ok;
  }

  // ---------- receiving ----------

  _indexReceipt(e) {
    const lvl = LEVELS.indexOf(e.body?.level);
    if (lvl < 1) return;
    let m = this.receipts.get(e.body.alert);
    if (!m) { m = new Map(); this.receipts.set(e.body.alert, m); }
    if ((m.get(e.author) ?? 0) < lvl) m.set(e.author, lvl);
  }

  // Returns true if the entry was new and stored.
  _accept(e, from) {
    if (!e || typeof e !== 'object' || typeof e.author !== 'string' || !Number.isInteger(e.seq) || e.seq < 1 || typeof e.id !== 'string') return false;
    const cur = this.store.get(e.author, e.seq);

    if (e.withheld) {
      if (cur) return false;
      if (!this.store.append(stubOf(e))) return false;
      this._forward(e, from);
      return true;
    }

    if (JSON.stringify(e).length > MAX_ENTRY_BYTES) return false;
    if (cur && !cur.withheld) {
      if (cur.id !== e.id) this.log(`conflict: ${e.author}#${e.seq} has two versions (ignored the new one)`);
      return false;
    }
    let pub;
    if (e.seq === 1) {
      if (!['genesis', 'join'].includes(e.type) || deviceIdFor(e.body?.keys?.sign || '') !== e.author) return false;
      pub = e.body.keys.sign;
    } else {
      const first = this.store.get(e.author, 1);
      if (!first || first.withheld) {
        const list = this.pending.get(e.author) || [];
        if (list.length < 5000) list.push(e);
        this.pending.set(e.author, list);
        return false;
      }
      pub = first.body.keys.sign;
    }
    if (entryId(e) !== e.id || !verify(pub, signingBytes(e), e.sig)) return false;
    if (cur?.withheld && cur.id !== e.id) return false;
    const before = this.store.get(e.author, e.seq - 1);
    if (e.seq > 1 && before && before.id !== e.prev) { this.log(`fork detected for ${e.author}#${e.seq}; rejected`); return false; }

    if (!this.store.append(e)) return false;

    if (MEMBERSHIP_TYPES.has(e.type)) {
      const wasActive = new Set([...this.mem.devices.values()].filter((d) => !d.revoked).map((d) => d.id));
      this.mem = computeMembership(this.store, this.id.networkGenesis);
      const nowActive = [...this.mem.devices.values()].filter((d) => !d.revoked).map((d) => d.id);
      if (nowActive.length !== wasActive.size || nowActive.some((d) => !wasActive.has(d))) {
        // Someone became (or stopped being) a member: what we may share changed.
        for (const c of this.conns.values()) this._sendHello(c, false);
      }
    }
    if (e.type === 'receipt') this._indexReceipt(e);

    this._forward(e, from);
    if (e.seq === 1 && this.pending.has(e.author)) {
      const list = this.pending.get(e.author).sort((a, b) => a.seq - b.seq);
      this.pending.delete(e.author);
      for (const p of list) this._accept(p, from);
    }
    if (e.type === 'alert') this._handleAlert(e);
    this.emit('change', e);
    return true;
  }

  _handleAlert(e) {
    if (e.author === this.me) return;
    const c = this.readAlert(e);
    if (!c) return; // not addressed to this device (we just carry it)
    if (e.expires && Date.now() > e.expires) return;
    if (this.receiptLevel(e.id) < 1) this.sendReceipt(e.id, 'received');
    if (this.receiptLevel(e.id) < 2 && this.started) {
      this._ring(e, c, false);
      this.sendReceipt(e.id, 'shown');
    }
  }

  _ring(e, c, repeat) {
    this.lastRing.set(e.id, Date.now());
    const acct = this.mem.accounts.get(this.mem.accountOf(e.author));
    const dev = this.mem.devices.get(e.author);
    this.alarm?.ring(e, { ...c, fromName: `${acct?.name ?? '?'} (${dev?.name ?? e.author.slice(0, 6)})` }, { repeat });
    this.emit('ring', e, c, repeat);
  }

  // Keep nagging until a human on this device has read it.
  _escalate() {
    const now = Date.now();
    for (const e of this.store.all()) {
      if (e.withheld || e.type !== 'alert' || e.author === this.me) continue;
      if (e.expires && now > e.expires) continue;
      const c = this.readAlert(e);
      if (!c) continue;
      const lvl = this.receiptLevel(e.id);
      if (lvl < 2) { this._ring(e, c, false); this.sendReceipt(e.id, 'shown'); continue; }
      if (lvl >= 3 || now - e.ts > 24 * 3600_000) continue;
      const gap = c.priority === 'critical' ? 20_000 : c.priority === 'high' ? 120_000 : null;
      if (gap && now - (this.lastRing.get(e.id) || 0) >= gap) this._ring(e, c, true);
    }
  }

  _forward(e, from) {
    for (const c of this.conns.values()) {
      if (c === from) continue;
      const mode = shareMode(e, c.peer, this.mem);
      if (mode === 'full') c.send({ t: 'entries', list: [e] });
      else if (mode === 'stub') c.send({ t: 'entries', list: [stubOf(e)] });
    }
  }

  // ---------- sync protocol ----------

  _sendHello(c, reply) {
    c.send({ t: 'hello', reply, have: this.store.haveMap(), withheld: this.store.withheld() });
  }

  _onHello(c, m) {
    const out = [];
    const have = m.have && typeof m.have === 'object' ? m.have : {};
    for (const a of this.store.authors()) {
      const last = this.store.last(a);
      for (let s = (Number(have[a]) || 0) + 1; s <= last.seq; s++) {
        const e = this.store.get(a, s);
        if (!e) continue;
        const mode = shareMode(e, c.peer, this.mem);
        if (mode === 'full') out.push(e); else if (mode === 'stub') out.push(stubOf(e));
      }
    }
    // They hold stubs; send the real thing if they are now allowed to have it.
    for (const [a, s] of Array.isArray(m.withheld) ? m.withheld : []) {
      const e = this.store.get(a, s);
      if (e && !e.withheld && shareMode(e, c.peer, this.mem) === 'full') out.push(e);
    }
    for (let i = 0; i < out.length; i += 200) c.send({ t: 'entries', list: out.slice(i, i + 200) });
    if (!m.reply) this._sendHello(c, true);
  }

  _onMessage(c, m) {
    if (!m || typeof m !== 'object') return;
    if (m.t === 'hello') this._onHello(c, m);
    else if (m.t === 'entries' && Array.isArray(m.list)) {
      for (const e of [...m.list].sort((a, b) => a.seq - b.seq)) this._accept(e, c);
    } else if (m.t === 'presence') this._onPresence(m.p, c);
    else if (m.t === 'ping') c.send({ t: 'pong' });
  }

  // ---------- presence (who is online, and how they're linked) ----------

  _makePresence() {
    const port = this.boundPort || this.config.port;
    const p = {
      dev: this.me, ts: Date.now(),
      links: [...this.conns.values()].map((c) => ({ dev: c.peer, via: isPrivateIp(c.remoteAddress) ? 'lan' : 'wan' })),
      addrs: [...lanAddresses().map((a) => `${a.address}:${port}`), ...(this.config.publicAddr ? [this.config.publicAddr] : [])],
    };
    p.sig = sign(this.id.sign, canonical(p));
    return p;
  }

  _onPresence(p, from) {
    if (!p || typeof p.dev !== 'string' || typeof p.ts !== 'number') return;
    if (p.ts > Date.now() + 5 * 60_000) return;
    const cur = this.presence.get(p.dev);
    if (cur && cur.ts >= p.ts) return;
    const first = this.store.get(p.dev, 1);
    if (!first || first.withheld) return;
    const { sig, ...rest } = p;
    if (!verify(first.body.keys.sign, canonical(rest), sig)) return;
    this.presence.set(p.dev, p);
    for (const c of this.conns.values()) if (c !== from && this.mem.isActive(c.peer)) c.send({ t: 'presence', p });
    this.emit('change');
  }

  _tickPresence() {
    const p = this._makePresence();
    this.presence.set(this.me, p);
    for (const c of this.conns.values()) if (this.mem.isActive(c.peer)) c.send({ t: 'presence', p });
    try { writeJsonAtomic(path.join(this.dir, 'presence.json'), Object.fromEntries(this.presence), 0o600); } catch {}
    this.emit('change');
  }

  // ---------- connections ----------

  _adopt(c, addrKey) {
    c.on('open', () => {
      if (c.peer === this.me) return c.close();
      const existing = this.conns.get(c.peer);
      if (existing && !existing.closed) {
        // Both sides dialed each other: keep the link started by the smaller id.
        const initOf = (ch) => (ch.initiator ? this.me : ch.peer);
        const keepNew = initOf(c) < initOf(existing);
        if (!keepNew) return c.close();
        existing.close();
      }
      this.conns.set(c.peer, c);
      this.log(`linked with ${this.mem.devices.get(c.peer)?.name || c.peer.slice(0, 8)} (${c.remoteAddress})`);
      this._sendHello(c, false);
      for (const p of this.presence.values()) if (this.mem.isActive(c.peer)) c.send({ t: 'presence', p });
      this.emit('change');
    });
    c.on('message', (m) => { try { this._onMessage(c, m); } catch (err) { this.log('message error: ' + err.message); } });
    c.on('close', () => {
      if (addrKey && this.dialing.get(addrKey) === c) this.dialing.delete(addrKey);
      if (c.peer && this.conns.get(c.peer) === c) { this.conns.delete(c.peer); this.emit('change'); }
    });
  }

  dial(host, port) {
    const key = `${host}:${port}`;
    if (this.dialing.has(key) || this.stopping) return;
    this.lastDial.set(key, Date.now());
    const sock = net.connect({ host, port, timeout: 5000 });
    sock.once('timeout', () => sock.destroy(new Error('connect timeout')));
    sock.once('connect', () => sock.setTimeout(0));
    const c = new Channel(sock, { initiator: true, networkKey: this.networkKey, identity: { deviceId: this.me, sign: this.id.sign } });
    this.dialing.set(key, c);
    this._adopt(c, key);
    return c;
  }

  _dialKnown() {
    const now = Date.now();
    const want = [];
    for (const p of this.config.peers) want.push([p, 10_000]);
    // Addresses other devices advertised (e.g. a relay someone else configured).
    for (const [dev, p] of this.presence) {
      if (dev === this.me || this.conns.has(dev) || !Array.isArray(p.addrs)) continue;
      for (const a of p.addrs.slice(0, 8)) want.push([a, 60_000]);
    }
    for (const [addr, gap] of want) {
      const m = /^(.+):(\d+)$/.exec(addr);
      if (!m || this.dialing.has(addr)) continue;
      if (now - (this.lastDial.get(addr) || 0) < gap) continue;
      this.dial(m[1].replace(/^\[|\]$/g, ''), Number(m[2]));
    }
  }

  async start({ host = '0.0.0.0' } = {}) {
    this.stopping = false;
    this.server = net.createServer((sock) => {
      const c = new Channel(sock, { initiator: false, networkKey: this.networkKey, identity: { deviceId: this.me, sign: this.id.sign } });
      this._adopt(c, null);
    });
    await new Promise((res, rej) => { this.server.once('error', rej); this.server.listen(this.config.port, host, res); });
    this.boundPort = this.server.address().port;
    this.alarm = new Alarm({ enabled: this.opts.alarm && this.config.alarm !== false, webUrl: this.opts.webUrl, onAlert: this.config.onAlert, log: this.log });
    if (this.opts.discovery && this.config.discovery) {
      this.discovery = new Discovery({ tag: networkTag(this.networkKey), deviceId: this.me, tcpPort: this.boundPort, log: this.log });
      this.discovery.on('peer', ({ host: h, port, dev }) => { if (!this.conns.has(dev) && Date.now() - (this.lastDial.get(`${h}:${port}`) || 0) > 3000) this.dial(h, port); });
      this.discovery.start();
    }
    this.started = true;
    this.timers = [
      setInterval(() => this._dialKnown(), 2000),
      setInterval(() => this._tickPresence(), PRESENCE_EVERY),
      setInterval(() => { for (const c of this.conns.values()) this._sendHello(c, false); }, RESYNC_EVERY),
      setInterval(() => { for (const c of this.conns.values()) c.send({ t: 'ping' }); }, 20_000),
      setInterval(() => this._escalate(), 5000),
    ];
    this._dialKnown();
    this._tickPresence();
    this._escalate(); // anything that arrived while we were down
    this.log(`tenfour node ${this.id.deviceName} (${this.me}) listening on ${host}:${this.boundPort}`);
    return this;
  }

  async stop() {
    this.stopping = true;
    this.started = false;
    for (const t of this.timers || []) clearInterval(t);
    this.discovery?.stop();
    for (const c of [...this.conns.values(), ...this.dialing.values()]) c.close();
    await new Promise((r) => (this.server ? this.server.close(() => r()) : r()));
  }

  // ---------- read model for UI / CLI ----------

  view() {
    const mem = this.mem;
    const now = Date.now();
    const devName = (d) => mem.devices.get(d)?.name || d.slice(0, 6);
    const acctName = (a) => mem.accounts.get(a)?.name || '?';
    const alerts = [];
    for (const e of this.store.all()) {
      if (e.withheld || e.type !== 'alert') continue;
      const c = this.readAlert(e);
      if (!c) continue;
      const recips = Object.keys(e.body.sealed.keys).filter((d) => d !== e.author);
      alerts.push({
        id: e.id, ts: e.ts, expires: e.expires, mine: e.author === this.me,
        from: { device: e.author, deviceName: devName(e.author), account: acctName(mem.accountOf(e.author)) },
        title: c.title, message: c.message, priority: c.priority,
        to: e.audience ? e.audience.map(acctName) : null, strict: e.carry === 'audience',
        myLevel: LEVELS[this.receiptLevel(e.id)],
        receipts: recips.map((d) => ({ device: d, deviceName: devName(d), account: acctName(mem.accountOf(d)), level: LEVELS[this.receiptLevel(e.id, d)] })),
      });
    }
    alerts.sort((a, b) => b.ts - a.ts);
    const nodes = [...mem.devices.values()].map((d) => {
      const p = this.presence.get(d.id);
      return { id: d.id, name: d.name, account: acctName(d.account), revoked: d.revoked, me: d.id === this.me,
        lastSeen: d.id === this.me ? now : p?.ts ?? null, online: d.id === this.me || this.conns.has(d.id) || (p && now - p.ts < 3 * PRESENCE_EVERY) };
    });
    const links = [];
    const seen = new Set();
    for (const p of this.presence.values()) {
      if (now - p.ts > 3 * PRESENCE_EVERY && p.dev !== this.me) continue;
      for (const l of p.links || []) {
        const k = [p.dev, l.dev].sort().join('|');
        if (!seen.has(k)) { seen.add(k); links.push({ a: p.dev, b: l.dev, via: l.via }); }
      }
    }
    // Timeline markers: when each account/device joined or was removed, so
    // everyone can see that alerts before that point never went to them.
    const events = [];
    for (const d of mem.devices.values()) {
      const first = this.store.get(d.id, 1);
      if (!first || first.withheld) continue;
      const newAccount = first.type === 'genesis' || first.id === d.account;
      events.push({ kind: first.type === 'genesis' ? 'created' : newAccount ? 'account-joined' : 'device-added',
        ts: first.ts, device: d.id, deviceName: d.name, account: acctName(d.account) });
    }
    const removed = new Set();
    for (const e of this.store.all()) {
      if (e.withheld || e.type !== 'revoke' || removed.has(e.body?.device) || !mem.devices.get(e.body?.device)?.revoked) continue;
      removed.add(e.body.device);
      events.push({ kind: 'device-removed', ts: e.ts, device: e.body.device, deviceName: devName(e.body.device), account: acctName(mem.accountOf(e.body.device)),
        by: acctName(mem.accountOf(e.author)) });
    }
    events.sort((a, b) => b.ts - a.ts);
    return {
      events,
      me: { device: this.me, deviceName: this.id.deviceName, account: this.myAccount(), accountName: acctName(this.myAccount()), member: mem.isActive(this.me),
        admin: mem.accounts.get(this.myAccount())?.role === 'admin' },
      accounts: [...mem.accounts.values()].map((a) => ({ id: a.id, name: a.name, role: a.role,
        devices: [...a.devices].map((d) => nodes.find((n) => n.id === d)) })),
      alerts: alerts.slice(0, 300),
      graph: { nodes, links },
      linked: [...this.conns.keys()],
    };
  }
}

export function encodeInvite(obj) { return 'tenfour1.' + b64(JSON.stringify(obj)); }
export function decodeInvite(code) {
  const s = String(code).trim();
  if (!s.startsWith('tenfour1.')) throw new Error('not a tenfour invite code');
  const o = JSON.parse(unb64(s.slice(9)).toString());
  if (!o.k || !o.g || !o.i || !o.t) throw new Error('invite code is incomplete');
  return o;
}
