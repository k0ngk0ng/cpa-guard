package session

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const blobThreshold = 64 << 10

type envelope struct {
	Version int    `json:"v"`
	Data    []byte `json:"data"`
}

type sessionMeta struct {
	ID      string `json:"id"`
	Session string `json:"session_id"`
	Label   string `json:"key"`
}

func validHash(v string) bool {
	if len(v) != 64 || v != strings.ToLower(v) {
		return false
	}
	_, err := hex.DecodeString(v)
	return err == nil
}

func archivePath(id string) string { return filepath.Join("archives", id, "rollout.jsonl") }

func (s *Store) seal(aad string, raw []byte) []byte {
	return s.cfg.cipher.Seal(nil, nil, raw, []byte(aad))
}

func (s *Store) openLine(id string, at int64, line []byte) (event, error) {
	var e event
	var enc envelope
	if json.Unmarshal(line, &enc) != nil || enc.Version != 1 {
		return e, errors.New("invalid session envelope")
	}
	b, err := s.cfg.cipher.Open(nil, nil, enc.Data, []byte(id+":"+strconv.FormatInt(at, 10)))
	if err != nil {
		return e, err
	}
	err = json.Unmarshal(b, &e)
	return e, err
}

func (s *Store) hydrate(id string, e *event) error {
	if e.Blob == "" {
		return nil
	}
	if !validHash(e.Blob) {
		return errors.New("invalid blob")
	}
	path := filepath.Join("archives", id, "blobs", e.Blob)
	data, err := s.root.ReadFile(path)
	if err != nil {
		return err
	}
	raw, err := s.cfg.cipher.Open(nil, nil, data, []byte(id+":"+e.Blob))
	if err != nil {
		return err
	}
	e.Payload = raw
	e.Blob = ""
	return nil
}

func (s *Store) externalize(id string, e *event) (int64, error) {
	if len(e.Payload) <= blobThreshold || e.Type == "request" {
		return 0, nil
	}
	dir := filepath.Join("archives", id, "blobs")
	if err := s.root.MkdirAll(dir, 0700); err != nil {
		return 0, err
	}
	e.Blob = digest(id + "\x00" + string(e.Payload))
	path := filepath.Join(dir, e.Blob)
	if _, err := s.root.Stat(path); err == nil {
		e.Payload = nil
		return 0, nil
	}
	ciphertext := s.seal(id+":"+e.Blob, e.Payload)
	if err := s.root.WriteFile(path+".tmp", ciphertext, 0600); err != nil {
		return 0, err
	}
	if err := s.root.Rename(path+".tmp", path); err != nil {
		return 0, err
	}
	e.Payload = nil
	return int64(len(ciphertext)), nil
}

func (s *Store) read(row summary, start, end int64, visit func(event) error) error {
	if !validHash(row.ID) || start < 0 || end < start || end > row.end {
		return errors.New("invalid session range")
	}
	f, err := s.root.Open(archivePath(row.ID))
	if err != nil {
		return err
	}
	defer f.Close()
	return s.readRange(row.ID, f, start, end, visit)
}
func (s *Store) readRange(id string, f *os.File, start, end int64, visit func(event) error) error {
	reader := bufio.NewReader(io.NewSectionReader(f, start, end-start))
	for start < end {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return err
		}
		e, err := s.openLine(id, start, line)
		if err != nil {
			return err
		}
		if err := visit(e); err != nil {
			return err
		}
		start += int64(len(line))
	}
	return nil
}

