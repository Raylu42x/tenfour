// Local-only web UI + JSON API. Binds to 127.0.0.1 and refuses requests whose
// Host header isn't localhost (blocks DNS-rebinding), and every write needs an
// X-Tenfour header (blocks cross-site form posts from web pages).
import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const HTML = path.join(path.dirname(fileURLToPath(import.meta.url)), '..', 'web', 'index.html');

export function startWeb(node, port) {
  const clients = new Set();
  let pending = null;
  node.on('change', () => {
    if (pending) return;
    pending = setTimeout(() => { pending = null; for (const r of clients) r.write('data: change\n\n'); }, 250);
  });

  const server = http.createServer(async (req, res) => {
    const host = (req.headers.host || '').replace(/:\d+$/, '');
    if (!['127.0.0.1', 'localhost', '[::1]'].includes(host)) { res.writeHead(403); return res.end('forbidden'); }
    const send = (code, obj) => { res.writeHead(code, { 'content-type': 'application/json' }); res.end(JSON.stringify(obj)); };
    try {
      if (req.method === 'GET' && (req.url === '/' || req.url.startsWith('/#'))) {
        res.writeHead(200, { 'content-type': 'text/html; charset=utf-8', 'cache-control': 'no-store' });
        return res.end(fs.readFileSync(HTML));
      }
      if (req.method === 'GET' && req.url === '/api/state') return send(200, node.view());
      if (req.method === 'GET' && req.url === '/api/events') {
        res.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-store', connection: 'keep-alive' });
        res.write('data: hello\n\n');
        clients.add(res);
        req.on('close', () => clients.delete(res));
        return;
      }
      if (req.method === 'POST') {
        if (req.headers['x-tenfour'] !== '1') return send(403, { error: 'missing X-Tenfour header' });
        let body = '';
        for await (const chunk of req) { body += chunk; if (body.length > 100_000) return send(413, { error: 'too big' }); }
        const b = body ? JSON.parse(body) : {};
        if (req.url === '/api/send') {
          const e = node.sendAlert({ title: b.title, message: b.message, priority: b.priority, to: b.to, strict: !!b.strict, ttlHours: b.ttlHours || 72 });
          return send(200, { id: e.id });
        }
        if (req.url === '/api/receipt') { node.sendReceipt(b.id, b.level); return send(200, { ok: true }); }
        if (req.url === '/api/invite') {
          return send(200, { code: node.createInvite({ kind: b.kind === 'account' ? 'account' : 'device', role: b.role, accountName: b.accountName, ttlHours: b.ttlHours || 72 }) });
        }
        if (req.url === '/api/revoke') { node.revokeDevice(b.device); return send(200, { ok: true }); }
      }
      send(404, { error: 'not found' });
    } catch (err) {
      send(400, { error: err.message });
    }
  });
  return new Promise((resolve, reject) => {
    server.once('error', reject);
    server.listen(port, '127.0.0.1', () => resolve(server));
  });
}
