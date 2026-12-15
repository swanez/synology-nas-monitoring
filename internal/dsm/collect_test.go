package dsm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// Shape of SYNO.Storage.CGI.Storage load_info on DSM 7 (trimmed), with the
// type variations seen across versions: sizes as strings, remain_life as an object.
const loadInfo = `{
  "disks": [
    {"id":"sata2","name":"Drive 2","longName":"Drive 2","num_id":2,"device":"/dev/sata2","model":"ST8000VN004-3CP101  ","vendor":"Seagate","serial":"WWZ2","firm":"SC60",
     "diskType":"SATA","isSsd":false,"size_total":"8001563222016","temp":38,"status":"normal","smart_status":"normal","overview_status":"normal",
     "unc":0,"remain_life":{"trustable":true,"value":-1},"exceed_bad_sector_thr":false,"below_remain_life_thr":false,"used_by":"reuse_1","container":{"str":"DS920+","type":"internal"}},
    {"id":"sata1","name":"Drive 1","num_id":1,"device":"/dev/sata1","model":"WD80EFZZ","vendor":"WDC","serial":"WD1","firm":"81.00A81",
     "diskType":"SATA","isSsd":false,"size_total":8001563222016,"temp":"41","status":"normal","smart_status":"warning","overview_status":"warning",
     "unc":12,"remain_life":95,"exceed_bad_sector_thr":true,"used_by":"reuse_1","container":{"str":"DS920+"}}
  ],
  "storagePools": [
    {"id":"reuse_1","num_id":1,"desc":"","status":"normal","device_type":"shr_with_1_disk_protect","disks":["sata1","sata2"],
     "size":{"total":"7996312240128","used":"7990000000000"},"is_actioning":true,"progress":{"step":"data_scrubbing","percent":"42"}}
  ],
  "volumes": [
    {"id":"volume_1","vol_path":"/volume1","status":"normal","fs_type":"btrfs","pool_path":"reuse_1","device_type":"shr_with_1_disk_protect",
     "description":"","size":{"total":"7676127682560","used":"4000000000000"}}
  ]
}`

func TestParseStorage(t *testing.T) {
	o, err := decodeObj(json.RawMessage(loadInfo))
	if err != nil {
		t.Fatal(err)
	}
	st := parseStorage(o)

	if len(st.Disks) != 2 || st.Disks[0].ID != "sata1" {
		t.Fatalf("disks not sorted by slot: %+v", st.Disks)
	}
	d1, d2 := st.Disks[0], st.Disks[1]
	if d1.TempC != 41 || d1.SizeBytes != 8001563222016 || d1.BadSectors != 12 || !d1.BadSectorAlert || d1.RemainLifePct != 95 {
		t.Errorf("drive 1 parsed wrong: %+v", d1)
	}
	if d2.Model != "ST8000VN004-3CP101" || d2.RemainLifePct != -1 || d2.Container != "DS920+" {
		t.Errorf("drive 2 parsed wrong: %+v", d2)
	}

	if len(st.Pools) != 1 {
		t.Fatalf("pools: %+v", st.Pools)
	}
	p := st.Pools[0]
	if p.RAIDType != "SHR" || p.Name != "Storage Pool 1" || p.Action != "data_scrubbing" || p.Progress != 42 || len(p.Disks) != 2 {
		t.Errorf("pool parsed wrong: %+v", p)
	}

	if len(st.Volumes) != 1 {
		t.Fatalf("volumes: %+v", st.Volumes)
	}
	v := st.Volumes[0]
	if v.Name != "volume1" || v.FS != "btrfs" || v.TotalBytes != 7676127682560 || v.UsedBytes != 4e12 {
		t.Errorf("volume parsed wrong: %+v", v)
	}
}

// fakeDSM answers the API catalogue, login and one data call, and expires
// the first session to exercise re-login.
func fakeDSM(t *testing.T) (*httptest.Server, *atomic.Int32) {
	var logins atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/webapi/query.cgi", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"success":true,"data":{
			"SYNO.API.Auth":{"path":"entry.cgi","minVersion":1,"maxVersion":7},
			"SYNO.DSM.Info":{"path":"entry.cgi","minVersion":1,"maxVersion":2},
			"SYNO.Core.System":{"path":"entry.cgi","minVersion":1,"maxVersion":3}}}`))
	})
	mux.HandleFunc("/webapi/entry.cgi", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if strings.Contains(r.URL.RawQuery, "passwd") {
			t.Error("password sent in the URL")
		}
		switch r.Form.Get("api") {
		case "SYNO.API.Auth":
			if r.Form.Get("passwd") != "secret" {
				w.Write([]byte(`{"success":false,"error":{"code":400}}`))
				return
			}
			n := logins.Add(1)
			w.Write([]byte(`{"success":true,"data":{"sid":"sid` + string(rune('0'+n)) + `"}}`))
		case "SYNO.DSM.Info":
			if r.Form.Get("_sid") == "sid1" { // first session "expires"
				w.Write([]byte(`{"success":false,"error":{"code":106}}`))
				return
			}
			w.Write([]byte(`{"success":true,"data":{"model":"DS920+","serial":"ABC","version_string":"DSM 7.2.2-72806 Update 3","ram":4096,"temperature":45,"uptime":3600}}`))
		case "SYNO.Core.System":
			w.Write([]byte(`{"success":true,"data":{"cpu_vendor":"INTEL","cpu_family":"Celeron","cpu_series":"J4125","cpu_cores":"4","cpu_clock_speed":2000}}`))
		default:
			w.Write([]byte(`{"success":false,"error":{"code":102}}`))
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &logins
}

func TestSystemWithRelogin(t *testing.T) {
	srv, logins := fakeDSM(t)
	c := New(srv.URL, "nasmon", "secret", false)
	s, err := c.System(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.Model != "DS920+" || s.DSMVersion != "DSM 7.2.2-72806 Update 3" || s.CPU != "INTEL Celeron J4125" || s.CPUCores != 4 || s.TempC != 45 {
		t.Errorf("system parsed wrong: %+v", s)
	}
	if logins.Load() != 2 {
		t.Errorf("expected a re-login after session timeout, got %d logins", logins.Load())
	}
}

func TestWrongPassword(t *testing.T) {
	srv, _ := fakeDSM(t)
	c := New(srv.URL, "nasmon", "wrong", false)
	_, err := c.System(context.Background())
	if err == nil || !strings.Contains(err.Error(), "wrong account or password") {
		t.Fatalf("want a readable auth error, got %v", err)
	}
}

func TestMissingAPI(t *testing.T) {
	srv, _ := fakeDSM(t)
	c := New(srv.URL, "nasmon", "secret", false)
	if _, err := c.Containers(context.Background()); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("want 'not available' for a missing package, got %v", err)
	}
}
