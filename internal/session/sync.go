package session

import (
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const APIPath = "/guard/api/v1/sessions"

var errBadQuery = errors.New("invalid_parameters")
var errCursor = errors.New("reset_cursor")
var errGeneration = errors.New("refresh_session")

type change struct {
	ID         string    `json:"id"`
	Session    string    `json:"session_id,omitempty"`
	Generation string    `json:"generation,omitempty"`
	Requests   int       `json:"requests,omitempty"`
	Items      int       `json:"items,omitempty"`
	Updated    time.Time `json:"updated_at"`
	Deleted    bool      `json:"deleted"`
}

type changes struct {
	Items  []change `json:"items"`
	Cursor string   `json:"next_cursor"`
	More   bool     `json:"has_more"`
}

func (s *Store) pruneChanges(cutoff int64) error {
	s.files.Lock()
	defer s.files.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE sync_state SET floor=max(floor,coalesce(
        (SELECT max(revision) FROM session_changes WHERE removed>0 AND removed<?),0)) WHERE singleton=1`, cutoff); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM session_changes WHERE removed>0 AND removed<?", cutoff); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) authenticated(r *http.Request) bool {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return false
	}
	scheme, value, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	sum := sha256.Sum256([]byte(value))
	return subtle.ConstantTimeCompare(s.cfg.syncKey[:], sum[:]) == 1
}

func allowedQuery(q url.Values, allowed ...string) bool {
	for key, values := range q {
		if len(values) != 1 || !slices.Contains(allowed, key) {
			return false
		}
	}
	return true
}

func number(s string, defaultValue int) (int, error) {
	if s == "" {
		return defaultValue, nil
	}
	n, err := strconv.ParseUint(s, 10, 63)
	if err != nil {
		return 0, errBadQuery
	}
	return int(n), nil
}

func (s *Store) changes(q url.Values) (changes, error) {
	page := changes{Items: []change{}}
	limit, err := number(q.Get("limit"), 50)
	if err != nil || limit < 1 || limit > 200 || !allowedQuery(q, "cursor", "limit") {
		return page, errBadQuery
	}
	s.files.RLock()
	defer s.files.RUnlock()
	var epoch string
	var revision, floor, high int64
	err = s.db.QueryRow(`SELECT epoch,floor,coalesce((SELECT seq FROM sqlite_sequence WHERE name='session_changes'),0)
        FROM sync_state WHERE singleton=1`).Scan(&epoch, &floor, &high)
	if err != nil {
		return page, err
	}
	if cursor := q.Get("cursor"); cursor != "" {
		fields := strings.Split(cursor, ".")
		if len(fields) != 3 {
			return page, errBadQuery
		}
		seen, err := strconv.ParseInt(fields[1], 10, 64)
		previousFloor, floorErr := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || floorErr != nil || seen < 0 || previousFloor < 0 {
			return page, errBadQuery
		}
		if fields[0] != epoch || seen > high || previousFloor > floor || max(seen, previousFloor) < floor {
			return page, errCursor
		}
		revision = seen
	}
	rows, err := s.db.Query(`SELECT c.revision,c.id,c.removed,coalesce(s.updated,0),coalesce(s.requests,0),
        coalesce(s.items,0),coalesce(p.request,'') FROM session_changes c
        LEFT JOIN sessions s ON c.id=s.id LEFT JOIN spans p ON p.id=c.id AND p.n=1
        WHERE c.revision>? AND c.revision<=? ORDER BY c.revision LIMIT ?`, revision, high, limit+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(page.Items) == limit {
			page.More = true
			break
		}
		var item change
		var updated, removed int64
		if err := rows.Scan(&revision, &item.ID, &removed, &updated, &item.Requests, &item.Items, &item.Generation); err != nil {
			return page, err
		}
		if removed != 0 {
			item.Deleted = true
			updated = removed
		} else {
			if !validHash(item.ID) || item.Generation == "" {
				return page, errors.New("invalid sync index")
			}
			item.Session, err = s.name(summary{ID: item.ID})
			if err != nil {
				return page, err
			}
		}
		item.Updated = time.Unix(0, updated).UTC()
		page.Items = append(page.Items, item)
	}
	if !page.More {
		revision = high
	}
	page.Cursor = fmt.Sprintf("%s.%d.%d", epoch, revision, floor)
	return page, rows.Err()
}

type snapshot struct {
	file       *os.File
	generation string
	start, end int64
	through    int
}

func (s *Store) openSnapshot(row summary, q url.Values) (*snapshot, error) {
	s.files.RLock()
	defer s.files.RUnlock()

	if !allowedQuery(q, "after", "through", "generation") {
		return nil, errBadQuery
	}
	after, err := number(q.Get("after"), 0)
	if err != nil {
		return nil, err
	}
	through, err := number(q.Get("through"), row.Requests)
	if err != nil || through < after || through < 1 || after > 0 && q.Get("generation") == "" {
		return nil, errBadQuery
	}
	if through > row.Requests {
		return nil, errGeneration
	}
	var generation string
	var start, end int64
	err = s.db.QueryRow(`SELECT first.request,coalesce(prior.end,0),last.end FROM spans first
        JOIN spans last ON last.id=first.id AND last.n=?
        LEFT JOIN spans prior ON prior.id=first.id AND prior.n=?
        WHERE first.id=? AND first.n=1`, through, after, row.ID).Scan(&generation, &start, &end)
	if err != nil {
		return nil, err
	}
	if wanted := q.Get("generation"); wanted != "" && wanted != generation {
		return nil, errGeneration
	}
	if after > 0 && start == 0 || end > row.end || start > end {
		return nil, errGeneration
	}
	if _, err := s.name(row); err != nil {
		return nil, err
	}
	f, err := s.root.Open(archivePath(row.ID))
	if err != nil {
		return nil, err
	}
	return &snapshot{file: f, generation: generation, start: start, end: end, through: through}, nil
}

func (s *Store) syncRead(w http.ResponseWriter, r *http.Request) error {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || r.URL.RawPath != "" {
		return errBadQuery
	}
	if r.URL.Path == APIPath {
		result, err := s.changes(q)
		if err != nil {
			return err
		}
		return json.NewEncoder(w).Encode(result)
	}
	id, file, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, APIPath+"/"), "/")
	if !ok || !validHash(id) {
		return sql.ErrNoRows
	}
	row, err := s.find(id)
	if err != nil {
		return err
	}
	switch file {
	case "archive.jsonl":
		return s.archiveRange(w, row, q)
	case "rollout.jsonl":
		provider := strings.TrimSpace(q.Get("model_provider"))
		if !allowedQuery(q, "request_id", "model_provider") || len(provider) > 256 || strings.IndexFunc(provider, unicode.IsControl) >= 0 {
			return errBadQuery
		}
		return s.rollout(w, row, q.Get("request_id"), first(provider, "openai"))
	default:
		return sql.ErrNoRows
	}
}

func (s *Store) SyncAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	fail := func(code int, message string) {
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]string{"error": message})
	}
	switch {
	case s == nil || s.cfg.syncKey == nil:
		fail(404, "not_found")
	case !s.authenticated(r):
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(401, "unauthorized")
	case r.Method != http.MethodGet:
		w.Header().Set("Allow", http.MethodGet)
		fail(405, "read_only")
	default:
		err := s.syncRead(w, r)
		switch {
		case err == nil:
			return
		case w.Header().Get("Content-Disposition") != "":
			panic(http.ErrAbortHandler)
		case errors.Is(err, sql.ErrNoRows):
			fail(404, "not_found")
		case errors.Is(err, errBadQuery):
			fail(400, err.Error())
		case errors.Is(err, errGeneration), errors.Is(err, errCursor):
			fail(409, err.Error())
		default:
			fail(500, "archive_unavailable")
		}
	}
}
