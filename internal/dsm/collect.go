package dsm

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// System is the NAS's identity and system temperature.
type System struct {
	Model       string  `json:"model"`
	Serial      string  `json:"serial"`
	DSMVersion  string  `json:"dsmVersion"`
	RAMMB       float64 `json:"ramMB"`
	TempC       float64 `json:"tempC"`
	TempWarning bool    `json:"tempWarning"`
	UptimeSec   float64 `json:"uptimeSec"`
	CPU         string  `json:"cpu"` // as DSM names it, e.g. "INTEL Celeron J4125"
	CPUCores    float64 `json:"cpuCores"`
	CPUClockMHz float64 `json:"cpuClockMHz"`
}

// System merges SYNO.DSM.Info and SYNO.Core.System.
func (c *Client) System(ctx context.Context) (*System, error) {
	s := &System{}
	var firstErr error

	if data, err := c.Call(ctx, "SYNO.DSM.Info", 2, "getinfo", nil); err == nil {
		o, err := decodeObj(data)
		if err != nil {
			return nil, err
		}
		s.Model = o.str("model")
		s.Serial = o.str("serial")
		s.DSMVersion = o.str("version_string")
		s.RAMMB = o.numOr(0, "ram")
		s.TempC = o.numOr(0, "temperature")
		s.TempWarning = o.boolean("temperature_warn")
		s.UptimeSec = o.numOr(0, "uptime")
	} else {
		firstErr = err
	}

	if data, err := c.Call(ctx, "SYNO.Core.System", 1, "info", nil); err == nil {
		o, err := decodeObj(data)
		if err != nil {
			return nil, err
		}
		s.CPU = strings.Join(strings.Fields(strings.Join([]string{o.str("cpu_vendor"), o.str("cpu_family"), o.str("cpu_series")}, " ")), " ")
		s.CPUCores = o.numOr(0, "cpu_cores")
		s.CPUClockMHz = o.numOr(0, "cpu_clock_speed")
		if s.Model == "" {
			s.Model = o.str("model")
		}
		if s.Serial == "" {
			s.Serial = o.str("serial")
		}
		if s.DSMVersion == "" {
			s.DSMVersion = o.str("firmware_ver")
		}
		if s.TempC == 0 {
			s.TempC = o.numOr(0, "sys_temp")
		}
		if s.RAMMB == 0 {
			s.RAMMB = o.numOr(0, "ram_size")
		}
	} else if firstErr == nil {
		firstErr = err
	}

	if s.Model == "" && firstErr != nil {
		return nil, firstErr
	}
	return s, nil
}

// Disk is one drive as DSM's Storage Manager reports it.
type Disk struct {
	ID             string  `json:"id"`     // e.g. "sata1" or "sda": matches /proc/diskstats
	Name           string  `json:"name"`   // e.g. "Drive 1"
	Slot           float64 `json:"slot"`   // bay number
	Device         string  `json:"device"` // e.g. "/dev/sata1"
	Model          string  `json:"model"`
	Vendor         string  `json:"vendor"`
	Serial         string  `json:"serial"`
	Firmware       string  `json:"firmware"`
	Type           string  `json:"type"` // SATA, SAS, NVMe...
	IsSSD          bool    `json:"isSSD"`
	SizeBytes      float64 `json:"sizeBytes"`
	TempC          float64 `json:"tempC"`
	Status         string  `json:"status"`         // normal, warning, crashed...
	SmartStatus    string  `json:"smartStatus"`    // normal, ...
	OverviewStatus string  `json:"overviewStatus"` // DSM's summary of the above
	BadSectors     float64 `json:"badSectors"`     // -1 if unknown
	RemainLifePct  float64 `json:"remainLifePct"`  // SSDs; -1 if unknown
	BadSectorAlert bool    `json:"badSectorAlert"`
	LowLifeAlert   bool    `json:"lowLifeAlert"`
	Pool           string  `json:"pool"`
	Container      string  `json:"container"` // the enclosure: the NAS itself or an expansion unit
}

// Pool is a storage pool (RAID group).
type Pool struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Status     string   `json:"status"`
	RAIDType   string   `json:"raidType"`
	Disks      []string `json:"disks"`
	TotalBytes float64  `json:"totalBytes"`
	UsedBytes  float64  `json:"usedBytes"`
	Action     string   `json:"action"`   // e.g. data scrubbing, repairing; empty if idle
	Progress   float64  `json:"progress"` // percent of Action, -1 if unknown
}

