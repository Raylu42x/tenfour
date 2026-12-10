// Append-only storage: one JSON-lines file per author device.
// A line is either a full signed entry or a "stub" (withheld:true) that only
// says "seq N of this author exists with this id" — used when policy forbids
// carrying the real entry to us. A stub can later be upgraded to the full entry.
import fs from 'node:fs';
import path from 'node:path';

export class Store {
  constructor(dir) {
    this.logDir = path.join(dir, 'log');
    fs.mkdirSync(this.logDir, { recursive: true });
    this.logs = new Map(); // author -> Map(seq -> entry)
    this.byId = new Map();
    this.load();
  }

  load() {
    for (const f of fs.readdirSync(this.logDir)) {
      if (!f.endsWith('.jsonl')) continue;
      const file = path.join(this.logDir, f);
      const text = fs.readFileSync(file, 'utf8');
      // A crash mid-write can leave a partial last line; terminate it so the
      // next append starts clean. The partial line is skipped below.
      if (text.length && !text.endsWith('\n')) fs.appendFileSync(file, '\n');
      for (const line of text.split('\n')) {
        if (!line.trim()) continue;
        try { this._index(JSON.parse(line)); } catch { /* skip corrupt line */ }
      }
    }
  }

  _index(e) {
    let m = this.logs.get(e.author);
    if (!m) { m = new Map(); this.logs.set(e.author, m); }
    const cur = m.get(e.seq);
    if (cur && (!cur.withheld || e.withheld)) return false;
    m.set(e.seq, e);
    this.byId.set(e.id, e);
    return true;
  }

  append(e) {
    if (!/^[A-Za-z0-9_-]{8,64}$/.test(e.author)) return false;
    if (!this._index(e)) return false;
    const fd = fs.openSync(path.join(this.logDir, e.author + '.jsonl'), 'a');
    try { fs.writeSync(fd, JSON.stringify(e) + '\n'); fs.fsyncSync(fd); }
    finally { fs.closeSync(fd); }
    return true;
  }

  get(author, seq) { return this.logs.get(author)?.get(seq); }
  getById(id) { return this.byId.get(id); }
  authors() { return [...this.logs.keys()]; }

  last(author) {
    const m = this.logs.get(author);
    if (!m || !m.size) return null;
    return m.get(Math.max(...m.keys()));
  }

  // Highest seq N such that 1..N are all present (full or stub).
  contiguous(author) {
    const m = this.logs.get(author);
    let n = 0;
    while (m?.has(n + 1)) n++;
    return n;
  }

  haveMap() {
    const out = {};
    for (const a of this.logs.keys()) out[a] = this.contiguous(a);
    return out;
  }

  withheld(limit = 1000) {
    const out = [];
    for (const [a, m] of this.logs) for (const [s, e] of m) {
      if (e.withheld) out.push([a, s]);
      if (out.length >= limit) return out;
    }
    return out;
  }

  *all() { for (const m of this.logs.values()) yield* m.values(); }
}