func (s *Store) rebuild(id string) (summary, error) {
	row := summary{ID: id}
	file, err := s.root.OpenFile(archivePath(id), os.O_RDWR, 0600)
	if err != nil {
		return row, err
	}
	defer file.Close()
	r := bufio.NewReader(file)
	var pos, start int64
	var spans []span
	var nodes []nodeOffset
	var committed int
	var count int
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return row, err
		}
		e, err := s.openLine(id, pos, line)
		if err != nil {
			return row, err
		}
		pos += int64(len(line))
		switch e.Type {
		case "session_meta":
			var meta sessionMeta
			if err := json.Unmarshal(e.Payload, &meta); err != nil {
				return row, err
			}
			row.Key = meta.Label
			start = pos
		case "response_item":
			nodes = append(nodes, nodeOffset{e.Seq, e.Parent, pos - int64(len(line)), pos})
			count++
		case "request":
			var b boundary
			if err := json.Unmarshal(e.Payload, &b); err != nil {
				return row, err
			}
			row.Requests++
			if b.MaskStatus == "masked" {
				row.Masked++
			}
			row.Items = count
			committed = len(nodes)
			row.Updated = e.At
			row.end = pos
			spans = append(spans, span{row.Requests, start, pos, e.Request})
			start = pos
		}
	}
	if info, err := file.Stat(); err != nil {
		return row, err
	} else if info.Size() != row.end {
		if err := file.Truncate(row.end); err != nil {
			return row, err
		}
	}
	row.Size = row.end
	blobs, err := s.root.Open(filepath.Join("archives", id, "blobs"))
	if err == nil {
		defer blobs.Close()
		info, err := blobs.Readdir(-1)
		if err != nil {
			return row, err
		}
		for _, v := range info {
			row.Size += v.Size()
		}
	} else if !os.IsNotExist(err) {
		return row, err
	}
	return row, s.commit(row, spans, nodes[:committed], true)
}

func (s *Store) reconcile() error {
	dir, err := s.root.Open("archives")
	if err != nil {
		return err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		id := entry.Name()
		if !entry.IsDir() || !validHash(id) {
			continue
		}
		info, err := s.root.Stat(archivePath(id))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		row, err := s.find(id)
		if errors.Is(err, sql.ErrNoRows) || info.Size() != row.end {
			if _, err := s.rebuild(id); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) append(id string, c *Capture, data requestData, who identity, out responseData) error {
	s.files.RLock()
	defer s.files.RUnlock()
	row, err := s.find(id)
	if errors.Is(err, sql.ErrNoRows) {
		row = summary{ID: id, Key: c.label}
		if err := s.root.MkdirAll(filepath.Join("archives", id), 0700); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	f, err := s.root.OpenFile(archivePath(id), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	previousSize := row.Size
	h := s.take(id)
	if info.Size() != row.end {
		h = nil
		row, err = s.rebuild(id)
		if err != nil {
			return err
		}
	}
	if h == nil {
		h = newHistory()
		err = s.read(row, 0, row.end, func(e event) error {
			if e.Type == "response_item" || e.Type == "context" {
				if err := s.hydrate(id, &e); err != nil {
					return err
				}
			}
			return h.apply(e)
		})
		if err != nil {
			return err
		}
	}
	events, err := h.batch(c, data, who, out)
	if err != nil {
		return err
	}
	if row.end == 0 {
		meta := event{Type: "session_meta", At: c.timing.Started, Payload: encode(sessionMeta{ID: who.Session, Session: who.Session, Label: c.label})}
		events = append([]event{meta}, events...)
	}
	var buf bytes.Buffer
	var nodes []nodeOffset
	start := row.end
	for _, e := range events {
		n, err := s.externalize(id, &e)
		if err != nil {
			return err
		}
		row.Size += n
		pos := row.end + int64(buf.Len())
		aad := fmt.Sprintf("%s:%d", id, pos)
		plain, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if err := json.NewEncoder(&buf).Encode(envelope{1, s.seal(aad, plain)}); err != nil {
			return err
		}
		if e.Type == "response_item" {
			nodes = append(nodes, nodeOffset{e.Seq, e.Parent, pos, row.end + int64(buf.Len())})
		}
		if e.Type == "session_meta" {
			start = int64(buf.Len())
		}
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	row.end += int64(buf.Len())
	row.Size += int64(buf.Len())
	row.Updated = c.timing.Finished
	row.Items = h.count
	row.Requests++
	if c.timing.MaskStatus == "masked" {
		row.Masked++
	}
	if err := s.commit(row, []span{{row.Requests, start, row.end, c.request}}, nodes, false); err != nil {
		return err
	}
	s.put(id, h)
	if s.used.Add(row.Size-previousSize) > s.cfg.limit {
		select {
		case s.cleanup <- struct{}{}:
		default:
		}
	}
	return nil
}
