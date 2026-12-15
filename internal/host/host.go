// Package host reads performance counters straight from the NAS's /proc.
//
// Inside a container, /proc/stat, /proc/meminfo, /proc/loadavg, /proc/uptime,
// /proc/cpuinfo and /proc/diskstats already describe the whole host. Only
// /proc/net/dev is per network namespace, which is why the container runs
// with host networking.
package host

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Whole disks only: sda, sata1, nvme0n1 — not partitions (sda1, sata1p1, nvme0n1p1).
var diskRe = regexp.MustCompile(`^(sd[a-z]+|sata\d+|nvme\d+n\d+|hd[a-z]+)$`)

// Info is slow-changing host information.
type Info struct {
	Hostname string `json:"hostname"`
	CPUModel string `json:"cpuModel"`
	// CPUModelGeneric is set when /proc/cpuinfo has no model name (ARM) and
	// CPUModel is only the core type; the DSM API names the SoC better.
	CPUModelGeneric bool    `json:"cpuModelGeneric,omitempty"`
	CPUCores        int     `json:"cpuCores"`
	CPUThreads      int     `json:"cpuThreads"`
	CPUMHz          float64 `json:"cpuMHz"`
	Kernel          string  `json:"kernel"`
	MemTotal        float64 `json:"memTotal"`  // bytes
	SwapTotal       float64 `json:"swapTotal"` // bytes
	UptimeSec       float64 `json:"uptimeSec"`
	BootTimeUTC     int64   `json:"bootTime"`
}

// Sample is one measured value.
type Sample struct {
	Key   string
	Value float64
}

type cpuTimes struct{ user, nice, system, idle, iowait, irq, softirq, steal float64 }

func (c cpuTimes) total() float64 {
	return c.user + c.nice + c.system + c.idle + c.iowait + c.irq + c.softirq + c.steal
}

type diskCounters struct{ reads, sectorsRead, writes, sectorsWritten, ioTicks float64 }
type netCounters struct{ rx, tx float64 }

// Collector keeps the previous counter readings so it can report rates.
type Collector struct {
	proc  string
	netRe *regexp.Regexp

	mu       sync.Mutex
	prevAt   time.Time
	prevCPU  cpuTimes
	prevDisk map[string]diskCounters
	prevNet  map[string]netCounters
}

func New(procRoot string, netInclude *regexp.Regexp) *Collector {
	return &Collector{proc: procRoot, netRe: netInclude}
}

func (c *Collector) path(p string) string { return filepath.Join(c.proc, p) }

// Info reads CPU model, memory size and uptime.
func (c *Collector) Info() (Info, error) {
	var info Info
	if b, err := os.ReadFile(c.path("sys/kernel/hostname")); err == nil {
		info.Hostname = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile(c.path("sys/kernel/osrelease")); err == nil {
		info.Kernel = strings.TrimSpace(string(b))
	}
	if err := c.readCPUInfo(&info); err != nil {
		return info, err
	}
	mem, err := c.readMeminfo()
	if err != nil {
		return info, err
	}
	info.MemTotal = mem["MemTotal"]
	info.SwapTotal = mem["SwapTotal"]
	if b, err := os.ReadFile(c.path("uptime")); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			info.UptimeSec, _ = strconv.ParseFloat(f[0], 64)
			info.BootTimeUTC = time.Now().Add(-time.Duration(info.UptimeSec * float64(time.Second))).Unix()
		}
	}
	return info, nil
}

func (c *Collector) readCPUInfo(info *Info) error {
	f, err := os.Open(c.path("cpuinfo"))
	if err != nil {
		return err
	}
	defer f.Close()
	cores := map[string]string{} // "physical id" -> "cpu cores"
	var physID, hardware, cpuPart string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch k {
		case "processor":
			info.CPUThreads++
		case "model name":
			if info.CPUModel == "" {
				info.CPUModel = strings.Join(strings.Fields(v), " ")
			}
		case "cpu MHz":
			if info.CPUMHz == 0 {
				info.CPUMHz, _ = strconv.ParseFloat(v, 64)
			}
		case "physical id":
			physID = v
		case "cpu cores":
			cores[physID] = v
		case "Hardware": // ARM
			hardware = v
		case "CPU part":
			cpuPart = v
		}
	}
	for _, n := range cores {
		i, _ := strconv.Atoi(n)
		info.CPUCores += i
	}
	if info.CPUCores == 0 {
		info.CPUCores = info.CPUThreads
	}
	if info.CPUModel == "" && hardware != "" {
		info.CPUModel = hardware
		info.CPUModelGeneric = true
	}
	if info.CPUModel == "" && cpuPart != "" {
		info.CPUModel = armCore(cpuPart)
		info.CPUModelGeneric = true
	}
	return sc.Err()
}

// armCore names an ARM core from its /proc/cpuinfo "CPU part" number, for the
// cores Synology's ARM models use (e.g. 0xd05 in the Realtek RTD1619B).
func armCore(part string) string {
	names := map[string]string{
		"0xd03": "Cortex-A53", "0xd04": "Cortex-A35", "0xd05": "Cortex-A55",
		"0xd07": "Cortex-A57", "0xd08": "Cortex-A72", "0xd09": "Cortex-A73",
		"0xd0a": "Cortex-A75", "0xd0b": "Cortex-A76", "0xc09": "Cortex-A9",
		"0xc0f": "Cortex-A15",
	}
	if n, ok := names[strings.ToLower(part)]; ok {
		return "ARM " + n
	}
	return "ARM part " + part
}

