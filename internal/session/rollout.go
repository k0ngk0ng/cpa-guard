package session

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

func (s *Store) path(row summary, head int) ([]nodeOffset, error) {
	rows, err := s.db.Query(`WITH RECURSIVE path(seq,parent,start,end) AS (
        SELECT seq,parent,start,end FROM nodes WHERE id=?1 AND seq=?2
        UNION ALL
        SELECT n.seq,n.parent,n.start,n.end FROM nodes n JOIN path p ON p.parent=n.seq
        WHERE n.id=?1 AND n.seq<p.seq
    ) SELECT seq,parent,start,end FROM path ORDER BY seq`, row.ID, head)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var path []nodeOffset
	parent := 0
	for rows.Next() {
		var v nodeOffset
		if err := rows.Scan(&v.seq, &v.parent, &v.start, &v.end); err != nil {
			return nil, err
		}
		if v.start < 0 || v.end <= v.start || v.end > row.end || v.parent != parent {
			return nil, errors.New("invalid session chain")
		}
		parent = v.seq
		path = append(path, v)
	}
	if parent != head {
		return nil, errors.New("missing session head")
	}
	return path, rows.Err()
}

func newRolloutID() string {
	var id [16]byte
	rand.Read(id[:])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

func (s *Store) rollout(w http.ResponseWriter, row summary, request, provider string) error {
	var start, end int64
	var record *sql.Row
	if request == "" {
		record = s.db.QueryRow("SELECT request,start,end FROM spans WHERE id=? AND n=?", row.ID, row.Requests)
	} else {
		record = s.db.QueryRow("SELECT request,start,end FROM spans WHERE id=? AND request=?", row.ID, request)
	}
	if err := record.Scan(&request, &start, &end); err != nil {
		return err
	}
	var b boundary
	if err := s.read(row, start, end, func(e event) error {
		if e.Type == "request" && e.Request == request {
			return json.Unmarshal(e.Payload, &b)
		}
		return nil
	}); err != nil {
		return err
	}
	if b.Thread == "" {
		return sql.ErrNoRows
	}
	path, err := s.path(row, b.OutputHead)
	if err != nil {
		return err
	}
	f, err := s.root.Open(archivePath(row.ID))
	if err != nil {
		return err
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	id := newRolloutID()
	at := b.Started.UTC()
	name := "rollout-" + at.Format("2006-01-02T15-04-05") + "-" + id + ".jsonl"
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	meta := map[string]any{
		"id": id, "session_id": id, "timestamp": at.Format(time.RFC3339Nano),
		"source": "cli", "originator": "cpa-guard", "cli_version": "", "cwd": ".",
		"model_provider": provider,
	}
	if err := encoder.Encode(event{At: b.Started, Type: "session_meta", Payload: encode(meta)}); err != nil {
		return err
	}
	tr := transcript{encoder: encoder}
	for _, v := range path {
		err = s.readRange(row.ID, f, v.start, v.end, func(e event) error {
			if e.Type != "response_item" || e.Seq != v.seq || e.Parent != v.parent {
				return errors.New("invalid session node")
			}
			if err := s.hydrate(row.ID, &e); err != nil {
				return err
			}
			return tr.write(e)
		})
		if err != nil {
			return err
		}
	}
	return tr.complete()
}
