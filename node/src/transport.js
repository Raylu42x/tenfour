// Encrypted, authenticated TCP link between two devices.
//
// Handshake (1 round trip + auth):
//   I -> R  {v, net, eph, n}        plaintext; `net` lets R drop other networks early
//   R -> I  {eph, n}
//   both derive keys = HKDF(X25519(eph_i, eph_r), salt = network key, info = transcript)
//   both send {dev, pub, sig(transcript)} encrypted
// Without the network key you cannot derive the session keys, and the
// signature proves which device is on the other end. Fresh ephemeral keys per
// connection give forward secrecy. After that every frame is AES-256-GCM with a
// counter nonce, so frames can't be replayed, reordered or altered.
import crypto from 'node:crypto';
import { EventEmitter } from 'node:events';
import { newBoxKeys, dh, hkdf, sign, verify, deviceIdFor, sha256, b64, unb64 } from './crypto.js';

const MAX_FRAME = 16 * 1024 * 1024;
const HANDSHAKE_TIMEOUT = 10_000;
const IDLE_TIMEOUT = 75_000;

export const networkTag = (networkKey) =>
  crypto.createHmac('sha256', networkKey).update('tenfour/net-tag').digest('hex').slice(0, 16);

export class Channel extends EventEmitter {
  constructor(socket, { initiator, networkKey, identity }) {
    super();
    this.socket = socket;
    this.initiator = initiator;
    this.networkKey = networkKey;
    this.identity = identity;
    this.state = initiator ? 'wait-h2' : 'wait-h1';
    this.peer = null;
    this.sendCtr = 0n;
    this.recvCtr = 0n;
    this.buf = Buffer.alloc(0);
    this.closed = false;

    socket.setNoDelay(true);
    socket.setKeepAlive(true, 15_000);
    socket.on('data', (d) => this._onData(d));
    socket.on('error', (err) => this.close(err));
    socket.on('close', () => this.close());
    this.hsTimer = setTimeout(() => this.close(new Error('handshake timeout')), HANDSHAKE_TIMEOUT);
    this._touch();

    if (initiator) {
      this.eph = newBoxKeys();
      this.h1 = Buffer.from(JSON.stringify({ v: 1, net: networkTag(networkKey), eph: this.eph.pub, n: b64(crypto.randomBytes(16)) }));
      this._writeFrame(this.h1);
    }
  }

  get remoteAddress() { return (this.socket.remoteAddress || '').replace(/^::ffff:/, ''); }

  _touch() {
    clearTimeout(this.idleTimer);
    this.idleTimer = setTimeout(() => this.close(new Error('idle timeout')), IDLE_TIMEOUT);
    this.idleTimer.unref?.();
  }

  _writeFrame(payload) {
    if (this.closed) return;
    const h = Buffer.alloc(4);
    h.writeUInt32BE(payload.length);
    this.socket.write(Buffer.concat([h, payload]));
  }

  _onData(d) {
    this.buf = Buffer.concat([this.buf, d]);
    while (this.buf.length >= 4 && !this.closed) {
      const n = this.buf.readUInt32BE(0);
      if (n > MAX_FRAME) return this.close(new Error('frame too large'));
      if (this.buf.length < 4 + n) break;
      const frame = this.buf.subarray(4, 4 + n);
      this.buf = this.buf.subarray(4 + n);
      try { this._onFrame(frame); } catch (err) { return this.close(err); }
    }
  }

  _derive(h1, h2, theirEph) {
    const okm = hkdf(dh(this.eph, theirEph), this.networkKey, 'tenfour/1/' + sha256(Buffer.concat([h1, h2])).toString('hex'), 64);
    const c2s = okm.subarray(0, 32), s2c = okm.subarray(32);
    this.sendKey = this.initiator ? c2s : s2c;
    this.recvKey = this.initiator ? s2c : c2s;
    this.transcript = sha256(Buffer.concat([h1, h2])).toString('hex');
    const id = this.identity;
    this._sendEnc({ dev: id.deviceId, pub: id.sign.pub, sig: sign(id.sign, this.transcript + (this.initiator ? 'I' : 'R')) });
  }

  _nonce(ctr) { const iv = Buffer.alloc(12); iv.writeBigUInt64BE(ctr, 4); return iv; }

  _sendEnc(obj) {
    const iv = this._nonce(this.sendCtr++);
    const c = crypto.createCipheriv('aes-256-gcm', this.sendKey, iv);
    const ct = Buffer.concat([c.update(JSON.stringify(obj)), c.final(), c.getAuthTag()]);
    this._writeFrame(ct);
  }

  _openEnc(frame) {
    if (frame.length < 16) throw new Error('short frame');
    const d = crypto.createDecipheriv('aes-256-gcm', this.recvKey, this._nonce(this.recvCtr++));
    d.setAuthTag(frame.subarray(frame.length - 16));
    return JSON.parse(Buffer.concat([d.update(frame.subarray(0, frame.length - 16)), d.final()]).toString());
  }

  _onFrame(frame) {
    this._touch();
    if (this.state === 'wait-h1') {
      const h = JSON.parse(frame.toString());
      if (h.v !== 1 || h.net !== networkTag(this.networkKey) || typeof h.eph !== 'string') throw new Error('not our network');
      this.eph = newBoxKeys();
      const h2 = Buffer.from(JSON.stringify({ eph: this.eph.pub, n: b64(crypto.randomBytes(16)) }));
      this._writeFrame(h2);
      this.state = 'wait-auth';
      this._derive(frame, h2, h.eph);
    } else if (this.state === 'wait-h2') {
      const h = JSON.parse(frame.toString());
      this.state = 'wait-auth';
      this._derive(this.h1, frame, h.eph);
    } else if (this.state === 'wait-auth') {
      const a = this._openEnc(frame);
      if (deviceIdFor(a.pub) !== a.dev) throw new Error('device id mismatch');
      if (!verify(a.pub, this.transcript + (this.initiator ? 'R' : 'I'), a.sig)) throw new Error('bad auth signature');
      this.peer = a.dev;
      this.state = 'open';
      clearTimeout(this.hsTimer);
      this.emit('open');
    } else if (this.state === 'open') {
      this.emit('message', this._openEnc(frame));
    }
  }

  send(obj) { if (this.state === 'open' && !this.closed) this._sendEnc(obj); }

  close(err) {
    if (this.closed) return;
    this.closed = true;
    clearTimeout(this.hsTimer);
    clearTimeout(this.idleTimer);
    this.socket.destroy();
    this.emit('close', err);
  }
}