func (c *Collector) readMeminfo() (map[string]float64, error) {
	f, err := os.Open(c.path("meminfo"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m := map[string]float64{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fs := strings.Fields(v)
		if len(fs) == 0 {
			continue
		}
		n, err := strconv.ParseFloat(fs[0], 64)
		if err != nil {
			continue
		}
		if len(fs) > 1 && fs[1] == "kB" {
			n *= 1024
		}
		m[k] = n
	}
	return m, sc.Err()
}

func (c *Collector) readCPU() (cpuTimes, error) {
	f, err := os.Open(c.path("stat"))
	if err != nil {
		return cpuTimes{}, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 9 || fs[0] != "cpu" {
			continue
		}
		v := make([]float64, 8)
		for i := range v {
			v[i], _ = strconv.ParseFloat(fs[i+1], 64)
		}
		return cpuTimes{v[0], v[1], v[2], v[3], v[4], v[5], v[6], v[7]}, nil
	}
	return cpuTimes{}, fmt.Errorf("no cpu line in %s", c.path("stat"))
}

func (c *Collector) readDisks() (map[string]diskCounters, error) {
	f, err := os.Open(c.path("diskstats"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]diskCounters{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 14 || !diskRe.MatchString(fs[2]) {
			continue
		}
		p := func(i int) float64 { n, _ := strconv.ParseFloat(fs[i], 64); return n }
		out[fs[2]] = diskCounters{reads: p(3), sectorsRead: p(5), writes: p(7), sectorsWritten: p(9), ioTicks: p(12)}
	}
	return out, sc.Err()
}

func (c *Collector) readNet() (map[string]netCounters, error) {
	f, err := os.Open(c.path("net/dev"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]netCounters{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if !c.netRe.MatchString(name) {
			continue
		}
		fs := strings.Fields(rest)
		if len(fs) < 9 {
			continue
		}
		rx, _ := strconv.ParseFloat(fs[0], 64)
		tx, _ := strconv.ParseFloat(fs[8], 64)
		out[name] = netCounters{rx, tx}
	}
	return out, sc.Err()
}

// Sample reads every counter and returns gauges plus rates since the
// previous call. The first call returns gauges only.
func (c *Collector) Sample() ([]Sample, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	var out []Sample
	add := func(k string, v float64) { out = append(out, Sample{k, v}) }

	mem, err := c.readMeminfo()
	if err != nil {
		return nil, err
	}
	add("mem.used", mem["MemTotal"]-mem["MemAvailable"])
	add("mem.cache", mem["Buffers"]+mem["Cached"]+mem["SReclaimable"])
	add("mem.total", mem["MemTotal"])
	add("swap.used", mem["SwapTotal"]-mem["SwapFree"])

	if b, err := os.ReadFile(c.path("loadavg")); err == nil {
		if fs := strings.Fields(string(b)); len(fs) >= 3 {
			for i, k := range []string{"load.1", "load.5", "load.15"} {
				v, _ := strconv.ParseFloat(fs[i], 64)
				add(k, v)
			}
		}
	}

	cpu, err := c.readCPU()
	if err != nil {
		return nil, err
	}
	disks, err := c.readDisks()
	if err != nil {
		return nil, err
	}
	nets, err := c.readNet()
	if err != nil {
		return nil, err
	}

	if !c.prevAt.IsZero() {
		dt := now.Sub(c.prevAt).Seconds()
		if dt > 0 {
			if dTotal := cpu.total() - c.prevCPU.total(); dTotal > 0 {
				pct := func(cur, prev float64) float64 { return clamp(100 * (cur - prev) / dTotal) }
				add("cpu.user", pct(cpu.user+cpu.nice, c.prevCPU.user+c.prevCPU.nice))
				add("cpu.system", pct(cpu.system+cpu.irq+cpu.softirq+cpu.steal,
					c.prevCPU.system+c.prevCPU.irq+c.prevCPU.softirq+c.prevCPU.steal))
				add("cpu.iowait", pct(cpu.iowait, c.prevCPU.iowait))
				add("cpu.busy", clamp(100-pct(cpu.idle, c.prevCPU.idle)-pct(cpu.iowait, c.prevCPU.iowait)))
			}
			for name, d := range disks {
				p, ok := c.prevDisk[name]
				if !ok {
					continue
				}
				rate := func(cur, prev float64) (float64, bool) {
					if cur < prev { // counter reset
						return 0, false
					}
					return (cur - prev) / dt, true
				}
				if v, ok := rate(d.sectorsRead, p.sectorsRead); ok {
					add("disk."+name+".read_bps", v*512)
				}
				if v, ok := rate(d.sectorsWritten, p.sectorsWritten); ok {
					add("disk."+name+".write_bps", v*512)
				}
				if v, ok := rate(d.reads, p.reads); ok {
					add("disk."+name+".read_iops", v)
				}
				if v, ok := rate(d.writes, p.writes); ok {
					add("disk."+name+".write_iops", v)
				}
				if v, ok := rate(d.ioTicks, p.ioTicks); ok { // ms busy per second
					add("disk."+name+".util", clamp(v/10))
				}
			}
			for name, n := range nets {
				p, ok := c.prevNet[name]
				if !ok {
					continue
				}
				if n.rx >= p.rx {
					add("net."+name+".rx_bps", (n.rx-p.rx)/dt)
				}
				if n.tx >= p.tx {
					add("net."+name+".tx_bps", (n.tx-p.tx)/dt)
				}
			}
		}
	}

	c.prevAt, c.prevCPU, c.prevDisk, c.prevNet = now, cpu, disks, nets
	return out, nil
}

func clamp(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}
