package store

import (
	"context"
	"math"
	"path/filepath"
	"testing"
	"time"
)

func TestRollupAndSeries(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Two hours of 15-second samples ending now; value = minutes since start.
	now := time.Now().Truncate(time.Second)
	start := now.Add(-2 * time.Hour)
	for ts := start; ts.Before(now); ts = ts.Add(15 * time.Second) {
		if err := s.Write(ctx, ts, map[string]float64{"cpu.busy": ts.Sub(start).Minutes()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Rollup(ctx, now); err != nil {
		t.Fatal(err)
	}
	// Running again must be a no-op, not a double count.
	if err := s.Rollup(ctx, now); err != nil {
		t.Fatal(err)
	}

	var n5 int
	s.db.QueryRow(`SELECT count(*) FROM r5m`).Scan(&n5)
	if n5 < 22 || n5 > 25 {
		t.Errorf("expected ~24 five-minute buckets, got %d", n5)
	}

	step, data, err := s.Series(ctx, []string{"cpu.busy", "missing.key"}, now.Add(-time.Hour), now, 720)
	if err != nil {
		t.Fatal(err)
	}
	if step != 5 {
		t.Errorf("1h over raw at 720 points: want step 5, got %d", step)
	}
	pts := data["cpu.busy"]
	if len(pts) < 230 || len(pts) > 245 {
		t.Errorf("want ~240 points for one hour of 15s data, got %d", len(pts))
	}
	if _, ok := data["missing.key"]; ok {
		t.Error("unknown key should be absent")
	}
	for i := 1; i < len(pts); i++ {
		if pts[i][0] <= pts[i-1][0] {
			t.Fatal("points not in time order")
		}
	}
}

func TestGrowth(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// A volume growing exactly 10 GB per day, sampled hourly into r5m for 5 days.
	now := time.Now()
	id, _ := s.seriesID(ctx, "vol.volume_1.used")
	for h := 5 * 24; h >= 0; h-- {
		ts := now.Add(-time.Duration(h) * time.Hour).Unix()
		v := 1e12 + 10e9*float64(5*24-h)/24
		if _, err := s.db.Exec(`INSERT INTO r5m (sid, ts, avg, min, max) VALUES (?, ?, ?, ?, ?)`, id, ts, v, v, v); err != nil {
			t.Fatal(err)
		}
	}
	perDay, ok, err := s.Growth(ctx, "vol.volume_1.used", 30*24*time.Hour, now)
	if err != nil || !ok {
		t.Fatalf("growth: ok=%v err=%v", ok, err)
	}
	if math.Abs(perDay-10e9) > 1e6 {
		t.Errorf("want 10 GB/day, got %.0f", perDay)
	}

	if _, ok, _ := s.Growth(ctx, "vol.none.used", 30*24*time.Hour, now); ok {
		t.Error("no data should give ok=false")
	}
}

func TestRetention(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Now()
	id, _ := s.seriesID(ctx, "sys.temp")
	for _, age := range []time.Duration{31 * 24 * time.Hour, 29 * 24 * time.Hour} {
		if _, err := s.db.Exec(`INSERT INTO r5m (sid, ts, avg, min, max) VALUES (?, ?, 40, 40, 40)`, id, now.Add(-age).Unix()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Write(ctx, now.Add(-3*24*time.Hour), map[string]float64{"sys.temp": 40}); err != nil {
		t.Fatal(err)
	}
	if err := s.Rollup(ctx, now); err != nil {
		t.Fatal(err)
	}

	var raw, r5m int
	s.db.QueryRow(`SELECT count(*) FROM raw`).Scan(&raw)
	s.db.QueryRow(`SELECT count(*) FROM r5m WHERE ts < ?`, now.Add(-30*24*time.Hour).Unix()).Scan(&r5m)
	if raw != 0 {
		t.Errorf("raw samples older than 48 h should be deleted, %d left", raw)
	}
	if r5m != 0 {
		t.Errorf("5-minute averages older than 30 days should be deleted, %d left", r5m)
	}

	step, data, err := s.Series(ctx, []string{"sys.temp"}, now.Add(-30*24*time.Hour), now, 720)
	if err != nil {
		t.Fatal(err)
	}
	if step != 3600 || len(data["sys.temp"]) != 2 { // the 29-day-old point plus the rolled-up 3-day-old sample
		t.Errorf("30d view: want step 3600 and 2 points, got step %d, %d points", step, len(data["sys.temp"]))
	}
}
