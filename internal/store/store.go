// Package store keeps metric history in SQLite.
//
// Two tiers: raw samples (48 h) and 5-minute rollups (30 days). Ranges up
// to 24 h read raw samples, longer ones the 5-minute rollups.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	rawRetention = 48 * time.Hour
	r5mRetention = 30 * 24 * time.Hour
	// Buckets close this long after their end, so late samples still count.
	rollupLag = 60
)

const schema = `
CREATE TABLE IF NOT EXISTS series (id INTEGER PRIMARY KEY, key TEXT NOT NULL UNIQUE);
CREATE TABLE IF NOT EXISTS raw (sid INTEGER NOT NULL, ts INTEGER NOT NULL, v REAL NOT NULL, PRIMARY KEY (sid, ts)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS r5m (sid INTEGER NOT NULL, ts INTEGER NOT NULL, avg REAL, min REAL, max REAL, PRIMARY KEY (sid, ts)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS state (k TEXT PRIMARY KEY, v TEXT NOT NULL);
`

type Store struct {
	db *sql.DB

	mu  sync.Mutex
	ids map[string]int64
}

func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer; reads are small
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("creating schema: %w", err)
	}
	return &Store{db: db, ids: map[string]int64{}}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) seriesID(ctx context.Context, key string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.ids[key]; ok {
		return id, nil
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO series (key) VALUES (?)`, key); err != nil {
		return 0, err
	}
	var id int64
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM series WHERE key = ?`, key).Scan(&id); err != nil {
		return 0, err
	}
	s.ids[key] = id
	return id, nil
}

// Write stores one sample per key at time ts.
func (s *Store) Write(ctx context.Context, ts time.Time, values map[string]float64) error {
	type row struct {
		id int64
		v  float64
	}
	rows := make([]row, 0, len(values))
	for k, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		id, err := s.seriesID(ctx, k)
		if err != nil {
			return err
		}
		rows = append(rows, row{id, v})
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO raw (sid, ts, v) VALUES (?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.ExecContext(ctx, r.id, ts.Unix(), r.v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) getState(ctx context.Context, k string) (int64, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT v FROM state WHERE k = ?`, k).Scan(&v)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(v, 10, 64)
}

func setState(ctx context.Context, tx *sql.Tx, k string, v int64) error {
	_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO state (k, v) VALUES (?, ?)`, k, strconv.FormatInt(v, 10))
	return err
}

// Rollup aggregates closed buckets into the 5-minute tier, then deletes
// data past each tier's retention.
func (s *Store) Rollup(ctx context.Context, now time.Time) error {
	t := now.Unix() - rollupLag
	steps := []struct {
		state, src, dst, avg, min, max string
		size                           int64
	}{
		{"rollup.r5m", "raw", "r5m", "avg(v)", "min(v)", "max(v)", 300},
	}
	for _, st := range steps {
		end := t / st.size * st.size
		start, err := s.getState(ctx, st.state)
		if err != nil {
			return err
		}
		if start == 0 {
			var minTS sql.NullInt64
			if err := s.db.QueryRowContext(ctx, `SELECT min(ts) FROM `+st.src).Scan(&minTS); err != nil {
				return err
			}
			if !minTS.Valid {
				continue // nothing to roll up yet
			}
			start = minTS.Int64 / st.size * st.size
		}
		if start >= end {
			continue
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		q := fmt.Sprintf(`INSERT OR REPLACE INTO %s (sid, ts, avg, min, max)
			SELECT sid, (ts / %d) * %d AS b, %s, %s, %s FROM %s
			WHERE ts >= ? AND ts < ? GROUP BY sid, b`, st.dst, st.size, st.size, st.avg, st.min, st.max, st.src)
		if _, err := tx.ExecContext(ctx, q, start, end); err != nil {
			tx.Rollback()
			return fmt.Errorf("rollup %s: %w", st.dst, err)
		}
		if err := setState(ctx, tx, st.state, end); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}

	for table, keep := range map[string]time.Duration{"raw": rawRetention, "r5m": r5mRetention} {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE ts < ?`, now.Add(-keep).Unix()); err != nil {
			return fmt.Errorf("pruning %s: %w", table, err)
		}
	}
	return nil
}

// Point is one (unix seconds, value) pair.
type Point [2]float64

// Series returns each key's values between from and to, averaged into
// buckets so that no series has more than about maxPoints points.
func (s *Store) Series(ctx context.Context, keys []string, from, to time.Time, maxPoints int) (step int64, out map[string][]Point, err error) {
	span := to.Sub(from)
	table, col, res := "r5m", "avg", int64(300)
	if span <= 24*time.Hour && time.Since(from) <= rawRetention {
		table, col, res = "raw", "v", 1
	}
	step = int64(math.Ceil(span.Seconds() / float64(maxPoints)))
	step = max(res, (step+res-1)/res*res)

	out = make(map[string][]Point, len(keys))
	for _, k := range keys {
		s.mu.Lock()
		id, ok := s.ids[k]
		s.mu.Unlock()
		if !ok {
			if err := s.db.QueryRowContext(ctx, `SELECT id FROM series WHERE key = ?`, k).Scan(&id); err != nil {
				if err == sql.ErrNoRows {
					continue
				}
				return 0, nil, err
			}
		}
		q := fmt.Sprintf(`SELECT (ts / %d) * %d AS b, avg(%s) FROM %s WHERE sid = ? AND ts >= ? AND ts < ? GROUP BY b ORDER BY b`, step, step, col, table)
		rows, err := s.db.QueryContext(ctx, q, id, from.Unix(), to.Unix())
		if err != nil {
			return 0, nil, err
		}
		pts := []Point{}
		for rows.Next() {
			var b int64
			var v float64
			if err := rows.Scan(&b, &v); err != nil {
				rows.Close()
				return 0, nil, err
			}
			pts = append(pts, Point{float64(b), v})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, nil, err
		}
		out[k] = pts
	}
	return step, out, nil
}

// Growth fits a straight line through key's 5-minute averages over the
// window and returns its slope per day. ok is false with under a day of data.
func (s *Store) Growth(ctx context.Context, key string, window time.Duration, now time.Time) (perDay float64, ok bool, err error) {
	t0 := now.Add(-window).Unix()
	rows, err := s.db.QueryContext(ctx, `SELECT r.ts, r.avg FROM r5m r JOIN series s ON s.id = r.sid WHERE s.key = ? AND r.ts >= ? ORDER BY r.ts`,
		key, t0)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	var n, sx, sy, sxx, sxy, first, last float64
	for rows.Next() {
		var ts int64
		var v float64
		if err := rows.Scan(&ts, &v); err != nil {
			return 0, false, err
		}
		x := float64(ts-t0) / 86400 // days since window start: keeps the sums well-conditioned
		if n == 0 {
			first = x
		}
		last = x
		n++
		sx += x
		sy += v
		sxx += x * x
		sxy += x * v
	}
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	if n < 12 || last-first < 1 {
		return 0, false, nil
	}
	den := n*sxx - sx*sx
	if den == 0 {
		return 0, false, nil
	}
	return (n*sxy - sx*sy) / den, true, nil
}
