// Package store is the append-only log: one JSON-lines file per author
// device, same format as the Node version (node/src/store.js).
package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"tenfour/internal/wire"
)

// Entry is kept as generic JSON so canonical hashing reproduces exactly what
// the author signed, whatever implementation wrote it.
type Entry map[string]any

func (e Entry) Str(k string) string { s, _ := e[k].(string); return s }
func (e Entry) Int(k string) int64 {
	switch x := e[k].(type) {
	case json.Number:
		n, err := x.Int64()
		if err != nil {
			f, _ := x.Float64()
			return int64(f)
		}
		return n
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	}
	return 0
}
func (e Entry) Seq() int64     { return e.Int("seq") }
func (e Entry) ID() string     { return e.Str("id") }
func (e Entry) Author() string { return e.Str("author") }
func (e Entry) Type() string   { return e.Str("type") }
func (e Entry) Withheld() bool { b, _ := e["withheld"].(bool); return b }

// Pruned marks a stub this device made itself by dropping an old entry. It is
// never asked for again from peers (unlike a stub we were simply not sent).
func (e Entry) Pruned() bool         { b, _ := e["pruned"].(bool); return b }
func (e Entry) Body() map[string]any { b, _ := e["body"].(map[string]any); return b }
func (e Entry) BodyStr(k string) string {
	s, _ := e.Body()[k].(string)
	return s
}
func (e Entry) Audience() []string {
	arr, ok := e["audience"].([]any)
	if !ok {
		if ss, ok := e["audience"].([]string); ok {
			return ss
		}
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, a := range arr {
		if s, ok := a.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
func (e Entry) HasAudience() bool { return e["audience"] != nil }

// Keys returns the signing and box public keys from a seq-1 entry.
func (e Entry) Keys() (sign, box string) {
	k, _ := e.Body()["keys"].(map[string]any)
	sign, _ = k["sign"].(string)
	box, _ = k["box"].(string)
	return
}

func Stub(e Entry) Entry {
	return Entry{"v": int64(1), "author": e.Author(), "seq": e.Seq(), "id": e.ID(), "prev": e["prev"], "withheld": true}
}

var authorRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

type Store struct {
	logDir string
	logs   map[string]map[int64]Entry
	byID   map[string]Entry
}

func Open(dir string) (*Store, error) {
	s := &Store{logDir: filepath.Join(dir, "log"), logs: map[string]map[int64]Entry{}, byID: map[string]Entry{}}
	if err := os.MkdirAll(s.logDir, 0o700); err != nil {
		return nil, err
	}
	files, err := os.ReadDir(s.logDir)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".jsonl") {
			continue
		}
		path := filepath.Join(s.logDir, f.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		// A crash mid-write can leave a partial last line: terminate it so
		// the next append starts on a fresh line. The partial line is skipped.
		if len(data) > 0 && data[len(data)-1] != '\n' {
			if fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
				fh.Write([]byte("\n"))
				fh.Close()
			}
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			line := bytes.TrimSpace(sc.Bytes())
			if len(line) == 0 {
				continue
			}
			var e Entry
			if wire.Decode(line, &e) == nil && e.Author() != "" && e.Seq() > 0 {
				s.index(e)
			}
		}
	}
	return s, nil
}

func (s *Store) index(e Entry) bool {
	m := s.logs[e.Author()]
	if m == nil {
		m = map[int64]Entry{}
		s.logs[e.Author()] = m
	}
	if cur, ok := m[e.Seq()]; ok && (!cur.Withheld() || e.Withheld()) {
		return false
	}
	m[e.Seq()] = e
	s.byID[e.ID()] = e
	return true
}

// Append stores and fsyncs. Returns false if we already had it.
func (s *Store) Append(e Entry) bool {
	if !authorRe.MatchString(e.Author()) {
		return false
	}
	if !s.index(e) {
		return false
	}
	f, err := os.OpenFile(filepath.Join(s.logDir, e.Author()+".jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return true // kept in memory; will be re-synced from peers after restart
	}
	f.Write(append(wire.Marshal(e), '\n'))
	f.Sync()
	f.Close()
	return true
}

func (s *Store) Get(author string, seq int64) (Entry, bool) {
	e, ok := s.logs[author][seq]
	return e, ok
}
func (s *Store) ByID(id string) (Entry, bool) { e, ok := s.byID[id]; return e, ok }

func (s *Store) Authors() []string {
	out := make([]string, 0, len(s.logs))
	for a := range s.logs {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

func (s *Store) LastSeq(author string) int64 {
	var max int64
	for k := range s.logs[author] {
		if k > max {
			max = k
		}
	}
	return max
}

func (s *Store) Last(author string) (Entry, bool) {
	n := s.LastSeq(author)
	if n == 0 {
		return nil, false
	}
	return s.Get(author, n)
}

func (s *Store) Contiguous(author string) int64 {
	m := s.logs[author]
	var n int64
	for {
		if _, ok := m[n+1]; !ok {
			return n
		}
		n++
	}
}

func (s *Store) HaveMap() map[string]int64 {
	out := map[string]int64{}
	for a := range s.logs {
		out[a] = s.Contiguous(a)
	}
	return out
}

func (s *Store) WithheldList(limit int) [][2]any {
	out := [][2]any{}
	for a, m := range s.logs {
		for seq, e := range m {
			if e.Withheld() && !e.Pruned() {
				out = append(out, [2]any{a, seq})
				if len(out) >= limit {
					return out
				}
			}
		}
	}
	return out
}

func (s *Store) All() []Entry {
	out := make([]Entry, 0, len(s.byID))
	for _, m := range s.logs {
		for _, e := range m {
			out = append(out, e)
		}
	}
	return out
}

// Prune replaces stored entries with pruned stubs (same author, seq, id and
// prev, so hash chains still check) and rewrites the affected log files.
// Returns how many entries were replaced.
func (s *Store) Prune(entries []Entry) int {
	touched := map[string]bool{}
	n := 0
	for _, e := range entries {
		cur, ok := s.Get(e.Author(), e.Seq())
		if !ok || cur.Withheld() || cur.Seq() == 1 {
			continue
		}
		st := Stub(cur)
		st["pruned"] = true
		s.logs[cur.Author()][cur.Seq()] = st
		s.byID[cur.ID()] = st
		touched[cur.Author()] = true
		n++
	}
	for a := range touched {
		s.rewrite(a)
	}
	return n
}

func (s *Store) rewrite(author string) {
	m := s.logs[author]
	seqs := make([]int64, 0, len(m))
	for k := range m {
		seqs = append(seqs, k)
	}
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
	var buf bytes.Buffer
	for _, k := range seqs {
		buf.Write(wire.Marshal(m[k]))
		buf.WriteByte('\n')
	}
	path := filepath.Join(s.logDir, author+".jsonl")
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, err = f.Write(buf.Bytes())
	if err == nil {
		err = f.Sync()
	}
	f.Close()
	if err != nil {
		os.Remove(tmp)
		return
	}
	os.Rename(tmp, path)
}

// Bytes is the total size of the log files on disk.
func (s *Store) Bytes() int64 {
	var total int64
	files, _ := os.ReadDir(s.logDir)
	for _, f := range files {
		if i, err := f.Info(); err == nil && strings.HasSuffix(f.Name(), ".jsonl") {
			total += i.Size()
		}
	}
	return total
}
