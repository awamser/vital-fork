package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type DB struct{ *sql.DB }
type Pref struct {
	Case, Preferred string
	Cursor          int
}
type History struct {
	ID      string
	Cutoff  int
	Backend string
	Action  string
}

const migration = `
CREATE TABLE IF NOT EXISTS snapshots(id TEXT PRIMARY KEY, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS active(id TEXT PRIMARY KEY, snapshot TEXT NOT NULL REFERENCES snapshots(id));
CREATE TABLE IF NOT EXISTS preferences(id INTEGER PRIMARY KEY, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS runs(id TEXT PRIMARY KEY, snapshot TEXT NOT NULL, cache TEXT NOT NULL, body TEXT NOT NULL, summary TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS lookup ON runs(cache);
PRAGMA user_version=1;`

func openDB(root string) (DB, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return DB{}, err
	}
	db, err := sql.Open(driverName, filepath.Join(root, "vitalfork.sqlite"))
	if err != nil {
		return DB{}, err
	}
	db.SetMaxOpenConns(1)
	d := DB{db}
	if _, err = db.Exec(migration); err == nil {
		var count string
		if err = db.QueryRow("SELECT CAST(count(*) AS TEXT) AS data FROM active").Scan(&count); err == nil && count == "0" {
			err = d.seed()
		} else if err == nil && !d.current() {
			// Saved runs belong to the data they were computed from. Set the old
			// file aside intact and start clean instead of mixing the two.
			db.Close()
			if err = setAside(root); err != nil {
				return DB{}, err
			}
			return openDB(root)
		}
	}
	if err != nil {
		db.Close()
	}
	return d, err
}

// A deployment leaves this marker. The next service start resets the database,
// so the version still running never loses the file underneath it.
func requestReset(root string) error {
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, "reset"), nil, 0600)
}
func applyReset(root string) error {
	marker := filepath.Join(root, "reset")
	if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := setAside(root); err != nil {
		return err
	}
	return os.Remove(marker)
}

// Rename the database, with any journal that belongs to it, to a dated copy.
func setAside(root string) error {
	path := filepath.Join(root, "vitalfork.sqlite")
	old := filepath.Join(root, "vitalfork-before-"+time.Now().UTC().Format("20060102T150405.000000000")+".sqlite")
	for _, suffix := range []string{"-journal", "-wal", "-shm", ""} {
		if err := os.Rename(path+suffix, old+suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	fmt.Println("SQLite reset. Any previous database is kept at", old)
	return nil
}
func fixture(i int) (Case, error) {
	if i == 0 {
		return importCase(generate(0), "Fixture")
	}
	return scenario(i), nil
}

// Reports whether every active visit matches the data built into this version.
func (d DB) current() bool {
	for i, id := range ids {
		c, err := fixture(i)
		var snapshot string
		if err != nil || d.QueryRow("SELECT snapshot AS data FROM active WHERE id=?", id).Scan(&snapshot) != nil || snapshot != c.Snapshot {
			return false
		}
	}
	return true
}
func (d DB) seed() error {
	for i := range ids {
		c, err := fixture(i)
		if err != nil {
			return err
		}
		if err := d.activate(c); err != nil {
			return err
		}
	}
	return d.prefer(Pref{ids[0], "Compare", 135})
}
func (d DB) activate(c Case) error {
	if _, err := d.Exec("INSERT OR IGNORE INTO snapshots VALUES(?,?)", c.Snapshot, encode(c)); err != nil {
		return err
	}
	_, err := d.Exec("INSERT OR REPLACE INTO active VALUES(?,?)", c.ID, c.Snapshot)
	return err
}
func (d DB) prefer(p Pref) error {
	_, err := d.Exec("INSERT OR REPLACE INTO preferences VALUES(1,?)", encode(p))
	return err
}
func (d DB) one(dst any, q string, args ...any) error {
	var raw string
	if err := d.QueryRow(q, args...).Scan(&raw); err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), dst)
}
func (d DB) cases() ([]Case, error) {
	rows, err := d.Query("SELECT body AS data FROM active JOIN snapshots ON active.snapshot=snapshots.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Case
	for rows.Next() {
		var raw string
		var c Case
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if len(out) != len(ids) {
		return nil, fmt.Errorf("incomplete demo database")
	}
	return out, rows.Err()
}
func (d DB) history(snapshot string) ([]History, error) {
	rows, err := d.Query("SELECT summary AS data FROM runs WHERE snapshot=? ORDER BY rowid DESC LIMIT 30", snapshot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []History{}
	for rows.Next() {
		var s string
		var h History
		if err = rows.Scan(&s); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(s), &h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
func (d DB) save(r Run, key, action string) error {
	_, err := d.Exec("INSERT INTO runs VALUES(?,?,?,?,?)", r.ID, r.Snapshot, key, encode(r), encode(History{r.ID, r.Input.Cutoff, r.Backend, action}))
	return err
}
func (d DB) comparison(ctx *requestContext, p Plan) (Run, string, error) {
	key := hash([]any{engine, ctx.Case.Snapshot, input(ctx.Case, ctx.Cursor), signals, p.variant()})
	var r Run

	err := d.one(&r, "SELECT body AS data FROM runs WHERE cache=? ORDER BY rowid DESC LIMIT 1", key)
	if errors.Is(err, sql.ErrNoRows) {
		return compare(ctx.Case, ctx.Cursor, p), key, nil
	}
	return r, key, err
}
