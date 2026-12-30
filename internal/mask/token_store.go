package mask

import (
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
)

const tokenSchema = `CREATE TABLE token_usage(
	key_id TEXT PRIMARY KEY,
	used INTEGER NOT NULL CHECK(used >= 0),
	top_up INTEGER NOT NULL CHECK(top_up >= 0),
	updated_at INTEGER NOT NULL,
	weekly_used INTEGER NOT NULL DEFAULT 0 CHECK(weekly_used>=0),
	weekly_top_up INTEGER NOT NULL DEFAULT 0,
	week_start_ns INTEGER NOT NULL DEFAULT 0,
	weekly_next_ns INTEGER NOT NULL DEFAULT 0
) STRICT;
PRAGMA user_version=2`

func (control *KeyControls) usageRows(readonly bool) (*sql.Rows, error) {
	var version int
	if err := control.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return nil, err
	}
	if version < 0 || version > 2 {
		return nil, errors.New("unsupported guard usage database version")
	}
	if version == 0 && readonly {
		return control.db.Query("SELECT key_id,used,top_up,updated_at,0,0,0,0 FROM token_usage")
	}
	if version == 1 && readonly {
		return control.db.Query(`SELECT key_id, used+(used_fraction>0), top_up, updated_at, weekly_units/1000+(weekly_units%1000>0),weekly_top_up,week_start_ns,weekly_next_ns FROM token_usage`)
	}
	if version < 2 {
		tx, err := control.db.Begin()
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		if version == 0 {
			for _, column := range []string{"weekly_used", "weekly_top_up", "week_start_ns", "weekly_next_ns"} {
				if _, err := tx.Exec("ALTER TABLE token_usage ADD COLUMN " + column + " INTEGER NOT NULL DEFAULT 0"); err != nil {
					return nil, err
				}
			}
		} else if _, err := tx.Exec(`UPDATE token_usage SET used=used+(used_fraction>0),weekly_units=weekly_units/1000+(weekly_units%1000>0);
ALTER TABLE token_usage DROP COLUMN used_fraction;
ALTER TABLE token_usage RENAME COLUMN weekly_units TO weekly_used;`); err != nil {
			return nil, err
		}
		if _, err := tx.Exec("PRAGMA user_version=2"); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
	}
	return control.db.Query("SELECT key_id,used,top_up,updated_at,weekly_used,weekly_top_up,week_start_ns,weekly_next_ns FROM token_usage")
}

func openTokenDatabase(path string, readonly bool) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: abs}
	mode := "rw"
	if readonly {
		mode = "ro"
	}
	dsn.RawQuery = "mode=" + mode + "&_pragma=busy_timeout(1000)"
	db, err := sql.Open("sqlite3", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func (control *KeyControls) Close() {
	control.writer.Lock()
	defer control.writer.Unlock()
	if control.db != nil {
		control.db.Close()
	}
}

func (control *KeyControls) createDatabase(legacy map[string]int64) error {
	path := control.path + ".usage.sqlite"
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() {
		if control.db == nil {
			os.Remove(path)
		}
	}()
	if err := file.Close(); err != nil {
		return err
	}
	db, err := openTokenDatabase(path, false)
	if err != nil {
		return err
	}
	defer func() {
		if control.db == nil {
			db.Close()
		}
	}()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(tokenSchema); err != nil {
		return err
	}
	now := time.Now().Unix()
	for id, used := range legacy {
		if _, err := tx.Exec("INSERT INTO token_usage(key_id,used,top_up,updated_at) VALUES(?,?,0,?)", id, used, now); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	control.db = db
	return nil
}

func (control *KeyControls) loadUsage(readonly, migrated bool) error {
	path := control.path + ".usage.sqlite"
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if migrated {
			return errors.New("missing guard token usage database")
		}
		legacy := make(map[string]int64)
		for id, rule := range control.rules {
			data, err := os.ReadFile(filepath.Join(control.path+".usage", id))
			if os.IsNotExist(err) && !rule.metered() {
				continue
			}
			if err != nil {
				return errors.New("cannot read guard token usage")
			}
			used, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
			if err != nil || used < 0 {
				return errors.New("invalid guard token usage")
			}
			legacy[id] = used
		}
		if len(legacy) == 0 || readonly {
			return nil
		}
		if err := control.createDatabase(legacy); err != nil {
			return err
		}
	} else {
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("invalid guard usage database")
		}
		control.db, err = openTokenDatabase(path, readonly)
		if err != nil {
			return err
		}
	}
	rows, err := control.usageRows(readonly)
	if err != nil {
		return err
	}
	defer rows.Close()
	now := time.Now()
	for rows.Next() {
		var id string
		var updated, start, next int64
		var b tokenBalance
		if err := rows.Scan(&id, &b.used, &b.topUp, &updated, &b.weeklyUsed, &b.weeklyTopUp, &start, &next); err != nil {
			return err
		}
		rule, exists := control.rules[id]
		if !exists {
			continue
		}
		if b.used < 0 || b.topUp < 0 || updated <= 0 ||
			b.weeklyUsed < 0 || b.weeklyTopUp < 0 || start < 0 ||
			start == 0 && (next != 0 || b.weeklyUsed != 0) || start > 0 && (next <= start || (next-start)%int64(quotaWeek) != 0) {
			return errors.New("invalid guard token usage")
		}
		if start != 0 {
			b.weekStart = time.Unix(0, start).In(control.zone)
			b.weeklyNext = time.Unix(0, next).In(control.zone)
		}
		b.day = rule.TokenResetDay
		b.next = nextReset(time.Unix(updated, 0).In(control.zone), b.day)
		rule.counter = &TokenCounter{id: id, db: control.db}
		rule.counter.current.Store(&b)
		if current := rule.counter.balance(now); current.topUp > maxTokenQuota-rule.TokenQuota || current.weeklyTopUp > maxTokenQuota-rule.WeeklyTokenQuota {
			return errInvalidQuota
		}
		control.rules[id] = rule
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, rule := range control.rules {
		if rule.metered() && rule.counter == nil {
			return errors.New("missing guard token usage")
		}
	}
	return nil
}

func (control *KeyControls) newCounter(id string, day int) (*TokenCounter, error) {
	if control.db == nil {
		if err := control.createDatabase(nil); err != nil {
			return nil, errTokenStorage
		}
	}
	now := time.Now().In(control.zone)
	_, err := control.db.Exec("INSERT OR REPLACE INTO token_usage(key_id,used,top_up,updated_at) VALUES(?,0,0,?)", id, now.Unix())
	if err != nil {
		return nil, errTokenStorage
	}
	counter := &TokenCounter{id: id, db: control.db}
	counter.current.Store(&tokenBalance{day: day, next: nextReset(now, day)})
	return counter, nil
}
