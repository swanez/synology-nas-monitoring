// Package collector runs the polling loops and keeps the latest snapshot.
package collector

import (
	"context"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/swanez/synology-nas-monitoring/internal/config"
	"github.com/swanez/synology-nas-monitoring/internal/dsm"
	"github.com/swanez/synology-nas-monitoring/internal/host"
	"github.com/swanez/synology-nas-monitoring/internal/store"
)

// Source is the freshness of one data source.
type Source struct {
	UpdatedAt *time.Time `json:"updatedAt,omitempty"`
	Error     string     `json:"error,omitempty"`
}

// Growth is a volume's fill rate over the last 30 days.
type Growth struct {
	BytesPerDay float64 `json:"bytesPerDay"`
	DaysToFull  float64 `json:"daysToFull"` // -1 when not filling up
}

// Snapshot is everything the dashboard shows besides history.
type Snapshot struct {
	Now        time.Time          `json:"now"`
	DSMEnabled bool               `json:"dsmEnabled"`
	Host       host.Info          `json:"host"`
	Current    map[string]float64 `json:"current"`
	System     *dsm.System        `json:"system,omitempty"`
	Storage    *dsm.Storage       `json:"storage,omitempty"`
	Growth     map[string]Growth  `json:"growth"`
	Containers []dsm.Container    `json:"containers"`
	Update     *dsm.Update        `json:"update,omitempty"`
	Sources    map[string]Source  `json:"sources"`
}

type Collector struct {
	cfg   *config.Config
	host  *host.Collector
	dsm   *dsm.Client // nil without DSM credentials
	store *store.Store
	log   *slog.Logger

	mu   sync.RWMutex
	snap Snapshot
}

func New(cfg *config.Config, st *store.Store, log *slog.Logger) *Collector {
	c := &Collector{
		cfg:   cfg,
		host:  host.New(cfg.ProcRoot, cfg.NetInclude),
		store: st,
		log:   log,
		snap: Snapshot{
			DSMEnabled: cfg.DSMEnabled(),
			Current:    map[string]float64{},
			Growth:     map[string]Growth{},
			Sources:    map[string]Source{},
		},
	}
	if cfg.DSMEnabled() {
		c.dsm = dsm.New(cfg.DSMURL, cfg.DSMUser, cfg.DSMPassword, cfg.DSMInsecureTLS)
	}
	return c
}

// Snapshot returns a copy of the latest state.
func (c *Collector) Snapshot() Snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s := c.snap
	s.Now = time.Now()
	s.Current = maps.Clone(c.snap.Current)
	s.Growth = maps.Clone(c.snap.Growth)
	s.Sources = maps.Clone(c.snap.Sources)
	return s
}

func (c *Collector) setSource(name string, err error) {
	now := time.Now()
	src := c.snap.Sources[name]
	if err != nil {
		src.Error = err.Error()
	} else {
		src.Error = ""
		src.UpdatedAt = &now
	}
	c.snap.Sources[name] = src
}

// Run polls until ctx is cancelled.
func (c *Collector) Run(ctx context.Context) {
	var wg sync.WaitGroup
	loop := func(every time.Duration, f func(context.Context)) {
		wg.Go(func() {
			f(ctx)
			t := time.NewTicker(every)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					f(ctx)
				}
			}
		})
	}
	loop(c.cfg.HostInterval, c.pollHost)
	loop(5*time.Minute, c.rollup)
	if c.dsm != nil {
		loop(c.cfg.DSMInterval, c.pollDSM)
		loop(c.cfg.UpdateInterval, c.pollUpdate)
	}
	wg.Wait()
	if c.dsm != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c.dsm.Logout(ctx)
	}
}

