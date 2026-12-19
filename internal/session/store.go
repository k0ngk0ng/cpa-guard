package session

import (
	"container/list"
	"crypto/rand"
	"database/sql"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
)

type Store struct {
	cfg     *Settings
	root    *os.Root
	db      *sql.DB
	csrf    string
	jobs    [4]chan *Capture
	workers sync.WaitGroup
	janitor sync.WaitGroup
	pending atomic.Int64
	used    atomic.Int64
	dropped atomic.Uint64
	gate    sync.RWMutex
	stopped bool
	files   sync.RWMutex
	cacheMu sync.Mutex
	cache   map[string]*list.Element
	recent  list.List
	nodes   int
	cleanup chan struct{}
}

type cached struct {
	id   string
	tree *history
}

type summary struct {
	ID       string    `json:"id"`
	Key      string    `json:"key"`
	Name     string    `json:"name"`
	Updated  time.Time `json:"updated"`
	Requests int       `json:"requests"`
	Items    int       `json:"items"`
	Masked   int       `json:"masked"`
	Size     int64     `json:"bytes"`
	end      int64
}

type nodeOffset struct {
	seq, parent int
	start, end  int64
}

type span struct {
	n          int
	start, end int64
	request    string
}

const columns = "id,key_label,updated,requests,items,masked,bytes,tail"
const schema = `CREATE TABLE IF NOT EXISTS sessions(
    id TEXT PRIMARY KEY,key_label TEXT,updated INTEGER,requests INTEGER,items INTEGER,masked INTEGER,bytes INTEGER,tail INTEGER);
CREATE INDEX IF NOT EXISTS recent ON sessions(updated DESC);
CREATE TABLE IF NOT EXISTS spans(
    id TEXT,n INTEGER,start INTEGER,end INTEGER,request TEXT,PRIMARY KEY(id,n));
CREATE INDEX IF NOT EXISTS request_ids ON spans(id,request);
CREATE TABLE IF NOT EXISTS nodes(id TEXT,seq INTEGER,parent INTEGER,start INTEGER,end INTEGER,PRIMARY KEY(id,seq));
CREATE TABLE IF NOT EXISTS session_changes (
    revision INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT UNIQUE NOT NULL, removed INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS sync_state (
    singleton INTEGER PRIMARY KEY, epoch TEXT NOT NULL, floor INTEGER NOT NULL);
INSERT OR IGNORE INTO sync_state VALUES (1,lower(hex(randomblob(16))),0);
INSERT INTO session_changes(id) SELECT id FROM sessions WHERE requests>0
    AND NOT EXISTS(SELECT 1 FROM session_changes c WHERE c.id=sessions.id) ORDER BY updated,id;`

func Open(cfg *Settings) (*Store, error) {
	if cfg == nil {
		return nil, nil
	}
	if err := os.MkdirAll(cfg.directory, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(cfg.directory)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			root.Close()
		}
	}()
	if err := root.MkdirAll("archives", 0700); err != nil {
		return nil, err
	}
	if fi, err := root.Lstat("index.sqlite"); err == nil && !fi.Mode().IsRegular() {
		return nil, errors.New("invalid session index")
	}
	file, err := root.OpenFile("index.sqlite", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	file.Close()
	db, err := sql.Open("sqlite3", filepath.Join(cfg.directory, "index.sqlite"))
	if err != nil {
		return nil, err
	}
	defer func() {
		if !ok {
			db.Close()
		}
	}()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA busy_timeout=500; PRAGMA locking_mode=EXCLUSIVE; BEGIN EXCLUSIVE;" + schema + "COMMIT;"); err != nil {
		return nil, err
	}
	resolved := *cfg
	if resolved.cipher == nil {
		resolved.cipher, err = localCipher(root, cfg.keyFile)
		if err != nil {
			return nil, err
		}
	}
	s := &Store{cfg: &resolved, root: root, db: db, csrf: rand.Text(), cache: make(map[string]*list.Element), cleanup: make(chan struct{}, 1)}
	if err := s.reconcile(); err != nil {
		return nil, err
	}
	var newest summary
	err = newest.scan(db.QueryRow("SELECT " + columns + " FROM sessions WHERE requests>0 ORDER BY updated DESC LIMIT 1"))
	if err == nil {
		if _, err := s.name(newest); err != nil {
			return nil, errors.New("unable to decrypt existing Codex sessions")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var used int64
	if err := s.db.QueryRow("SELECT coalesce(sum(bytes),0) FROM sessions").Scan(&used); err != nil {
		return nil, err
	}
	s.used.Store(used)
	if err := s.prune(); err != nil {
		return nil, err
	}
	for i := range s.jobs {
		q := make(chan *Capture, 128)
		s.jobs[i] = q
		s.workers.Go(func() {
			for c := range q {
				if err := c.process(); err != nil {
					c.report.update(Failed, "")
					s.drop()
				}
			}
		})
	}
	s.janitor.Go(func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case _, ok := <-s.cleanup:
				if !ok {
					return
				}
			case <-ticker.C:
			}
			if err := s.prune(); err != nil {
				s.drop()
			}
		}
	})
	ok = true
	return s, nil
}

