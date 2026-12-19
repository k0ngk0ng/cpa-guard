package session

import (
	"bufio"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode"
)

const listLimit = 50
const pageLimit = 10

type action struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
	Action   string `json:"action"`
	Page     int    `json:"page"`
	Request  string `json:"request"`
	Seq      int    `json:"seq"`
}

type message struct {
	Seq     int             `json:"seq"`
	Parent  int             `json:"parent"`
	Source  string          `json:"source"`
	Role    string          `json:"role,omitempty"`
	Kind    string          `json:"type,omitempty"`
	Large   bool            `json:"large,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type group struct {
	Request  string    `json:"request_id"`
	Messages []message `json:"messages"`
	Info     boundary  `json:"info"`
}

func (s *Store) name(row summary) (string, error) {
	f, err := s.root.Open(archivePath(row.ID))
	if err != nil {
		return "", err
	}
	defer f.Close()
	line, err := bufio.NewReader(f).ReadBytes('\n')
	if err != nil {
		return "", err
	}
	e, err := s.openLine(row.ID, 0, line)
	if err != nil {
		return "", err
	}
	var meta sessionMeta
	if err = json.Unmarshal(e.Payload, &meta); err != nil {
		return "", err
	}
	return meta.Session, nil
}

func (s *Store) list(page int) (any, error) {
	var count int
	if err := s.db.QueryRow("SELECT count(*) FROM sessions WHERE requests>0").Scan(&count); err != nil {
		return nil, err
	}
	pages := max(1, (count+listLimit-1)/listLimit)
	page = max(1, min(page, pages))
	rows, err := s.db.Query("SELECT "+columns+" FROM sessions WHERE requests>0 ORDER BY updated DESC LIMIT ? OFFSET ?", listLimit, (page-1)*listLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []summary{}
	for rows.Next() {
		var row summary
		if err := row.scan(rows); err != nil {
			return nil, err
		}
		if !validHash(row.ID) {
			return nil, errors.New("invalid archive index")
		}
		row.Name, err = s.name(row)
		if err != nil {
			return nil, err
		}
		items = append(items, row)
	}
	return map[string]any{"csrfToken": s.csrf, "items": items, "total": count, "page": page, "pages": pages, "gaps": s.dropped.Load()}, rows.Err()
}

func (s *Store) detail(row summary, a action) (any, error) {
	pages := max(1, (row.Requests+pageLimit-1)/pageLimit)
	page := a.Page
	if page < 1 || page > pages {
		page = pages
	}
	if a.Request != "" {
		var n int
		if err := s.db.QueryRow("SELECT n FROM spans WHERE id=? AND request=?", a.ID, a.Request).Scan(&n); err != nil {
			return nil, err
		}
		page = (n-1)/pageLimit + 1
	}
	var start, end int64
	err := s.db.QueryRow("SELECT min(start),max(end) FROM spans WHERE id=? AND n BETWEEN ? AND ?", a.ID, (page-1)*pageLimit+1, min(row.Requests, page*pageLimit)).Scan(&start, &end)
	if err != nil {
		return nil, err
	}
	var groups []group
	var current group
	var single json.RawMessage
	err = s.read(row, start, end, func(e event) error {
		switch e.Type {
		case "response_item":
			if a.Action == "item" && a.Seq == e.Seq && a.Request == e.Request {
				if err := s.hydrate(a.ID, &e); err != nil {
					return err
				}
				single = e.Payload
			}
			m := message{Seq: e.Seq, Parent: e.Parent, Source: e.Source, Large: e.Blob != ""}
			if !m.Large {
				var short struct{ Type, Role string }
				if json.Unmarshal(e.Payload, &short) == nil {
					m.Kind = short.Type
					m.Role = short.Role
				}
				if a.Action == "reveal" {
					m.Payload = e.Payload
				}
			}
			current.Messages = append(current.Messages, m)
		case "request":
			current.Request = e.Request
			if err := json.Unmarshal(e.Payload, &current.Info); err != nil {
				return err
			}
			if a.Action != "reveal" {
				current.Info.Error = nil
				current.Info.Usage = nil
			}
			groups = append(groups, current)
			current = group{}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if a.Action == "item" {
		if single == nil {
			return nil, sql.ErrNoRows
		}
		return single, nil
	}
	return map[string]any{"history": groups, "page": page, "pages": pages, "session": row}, nil
}

func (s *Store) export(w http.ResponseWriter, row summary) error {
	if _, err := s.name(row); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="guard-archive-`+row.ID[:16]+`.jsonl"`)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	return s.read(row, 0, row.end, func(e event) error {
		if err := s.hydrate(row.ID, &e); err != nil {
			return err
		}
		return encoder.Encode(e)
	})
}

func (s *Store) Dashboard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	var a action
	switch r.Method {
	case "GET":
		a.Action = "list"
		a.Page, _ = strconv.Atoi(r.URL.Query().Get("page"))
	case "POST":
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Guard-CSRF")), []byte(s.csrf)) != 1 {
			http.Error(w, "forbidden", 403)
			return
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&a) != nil || dec.Decode(new(any)) != io.EOF || a.ID == "" || len(a.Provider) > 256 || strings.IndexFunc(a.Provider, unicode.IsControl) >= 0 {
			http.Error(w, "invalid request", 400)
			return
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", 405)
		return
	}
	var result any
	var err error
	if a.Action == "delete" {
		s.files.Lock()
		err = s.remove(a.ID)
		s.files.Unlock()
		result = map[string]bool{"ok": err == nil}
	} else {
		s.files.RLock()
		if a.Action == "list" {
			result, err = s.list(a.Page)
		} else {
			var row summary
			row, err = s.find(a.ID)
			if err == nil {
				switch a.Action {
				case "detail", "reveal", "item":
					result, err = s.detail(row, a)
				case "export", "rollout":
					s.files.RUnlock()
					if a.Action == "rollout" {
						err = s.rollout(w, row, a.Request, first(strings.TrimSpace(a.Provider), "openai"))
					} else {
						err = s.export(w, row)
					}
					if errors.Is(err, sql.ErrNoRows) {
						http.NotFound(w, r)
						return
					}
					if err != nil {
						if w.Header().Get("Content-Disposition") != "" {
							panic(http.ErrAbortHandler)
						}
						http.Error(w, "archive unavailable", 500)
					}
					return
				default:
					err = sql.ErrNoRows
				}
			}
		}
		s.files.RUnlock()
	}
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "archive unavailable", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(result)
}
