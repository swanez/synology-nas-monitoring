package host

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func writeProc(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const cpuinfo = `processor	: 0
model name	: Intel(R) Celeron(R) J4125 CPU @ 2.00GHz
cpu MHz		: 1996.800
physical id	: 0
cpu cores	: 4

processor	: 1
model name	: Intel(R) Celeron(R) J4125 CPU @ 2.00GHz
physical id	: 0
cpu cores	: 4
`

func procFiles(cpuLine, disk, net string) map[string]string {
	return map[string]string{
		"cpuinfo": cpuinfo,
		"meminfo": "MemTotal: 4000000 kB\nMemFree: 1000000 kB\nMemAvailable: 3000000 kB\nBuffers: 100000 kB\nCached: 1500000 kB\nSReclaimable: 50000 kB\nSwapTotal: 2000000 kB\nSwapFree: 1500000 kB\n",
		"loadavg": "0.50 0.40 0.30 1/200 1234\n",
		"uptime":  "86400.00 300000.00\n",
		"stat":    cpuLine + "\ncpu0 1 2 3 4 5 6 7 8 0 0\n",
		"diskstats": "   8       0 sata1 " + disk + "\n" +
			"   8       1 sata1p1 1 0 8 0 1 0 8 0 0 0 0 0 0 0 0\n" +
			"   9       2 md2 1 0 8 0 1 0 8 0 0 0 0 0 0 0 0\n",
		"net/dev": "Inter-|   Receive\n face |bytes packets\n" +
			"    lo: 999 1 0 0 0 0 0 0 999 1 0 0 0 0 0 0\n" +
			"  eth0: " + net + "\n" +
			"docker0: 5 1 0 0 0 0 0 0 5 1 0 0 0 0 0 0\n",
		"sys/kernel/hostname": "MyNAS\n",
	}
}

func TestARMCPUModel(t *testing.T) {
	dir := t.TempDir()
	c := New(dir, regexp.MustCompile(`^eth\d+$`))
	files := procFiles("cpu  100 0 100 800 0 0 0 0 0 0", "0 0 0 0 0 0 0 0 0 0 0 0 0 0 0", "0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0")
	// RTD1619B (e.g. DS223): no "model name", only the core part number.
	files["cpuinfo"] = "processor\t: 0\nBogoMIPS\t: 54.00\nCPU implementer\t: 0x41\nCPU part\t: 0xd05\n\n" +
		"processor\t: 1\nCPU implementer\t: 0x41\nCPU part\t: 0xd05\n"
	writeProc(t, dir, files)
	info, err := c.Info()
	if err != nil {
		t.Fatal(err)
	}
	if info.CPUModel != "ARM Cortex-A55" || !info.CPUModelGeneric || info.CPUThreads != 2 {
		t.Errorf("ARM cpu info wrong: %+v", info)
	}
}

func TestSample(t *testing.T) {
	dir := t.TempDir()
	c := New(dir, regexp.MustCompile(`^eth\d+$`))

	writeProc(t, dir, procFiles("cpu  100 0 100 800 0 0 0 0 0 0",
		"100 0 1000 0 200 0 2000 0 0 500 0 0 0 0 0",
		"1000 10 0 0 0 0 0 0 2000 20 0 0 0 0 0 0"))
	info, err := c.Info()
	if err != nil {
		t.Fatal(err)
	}
	if info.CPUModel != "Intel(R) Celeron(R) J4125 CPU @ 2.00GHz" || info.CPUModelGeneric || info.CPUCores != 4 || info.CPUThreads != 2 || info.Hostname != "MyNAS" {
		t.Errorf("info wrong: %+v", info)
	}
	if info.MemTotal != 4000000*1024 || info.UptimeSec != 86400 {
		t.Errorf("mem/uptime wrong: %+v", info)
	}

	first, err := c.Sample()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, s := range first {
		got[s.Key] = s.Value
	}
	if _, ok := got["cpu.busy"]; ok {
		t.Error("first sample must not report rates")
	}
	if got["mem.used"] != 1000000*1024 || got["swap.used"] != 500000*1024 || got["load.15"] != 0.3 {
		t.Errorf("gauges wrong: %v", got)
	}

	// Second reading: +100 user, +100 idle jiffies; disk +1000 sectors read; eth0 +1000 rx.
	writeProc(t, dir, procFiles("cpu  200 0 100 900 0 0 0 0 0 0",
		"110 0 2000 0 200 0 2000 0 0 1500 0 0 0 0 0",
		"2000 10 0 0 0 0 0 0 2000 20 0 0 0 0 0 0"))
	second, err := c.Sample()
	if err != nil {
		t.Fatal(err)
	}
	got = map[string]float64{}
	for _, s := range second {
		got[s.Key] = s.Value
	}
	if got["cpu.busy"] != 50 || got["cpu.user"] != 50 {
		t.Errorf("cpu: want 50%% busy/user, got busy=%v user=%v", got["cpu.busy"], got["cpu.user"])
	}
	if got["disk.sata1.read_bps"] <= 0 || got["disk.sata1.write_bps"] != 0 {
		t.Errorf("disk rates wrong: %v", got)
	}
	if got["net.eth0.rx_bps"] <= 0 || got["net.eth0.tx_bps"] != 0 {
		t.Errorf("net rates wrong: %v", got)
	}
	for k := range got {
		switch k {
		case "disk.sata1p1.read_bps", "disk.md2.read_bps", "net.lo.rx_bps", "net.docker0.rx_bps":
			t.Errorf("should be filtered out: %s", k)
		}
	}
}