func (s *Store) drop() {
	n := s.dropped.Add(1)
	if n == 1 || n%100 == 0 {
		log.Printf("Codex session archive incomplete, events=%d", n)
	}
}

func (s *Store) enqueue(c *Capture) bool {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if s.stopped {
		return false
	}
	select {
	case s.jobs[int(c.key[0])%len(s.jobs)] <- c:
		return true
	default:
		return false
	}
}

func (s *Store) Close() {
	if s == nil {
		return
	}
	s.gate.Lock()
	s.stopped = true
	for _, q := range s.jobs {
		close(q)
	}
	s.gate.Unlock()
	s.workers.Wait()
	close(s.cleanup)
	s.janitor.Wait()
	s.db.Close()
	s.root.Close()
}

func (s *Store) take(id string) *history {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	entry := s.cache[id]
	if entry == nil {
		return nil
	}
	delete(s.cache, id)
	h := s.recent.Remove(entry).(cached).tree
	s.nodes -= h.count
	return h
}

func (s *Store) put(id string, h *history) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	s.cache[id] = s.recent.PushBack(cached{id, h})
	s.nodes += h.count
	for s.nodes > 200000 || s.recent.Len() > 64 {
		old := s.recent.Remove(s.recent.Front()).(cached)
		delete(s.cache, old.id)
		s.nodes -= old.tree.count
	}
}

func (row *summary) scan(scanner interface{ Scan(...any) error }) error {
	var ts int64
	err := scanner.Scan(&row.ID, &row.Key, &ts, &row.Requests, &row.Items, &row.Masked, &row.Size, &row.end)
	row.Updated = time.Unix(0, ts).UTC()
	return err
}

func (s *Store) find(id string) (summary, error) {
	var row summary
	if !validHash(id) {
		return row, sql.ErrNoRows
	}
	err := row.scan(s.db.QueryRow("SELECT "+columns+" FROM sessions WHERE id=?", id))
	return row, err
}

func (s *Store) commit(row summary, spans []span, nodes []nodeOffset, rebuild bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if rebuild {
		if _, err := tx.Exec("DELETE FROM nodes WHERE id=?", row.ID); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM spans WHERE id=?", row.ID); err != nil {
			return err
		}
	}
	if len(nodes) > 0 {
		statement, err := tx.Prepare("INSERT OR REPLACE INTO nodes VALUES(?,?,?,?,?)")
		if err != nil {
			return err
		}
		defer statement.Close()
		for _, v := range nodes {
			if _, err := statement.Exec(row.ID, v.seq, v.parent, v.start, v.end); err != nil {
				return err
			}
		}
	}
	for _, r := range spans {
		if _, err := tx.Exec("INSERT OR REPLACE INTO spans VALUES(?,?,?,?,?)", row.ID, r.n, r.start, r.end, r.request); err != nil {
			return err
		}
	}
	_, err = tx.Exec("INSERT OR REPLACE INTO sessions VALUES(?,?,?,?,?,?,?,?)", row.ID, row.Key, row.Updated.UnixNano(), row.Requests, row.Items, row.Masked, row.Size, row.end)
	if err != nil {
		return err
	}
	if row.Requests > 0 {
		if _, err = tx.Exec("INSERT OR REPLACE INTO session_changes(id) VALUES(?)", row.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) remove(id string) error {
	if !validHash(id) {
		return sql.ErrNoRows
	}
	row, err := s.find(id)
	if err != nil {
		return err
	}
	if err := s.root.RemoveAll(filepath.Join("archives", id)); err != nil {
		return err
	}
	s.take(id)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, statement := range []string{"DELETE FROM nodes WHERE id=?", "DELETE FROM spans WHERE id=?", "DELETE FROM sessions WHERE id=?"} {
		if _, err := tx.Exec(statement, id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("INSERT OR REPLACE INTO session_changes(id,removed) VALUES(?,?)", id, time.Now().UnixNano()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.used.Add(-row.Size)
	return nil
}

func (s *Store) prune() error {
	cutoff := time.Now().Add(-s.cfg.retention).UnixNano()
	if err := s.pruneChanges(cutoff); err != nil {
		return err
	}
	for {
		var id string
		var ts int64
		err := s.db.QueryRow("SELECT id,updated FROM sessions ORDER BY updated LIMIT 1").Scan(&id, &ts)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if ts >= cutoff && s.used.Load() <= s.cfg.limit {
			return nil
		}
		s.files.Lock()
		row, err := s.find(id)
		if err == nil && row.Updated.UnixNano() == ts {
			err = s.remove(id)
		}
		s.files.Unlock()
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
}
