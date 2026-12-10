// Who is in the network is not stored anywhere central: it is recomputed on
// every device from signed membership entries that spread like everything else.
// So adding an account or device only needs to reach ONE device; the rest learn
// it by syncing. Every device applies the same rules and gets the same answer.
import { sha256, b64 } from './crypto.js';

export const MEMBERSHIP_TYPES = new Set(['genesis', 'join', 'invite', 'revoke']);

export function computeMembership(store, networkGenesisId) {
  const accounts = new Map(); // id -> {id, name, role, devices:Set}
  const devices = new Map();  // id -> {id, name, account, sign, box, revoked}
  const invites = new Map();

  const genesis = store.getById(networkGenesisId);
  if (genesis && !genesis.withheld && genesis.type === 'genesis' && genesis.seq === 1) {
    accounts.set(genesis.id, { id: genesis.id, name: genesis.body.accountName, role: 'admin', devices: new Set([genesis.author]) });
    devices.set(genesis.author, deviceRec(genesis, genesis.id));
  }

  const todo = [...store.all()]
    .filter((e) => !e.withheld && MEMBERSHIP_TYPES.has(e.type) && e.type !== 'genesis')
    .sort((a, b) => a.ts - b.ts || (a.id < b.id ? -1 : 1));

  const active = (dev) => devices.has(dev) && !devices.get(dev).revoked;

  // Entries can arrive out of dependency order (clock skew, partial sync), so
  // keep making passes until nothing new applies.
  let progress = true;
  while (progress && todo.length) {
    progress = false;
    for (let i = 0; i < todo.length; i++) {
      const e = todo[i];
      if (apply(e)) { todo.splice(i, 1); i--; progress = true; }
    }
  }

  function apply(e) {
    const b = e.body || {};
    if (e.type === 'invite') {
      if (!active(e.author)) return false;
      const acct = devices.get(e.author).account;
      if (b.kind === 'account' && accounts.get(acct).role !== 'admin') return true; // invalid forever
      invites.set(e.id, { id: e.id, kind: b.kind, role: b.role === 'admin' ? 'admin' : 'member', accountName: b.accountName, tokenHash: b.tokenHash, expires: b.expires, account: acct, used: false });
      return true;
    }
    if (e.type === 'join') {
      if (e.seq !== 1) return true;
      const inv = invites.get(b.invite);
      if (!inv) return false; // the invite may not have synced yet
      if (inv.used || b64(sha256(String(b.token))) !== inv.tokenHash || (inv.expires && e.ts > inv.expires)) return true;
      inv.used = true;
      let acct = inv.account;
      if (inv.kind === 'account') {
        acct = e.id;
        accounts.set(acct, { id: acct, name: b.accountName || inv.accountName || 'account', role: inv.role, devices: new Set() });
      }
      accounts.get(acct).devices.add(e.author);
      devices.set(e.author, deviceRec(e, acct));
      return true;
    }
    if (e.type === 'revoke') {
      if (!active(e.author)) return false;
      const target = devices.get(b.device);
      if (!target) return false;
      const by = devices.get(e.author).account;
      if (by === target.account || accounts.get(by).role === 'admin') target.revoked = true;
      return true;
    }
    return true;
  }

  return {
    accounts, devices, invites,
    isActive: active,
    accountOf: (dev) => devices.get(dev)?.account ?? null,
    activeDevicesOf: (acct) => [...(accounts.get(acct)?.devices ?? [])].filter(active).map((d) => devices.get(d)),
  };
}

function deviceRec(e, account) {
  return { id: e.author, name: e.body.deviceName || e.author.slice(0, 6), account, sign: e.body.keys.sign, box: e.body.keys.box, revoked: false };
}

// What may we hand a given peer? 'full', 'stub' or 'none'.
//  - membership entries are public inside the network (needed to verify anything)
//  - unknown/revoked peers get nothing else
//  - "strict" entries (carry: 'audience') only travel through devices whose
//    account is in the audience; everyone else gets a stub so seq numbers stay
//    gap-free without revealing the content.
export function shareMode(e, peerDevice, mem) {
  if (!e.withheld && MEMBERSHIP_TYPES.has(e.type)) return 'full';
  if (!mem.isActive(peerDevice)) return 'none';
  if (e.withheld) return 'stub';
  if (!e.audience || e.carry !== 'audience') return 'full';
  return e.audience.includes(mem.accountOf(peerDevice)) ? 'full' : 'stub';
}

export const stubOf = (e) => ({ v: 1, author: e.author, seq: e.seq, id: e.id, prev: e.prev, withheld: true });
