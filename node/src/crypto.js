// All cryptography lives here. Only Node's built-in `crypto` module is used:
// Ed25519 (signatures), X25519 (key agreement), HKDF-SHA256, AES-256-GCM.
import crypto from 'node:crypto';

export const b64 = (buf) => Buffer.from(buf).toString('base64url');
export const unb64 = (s) => Buffer.from(String(s), 'base64url');
export const sha256 = (data) => crypto.createHash('sha256').update(data).digest();
export const randomBytes = (n) => crypto.randomBytes(n);

// Deterministic JSON: sorted keys, undefined dropped. Everything that is
// signed or hashed goes through this so every device computes the same bytes.
export function canonical(v) {
  if (v === null || typeof v !== 'object') return JSON.stringify(v);
  if (Array.isArray(v)) return '[' + v.map(canonical).join(',') + ']';
  return '{' + Object.keys(v).filter((k) => v[k] !== undefined).sort()
    .map((k) => JSON.stringify(k) + ':' + canonical(v[k])).join(',') + '}';
}

function newPair(kind) {
  const { privateKey } = crypto.generateKeyPairSync(kind);
  const j = privateKey.export({ format: 'jwk' });
  return { pub: j.x, priv: j.d };
}
export const newSignKeys = () => newPair('ed25519');
export const newBoxKeys = () => newPair('x25519');

const okpPub = (crv, x) => crypto.createPublicKey({ key: { kty: 'OKP', crv, x }, format: 'jwk' });
const okpPriv = (crv, k) => crypto.createPrivateKey({ key: { kty: 'OKP', crv, x: k.pub, d: k.priv }, format: 'jwk' });

export function sign(keys, data) {
  return b64(crypto.sign(null, Buffer.from(data), okpPriv('Ed25519', keys)));
}
export function verify(pub, data, sig) {
  try { return crypto.verify(null, Buffer.from(data), okpPub('Ed25519', pub), unb64(sig)); }
  catch { return false; }
}

// A device id is derived from its signing key, so it can't be claimed by anyone else.
export const deviceIdFor = (signPub) => b64(sha256(unb64(signPub))).slice(0, 22);

export function dh(mine, theirPub) {
  return crypto.diffieHellman({ privateKey: okpPriv('X25519', mine), publicKey: okpPub('X25519', theirPub) });
}
export function hkdf(ikm, salt, info, len = 32) {
  return Buffer.from(crypto.hkdfSync('sha256', ikm, salt, Buffer.from(info), len));
}

export function aeadSeal(key, plaintext, iv = crypto.randomBytes(12)) {
  const c = crypto.createCipheriv('aes-256-gcm', key, iv);
  const ct = Buffer.concat([c.update(plaintext), c.final()]);
  return Buffer.concat([iv, ct, c.getAuthTag()]);
}
export function aeadOpen(key, box) {
  if (box.length < 28) throw new Error('ciphertext too short');
  const d = crypto.createDecipheriv('aes-256-gcm', key, box.subarray(0, 12));
  d.setAuthTag(box.subarray(box.length - 16));
  return Buffer.concat([d.update(box.subarray(12, box.length - 16)), d.final()]);
}

// Encrypt one object for many devices: a random content key encrypts the
// payload once, and that key is wrapped separately for each recipient device.
export function sealFor(recipients, obj) {
  const contentKey = crypto.randomBytes(32);
  const eph = newBoxKeys();
  const keys = {};
  for (const r of recipients) {
    const wk = hkdf(dh(eph, r.box), unb64(eph.pub), 'tenfour/wrap/' + r.id);
    keys[r.id] = b64(aeadSeal(wk, contentKey));
  }
  return { eph: eph.pub, keys, data: b64(aeadSeal(contentKey, Buffer.from(JSON.stringify(obj)))) };
}
export function openSealed(me, sealed) {
  const wrapped = sealed?.keys?.[me.id];
  if (!wrapped) return null;
  try {
    const wk = hkdf(dh(me.box, sealed.eph), unb64(sealed.eph), 'tenfour/wrap/' + me.id);
    const contentKey = aeadOpen(wk, unb64(wrapped));
    return JSON.parse(aeadOpen(contentKey, unb64(sealed.data)).toString());
  } catch { return null; }
}
