// Finds other tenfour devices on the same local network with UDP broadcast.
// No internet, router config or DNS needed. The announcement only carries a
// network tag (a hash, not the key), the device id and the TCP port; the real
// authentication happens in the encrypted handshake.
import dgram from 'node:dgram';
import os from 'node:os';
import { EventEmitter } from 'node:events';

export const DISCOVERY_PORT = 47470;

export function lanAddresses() {
  const out = [];
  for (const list of Object.values(os.networkInterfaces())) {
    for (const i of list || []) {
      if (i.family !== 'IPv4' || i.internal) continue;
      const ip = i.address.split('.').map(Number);
      const mask = i.netmask.split('.').map(Number);
      out.push({ address: i.address, broadcast: ip.map((b, k) => (b | (~mask[k] & 255))).join('.') });
    }
  }
  return out;
}

export class Discovery extends EventEmitter {
  constructor({ tag, deviceId, tcpPort, port = DISCOVERY_PORT, interval = 5000, log = () => {} }) {
    super();
    Object.assign(this, { tag, deviceId, tcpPort, port, interval, log });
  }

  start() {
    this.stopped = false;
    const sock = dgram.createSocket({ type: 'udp4', reuseAddr: true });
    this.sock = sock;
    sock.on('error', (err) => {
      this.log('discovery error: ' + err.message + ' (retrying in 30s)');
      try { sock.close(); } catch {}
      clearInterval(this.timer);
      if (!this.stopped) this.retry = setTimeout(() => this.start(), 30_000);
    });
    sock.on('message', (msg, rinfo) => {
      try {
        const m = JSON.parse(msg.toString());
        if (m.t === 'tenfour' && m.net === this.tag && m.dev !== this.deviceId && Number.isInteger(m.port)) {
          this.emit('peer', { host: rinfo.address, port: m.port, dev: m.dev });
        }
      } catch { /* not ours */ }
    });
    sock.bind(this.port, () => {
      sock.setBroadcast(true);
      this.announce();
      this.timer = setInterval(() => this.announce(), this.interval);
    });
  }

  announce() {
    const msg = Buffer.from(JSON.stringify({ t: 'tenfour', net: this.tag, dev: this.deviceId, port: this.tcpPort }));
    const targets = new Set(['255.255.255.255', ...lanAddresses().map((a) => a.broadcast)]);
    for (const t of targets) this.sock.send(msg, this.port, t, () => {});
  }

  stop() {
    this.stopped = true;
    clearInterval(this.timer);
    clearTimeout(this.retry);
    try { this.sock?.close(); } catch {}
  }
}
