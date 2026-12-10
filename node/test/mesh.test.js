import { test, before, after } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { TenfourNode } from '../src/node.js';

const root = fs.mkdtempSync(path.join(os.tmpdir(), 'tenfour-test-'));
const quiet = { alarm: false, discovery: false, log: () => {} };
const nodes = {};

async function waitFor(fn, ms = 8000, label = 'condition') {
  const t0 = Date.now();
  while (Date.now() - t0 < ms) { if (fn()) return; await new Promise((r) => setTimeout(r, 25)); }
  assert.fail('timed out waiting for ' + label);
}

function setPort0(dir) {
  const f = path.join(dir, 'config.json');
  const c = fs.existsSync(f) ? JSON.parse(fs.readFileSync(f, 'utf8')) : {};
  fs.writeFileSync(f, JSON.stringify({ ...c, port: 0, peers: [] }));
}

async function open(name) {
  const n = new TenfourNode(path.join(root, name), quiet);
  await n.start({ host: '127.0.0.1' });
  nodes[name] = n;
  return n;
}

function joinAs(name, code, opts) {
  TenfourNode.join(path.join(root, name), code, opts);
  setPort0(path.join(root, name));
}

const linked = (a, b) => a.conns.has(b.me) && b.conns.has(a.me);
const memberEverywhere = (dev) => Object.values(nodes).filter(Boolean).every((n) => n.mem.isActive(dev));

before(async () => {
  // A: founder ("alice" / mac). B: second alice device. R: relay account. C: "mom".
  TenfourNode.init(path.join(root, 'A'), { account: 'alice', device: 'mac' });
  setPort0(path.join(root, 'A'));
  const A = await open('A');

  joinAs('B', A.createInvite({ kind: 'device' }), { device: 'pi' });
  joinAs('R', A.createInvite({ kind: 'account', accountName: 'relay' }), { device: 'vps', account: 'relay' });
  const momCode = A.createInvite({ kind: 'account', accountName: 'mom' });
  joinAs('C', momCode, { device: 'phone-laptop', account: 'mom' });
  fs.writeFileSync(path.join(root, 'momCode'), momCode);

  const B = await open('B'), R = await open('R'), C = await open('C');
  // Topology:  B — A — R — C   (C can only reach A through the relay R)
  B.dial('127.0.0.1', A.boundPort);
  R.dial('127.0.0.1', A.boundPort);
  C.dial('127.0.0.1', R.boundPort);
  await waitFor(() => linked(A, B) && linked(A, R) && linked(R, C), 8000, 'links');
  await waitFor(() => [A, B, R, C].every((n) => memberEverywhere(n.me)), 8000, 'membership everywhere');
});

after(async () => {
  for (const n of Object.values(nodes)) if (n) await n.stop();
  fs.rmSync(root, { recursive: true, force: true });
});

test('membership spreads: C (only linked to R) knows every account', () => {
  const names = [...nodes.C.mem.accounts.values()].map((a) => a.name).sort();
  assert.deepEqual(names, ['alice', 'mom', 'relay']);
  assert.equal(nodes.C.mem.accounts.get(nodes.A.myAccount()).role, 'admin');
});

test('everyone sees when accounts and devices joined', () => {
  const kinds = nodes.B.view().events.map((e) => `${e.kind}:${e.account}`).sort();
  assert.deepEqual(kinds, ['account-joined:mom', 'account-joined:relay', 'created:alice', 'device-added:alice']);
});

test('alert to everyone crosses the relay; receipts come back to the sender', async () => {
  const { A, C } = nodes;
  const e = A.sendAlert({ title: 'Smoke alarm', message: 'kitchen', priority: 'high' });
  await waitFor(() => C.store.getById(e.id), 5000, 'C gets alert');
  assert.equal(C.readAlert(C.store.getById(e.id)).message, 'kitchen');
  await waitFor(() => A.receiptLevel(e.id, C.me) >= 2, 5000, 'C shown-receipt reaches A');
  C.sendReceipt(e.id, 'read');
  C.sendReceipt(e.id, '10-4');
  await waitFor(() => A.receiptLevel(e.id, C.me) === 4, 5000, '10-4 reaches A');
  // B (a different branch of the mesh) also learns that C acknowledged.
  await waitFor(() => nodes.B.receiptLevel(e.id, C.me) === 4, 5000, '10-4 reaches B');
});