// Volume is a mounted volume, e.g. /volume1.
type Volume struct {
	ID          string  `json:"id"`
	Path        string  `json:"path"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Status      string  `json:"status"`
	FS          string  `json:"fs"`
	Pool        string  `json:"pool"`
	RAIDType    string  `json:"raidType"`
	TotalBytes  float64 `json:"totalBytes"`
	UsedBytes   float64 `json:"usedBytes"`
}

type Storage struct {
	Disks   []Disk   `json:"disks"`
	Pools   []Pool   `json:"pools"`
	Volumes []Volume `json:"volumes"`
}

// Storage reads disks, pools and volumes from SYNO.Storage.CGI.Storage.
func (c *Client) Storage(ctx context.Context) (*Storage, error) {
	data, err := c.Call(ctx, "SYNO.Storage.CGI.Storage", 1, "load_info", nil)
	if err != nil {
		return nil, err
	}
	o, err := decodeObj(data)
	if err != nil {
		return nil, err
	}
	return parseStorage(o), nil
}

func parseStorage(o obj) *Storage {
	st := &Storage{}
	for _, d := range o.list("disks") {
		disk := Disk{
			ID:             d.str("id"),
			Name:           d.str("longName", "name"),
			Slot:           d.numOr(0, "num_id", "order"),
			Device:         d.str("device"),
			Model:          strings.TrimSpace(d.str("model")),
			Vendor:         strings.TrimSpace(d.str("vendor")),
			Serial:         d.str("serial"),
			Firmware:       d.str("firm"),
			Type:           d.str("diskType"),
			IsSSD:          d.boolean("isSsd"),
			SizeBytes:      d.numOr(0, "size_total"),
			TempC:          d.numOr(0, "temp"),
			Status:         d.str("status"),
			SmartStatus:    d.str("smart_status"),
			OverviewStatus: d.str("overview_status"),
			BadSectors:     d.numOr(-1, "unc"),
			RemainLifePct:  d.numOr(-1, "remain_life"),
			BadSectorAlert: d.boolean("exceed_bad_sector_thr"),
			LowLifeAlert:   d.boolean("below_remain_life_thr"),
			Pool:           d.str("used_by"),
			Container:      d.sub("container").str("str"),
		}
		if disk.ID == "" {
			disk.ID = strings.TrimPrefix(disk.Device, "/dev/")
		}
		st.Disks = append(st.Disks, disk)
	}
	sort.SliceStable(st.Disks, func(i, j int) bool {
		if st.Disks[i].Container != st.Disks[j].Container {
			return st.Disks[i].Container < st.Disks[j].Container
		}
		return st.Disks[i].Slot < st.Disks[j].Slot
	})

	for _, p := range o.list("storagePools") {
		size := p.sub("size")
		pool := Pool{
			ID:         p.str("id"),
			Name:       p.str("desc", "display_name"),
			Status:     p.str("status"),
			RAIDType:   raidName(p.str("device_type", "raidType")),
			Disks:      p.strings("disks"),
			TotalBytes: size.numOr(0, "total"),
			UsedBytes:  size.numOr(0, "used"),
			Progress:   -1,
		}
		if pool.Name == "" {
			pool.Name = "Storage Pool " + p.str("num_id")
		}
		if p.boolean("is_actioning") {
			prog := p.sub("progress")
			pool.Action = prog.str("step", "type")
			if pool.Action == "" {
				pool.Action = "busy"
			}
			pool.Progress = prog.numOr(-1, "percent")
		}
		st.Pools = append(st.Pools, pool)
	}

	for _, v := range o.list("volumes") {
		size := v.sub("size")
		vol := Volume{
			ID:          v.str("id"),
			Path:        v.str("vol_path"),
			Description: v.str("description", "desc"),
			Status:      v.str("status"),
			FS:          v.str("fs_type"),
			Pool:        v.str("pool_path"),
			RAIDType:    raidName(v.str("device_type", "raid_type")),
			TotalBytes:  size.numOr(0, "total"),
			UsedBytes:   size.numOr(0, "used"),
		}
		vol.Name = vol.Path
		if vol.Name == "" {
			vol.Name = vol.ID
		}
		vol.Name = strings.TrimPrefix(vol.Name, "/")
		st.Volumes = append(st.Volumes, vol)
	}
	return st
}

// raidName makes DSM's device_type readable: "shr_without_disk_protect" -> "SHR (no protection)".
func raidName(t string) string {
	switch t {
	case "":
		return ""
	case "shr_without_disk_protect":
		return "SHR (no protection)"
	case "shr_with_1_disk_protect", "shr":
		return "SHR"
	case "shr_with_2_disk_protect", "shr2":
		return "SHR-2"
	case "basic":
		return "Basic"
	}
	if strings.HasPrefix(t, "raid_") {
		return "RAID " + strings.ToUpper(strings.TrimPrefix(t, "raid_"))
	}
	return t
}

// Container is one Container Manager (Docker) container.
type Container struct {
	Name       string  `json:"name"`
	Image      string  `json:"image"`
	Status     string  `json:"status"` // running, exited, ...
	Health     string  `json:"health"` // healthy, unhealthy, starting, or empty
	StartedAt  string  `json:"startedAt"`
	FinishedAt string  `json:"finishedAt"`
	ExitCode   float64 `json:"exitCode"`
	CPUPct     float64 `json:"cpuPct"`   // -1 if unknown
	MemBytes   float64 `json:"memBytes"` // -1 if unknown
}

// Containers lists Container Manager containers with their resource use.
func (c *Client) Containers(ctx context.Context) ([]Container, error) {
	data, err := c.Call(ctx, "SYNO.Docker.Container", 1, "list",
		map[string]string{"limit": "-1", "offset": "0", "type": `"all"`})
	if err != nil {
		return nil, err
	}
	o, err := decodeObj(data)
	if err != nil {
		return nil, err
	}
	var out []Container
	for _, ct := range o.list("containers") {
		state := ct.sub("State")
		x := Container{
			Name:       strings.TrimPrefix(ct.str("name"), "/"),
			Image:      ct.str("image"),
			Status:     ct.str("status"),
			Health:     state.sub("Health").str("Status"),
			StartedAt:  state.str("StartedAt"),
			FinishedAt: state.str("FinishedAt"),
			ExitCode:   state.numOr(0, "ExitCode"),
			CPUPct:     -1,
			MemBytes:   -1,
		}
		if x.Status == "" {
			x.Status = state.str("Status")
		}
		out = append(out, x)
	}

	// Resource use is optional: older Container Manager versions lack it.
	if data, err := c.Call(ctx, "SYNO.Docker.Container.Resource", 1, "get", nil); err == nil {
		if r, err := decodeObj(data); err == nil {
			byName := map[string]obj{}
			for _, res := range r.list("resources") {
				byName[res.str("name")] = res
			}
			for i := range out {
				if res, ok := byName[out[i].Name]; ok {
					out[i].CPUPct = res.numOr(-1, "cpu")
					out[i].MemBytes = res.numOr(-1, "memory")
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Update tells whether a DSM update is available.
type Update struct {
	Available bool   `json:"available"`
	Version   string `json:"version"`
}

func (c *Client) Update(ctx context.Context) (*Update, error) {
	data, err := c.Call(ctx, "SYNO.Core.Upgrade.Server", 1, "check", nil)
	if err != nil {
		return nil, err
	}
	o, err := decodeObj(data)
	if err != nil {
		return nil, err
	}
	if u := o.sub("update"); len(u) > 0 {
		o = u
	}
	return &Update{Available: o.boolean("available"), Version: o.str("version")}, nil
}

// Dump returns the raw responses of every endpoint nasmon uses, to check
// field names against a particular DSM version.
func (c *Client) Dump(ctx context.Context) map[string]any {
	calls := []struct {
		api     string
		version int
		method  string
		params  map[string]string
	}{
		{"SYNO.DSM.Info", 2, "getinfo", nil},
		{"SYNO.Core.System", 1, "info", nil},
		{"SYNO.Storage.CGI.Storage", 1, "load_info", nil},
		{"SYNO.Docker.Container", 1, "list", map[string]string{"limit": "-1", "offset": "0", "type": `"all"`}},
		{"SYNO.Docker.Container.Resource", 1, "get", nil},
		{"SYNO.Core.Upgrade.Server", 1, "check", nil},
	}
	out := map[string]any{}
	for _, call := range calls {
		key := fmt.Sprintf("%s/%s", call.api, call.method)
		data, err := c.Call(ctx, call.api, call.version, call.method, call.params)
		if err != nil {
			out[key] = map[string]string{"error": err.Error()}
			continue
		}
		out[key] = data
	}
	return out
}