func (c *Collector) pollHost(ctx context.Context) {
	info, err := c.host.Info()
	if err != nil {
		c.fail("host", err)
		return
	}
	samples, err := c.host.Sample()
	if err != nil {
		c.fail("host", err)
		return
	}
	values := make(map[string]float64, len(samples))
	for _, s := range samples {
		values[s.Key] = s.Value
	}
	if err := c.store.Write(ctx, time.Now(), values); err != nil {
		c.log.Error("writing host samples", "err", err)
	}
	c.mu.Lock()
	c.snap.Host = info
	// Keep DSM-sourced gauges (temperatures, volume usage); replace host ones.
	for k, v := range values {
		c.snap.Current[k] = v
	}
	c.setSource("host", nil)
	c.mu.Unlock()
}

func (c *Collector) pollDSM(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	values := map[string]float64{}

	sys, sysErr := c.dsm.System(ctx)
	if sys != nil && sys.TempC > 0 {
		values["sys.temp"] = sys.TempC
	}

	st, stErr := c.dsm.Storage(ctx)
	if st != nil {
		for _, d := range st.Disks {
			if d.TempC > 0 {
				values["disk."+d.ID+".temp"] = d.TempC
			}
		}
		for _, v := range st.Volumes {
			if v.TotalBytes > 0 {
				values["vol."+v.ID+".used"] = v.UsedBytes
				values["vol."+v.ID+".total"] = v.TotalBytes
			}
		}
	}

	ctrs, ctrErr := c.dsm.Containers(ctx)
	if ctrs != nil {
		running := 0
		for _, ct := range ctrs {
			if ct.Status == "running" {
				running++
			}
		}
		values["containers.running"] = float64(running)
	}

	now := time.Now()
	if len(values) > 0 {
		if err := c.store.Write(ctx, now, values); err != nil {
			c.log.Error("writing DSM samples", "err", err)
		}
	}

	growth := map[string]Growth{}
	if st != nil {
		for _, v := range st.Volumes {
			perDay, ok, err := c.store.Growth(ctx, "vol."+v.ID+".used", 30*24*time.Hour, now)
			if err != nil {
				c.log.Error("volume growth", "volume", v.ID, "err", err)
				continue
			}
			if !ok {
				continue
			}
			g := Growth{BytesPerDay: perDay, DaysToFull: -1}
			if perDay > 0 {
				g.DaysToFull = (v.TotalBytes - v.UsedBytes) / perDay
			}
			growth[v.ID] = g
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	maps.Copy(c.snap.Current, values)
	if sys != nil {
		c.snap.System = sys
	}
	c.setSource("system", sysErr)
	if st != nil {
		c.snap.Storage = st
		c.snap.Growth = growth
	}
	c.setSource("storage", stErr)
	if ctrs != nil || ctrErr == nil {
		c.snap.Containers = ctrs
	}
	c.setSource("containers", ctrErr)
	for name, err := range map[string]error{"system": sysErr, "storage": stErr, "containers": ctrErr} {
		if err != nil {
			c.log.Warn("DSM poll failed", "source", name, "err", err)
		}
	}
	// A failed update check is retried with the next DSM poll, not hours later.
	if c.snap.Sources["update"].Error != "" && sysErr == nil {
		go c.pollUpdate(context.WithoutCancel(ctx))
	}
}

func (c *Collector) pollUpdate(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	u, err := c.dsm.Update(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if u != nil {
		c.snap.Update = u
	}
	c.setSource("update", err)
	if err != nil {
		c.log.Warn("DSM update check failed", "err", err)
	}
}

func (c *Collector) rollup(ctx context.Context) {
	if err := c.store.Rollup(ctx, time.Now()); err != nil {
		c.log.Error("rollup", "err", err)
	}
}

func (c *Collector) fail(source string, err error) {
	c.log.Error("poll failed", "source", source, "err", err)
	c.mu.Lock()
	c.setSource(source, err)
	c.mu.Unlock()
}

// DSM returns the DSM client, or nil without credentials.
func (c *Collector) DSM() *dsm.Client { return c.dsm }