test('alert for one account: relays carry it but cannot read it', async () => {
  const { A, B, R, C } = nodes;
  const e = A.sendAlert({ title: 'For mom only', to: ['mom'] });
  await waitFor(() => C.store.getById(e.id) && R.store.getById(e.id), 5000, 'delivery');
  assert.equal(R.readAlert(R.store.getById(e.id)), null, 'relay must not decrypt');
  assert.equal(C.readAlert(C.store.getById(e.id)).title, 'For mom only');
  await waitFor(() => B.store.getById(e.id), 5000, 'own other device gets it');
  assert.ok(B.readAlert(B.store.getById(e.id)), "sender's own account can read it");
});

test('strict alert never passes through another account; arrives once a direct path exists', async () => {
  const { A, R, C } = nodes;
  const e = A.sendAlert({ title: 'Strict for mom', to: ['mom'], strict: true });
  await waitFor(() => R.store.get(A.me, e.seq), 5000, 'R gets placeholder');
  assert.equal(R.store.get(A.me, e.seq).withheld, true, 'relay only holds a stub');
  await new Promise((r) => setTimeout(r, 300));
  const atC = C.store.get(A.me, e.seq);
  assert.ok(!atC || atC.withheld, 'C must not get content via the relay');

  C.dial('127.0.0.1', A.boundPort); // e.g. mom comes home and is on the same Wi-Fi
  await waitFor(() => { const x = C.store.get(A.me, e.seq); return x && !x.withheld; }, 5000, 'C gets full alert directly');
  assert.equal(C.readAlert(C.store.getById(e.id)).title, 'Strict for mom');
  assert.equal(R.store.get(A.me, e.seq).withheld, true, 'relay still never saw it');
});

test('an invite code works once only', async () => {
  const code = fs.readFileSync(path.join(root, 'momCode'), 'utf8');
  joinAs('X', code, { device: 'thief', account: 'mom2' });
  const X = await open('X');
  X.dial('127.0.0.1', nodes.A.boundPort);
  await waitFor(() => nodes.A.store.get(X.me, 1), 5000, 'A sees join attempt');
  assert.equal(nodes.A.mem.isActive(X.me), false);
});

test('device from another network cannot link', async () => {
  const dir = path.join(root, 'Other');
  TenfourNode.init(dir, { account: 'stranger', device: 'evil' });
  setPort0(dir);
  const O = await open('Other');
  O.dial('127.0.0.1', nodes.A.boundPort);
  await new Promise((r) => setTimeout(r, 500));
  assert.equal(nodes.A.conns.has(O.me), false);
  assert.equal(O.conns.size, 0);
});

test('revoked device stops being a recipient', async () => {
  const { A, B, C } = nodes;
  A.revokeDevice(B.me);
  await waitFor(() => !C.mem.isActive(B.me), 5000, 'revocation spreads');
  const e = A.sendAlert({ title: 'after revoke' });
  assert.ok(!Object.keys(e.body.sealed.keys).includes(B.me));
});

test('log survives restart and a torn last line', async () => {
  const dir = path.join(root, 'A');
  const count = [...nodes.A.store.all()].length;
  await nodes.A.stop();
  nodes.A = null;
  fs.appendFileSync(path.join(dir, 'log', fs.readdirSync(path.join(dir, 'log'))[0]), '{"half a li');
  const A2 = new TenfourNode(dir, quiet);
  assert.equal([...A2.store.all()].length, count);
  assert.ok(A2.view().alerts.length >= 3);
  A2.sendAlert({ title: 'after crash' }); // appends cleanly after the torn line
  const A3 = new TenfourNode(dir, quiet);
  assert.equal([...A3.store.all()].length, count + 1);
});
