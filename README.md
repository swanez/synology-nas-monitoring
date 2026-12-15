# Synology NAS Monitoring

`nasmon` is a small, self-contained monitor and dashboard for a Synology NAS. It runs as one container under Container Manager. It reads performance counters straight from the NAS's `/proc` and gets health, storage and service data from the DSM Web API. History is kept in SQLite.

It replaces the previous Prometheus + Grafana + SNMP Exporter + Nginx stack: one ~15 MB image instead of four containers, and no SNMP.

![The nasmon Overview tab: system facts, health, key numbers, drive bays and data sources](images/nas-monitoring.png)

## What it shows

| Area | Details | Source |
|---|---|---|
| **System** | Model, serial, DSM version, update available, exact CPU model, cores/threads, RAM, swap, uptime, kernel | DSM API + `/proc` |
| **Health** | Storage pool and volume status (incl. scrubbing/repair progress), drive status, S.M.A.R.T., bad sectors, SSD life, system temperature, container problems | DSM API |
| **Performance** | CPU (user/system/I/O wait), memory (apps vs cache), load average, network per interface, disk throughput, per-drive busy time | `/proc` |
| **Capacity** | Volume usage, free space, growth per day and an estimated "full in N days" (linear fit over 30 days) | DSM API |
| **Drives** | Slot, model, serial, firmware, capacity, temperature, status, S.M.A.R.T., bad sectors, SSD life, pool, live read/write/busy | DSM API + `/proc` |
| **Containers** | Status, health check, uptime/exit code, CPU and memory | DSM API (Container Manager) |

The dashboard has four tabs: **Overview** (drive bays, health, key numbers), **Performance**, **Storage** (volumes, storage pools, drives, temperatures) and **Containers**. A tab shows a warning count when something in it needs attention, and each tab has its own address for bookmarks; `#drives` and `#temperatures` open the Storage tab at that section. Charts are grouped by category and collapse to their title and current value (remembered per browser); collapsed charts load no data. Time ranges: 1 h, 6 h, 24 h, 7 d, 30 d. Every chart has a table view. The theme is dark only. On the drive bays, the second LED blinks while the drive is busy, faster the busier it is.

## How it works

```
 /proc (host-wide)  ──┐  every 15 s
                      ├──► nasmon ──► SQLite (/data/nasmon.db) ──► dashboard + JSON API on :8080
 DSM Web API (127.0.0.1:5000) ──┘  every 60 s (update check every 6 h)
```

- **Host metrics** come from `/proc/stat`, `/proc/meminfo`, `/proc/loadavg`, `/proc/diskstats`, `/proc/net/dev` and `/proc/cpuinfo`. The container uses host networking so that `/proc/net/dev` shows the NAS's own interfaces and DSM is reachable on `127.0.0.1`.
- **DSM data** comes from `SYNO.DSM.Info`, `SYNO.Core.System`, `SYNO.Storage.CGI.Storage`, `SYNO.Docker.Container` and `SYNO.Core.Upgrade.Server`. Each source fails independently: if one breaks, the others keep working and the error shows at the bottom of the page.
- **History is kept for 30 days.** Every 15-second reading is kept for 48 hours. After that, only one average per 5 minutes remains. The 1 h, 6 h and 24 h views use the 15-second readings; 7 d and 30 d use the 5-minute averages, so spikes shorter than 5 minutes are smoothed out there. The database stays around a few tens of MB.

## Deployment

### 1. Create a DSM account for the monitor

The storage and container APIs require admin rights, so create a dedicated account:

1. **Control Panel → User & Group → Create**, e.g. `nasmon`, with a strong password.
2. Add it to the **administrators** group.
3. Leave 2-factor authentication **off** for this account: API logins cannot answer a 2FA prompt.
4. Optionally, under **Applications**, deny it everything except DSM.

The password is sent only over the NAS's loopback interface (`127.0.0.1`) in a POST body, never in a URL.

### 2. Copy the project to the NAS

Copy this repository to e.g. `/volume1/docker/nasmon`, then create a `.env` file next to `docker-compose.yml` with the DSM account from step 1:

```sh
DSM_USER=nasmon
DSM_PASSWORD='your-password'
```

Keep the single quotes around the password, so characters such as `$` or `#` are read literally. `.env` is git-ignored; keep it readable only by you (`chmod 600 .env`).

If DSM redirects HTTP to HTTPS (**Control Panel → Login Portal**), set `DSM_URL=https://127.0.0.1:5001` and `DSM_INSECURE_TLS=true` (DSM's certificate does not match `127.0.0.1`).

### 3. Start it in Container Manager

**Container Manager → Project → Create**, set the path to the folder above, and use the existing `docker-compose.yml`. Container Manager builds the image (this needs internet access once, to download Go modules) and starts it.

Open `http://<nas-ip>:8080`.

### Migrating from the old Prometheus/Grafana stack

1. In Container Manager, stop and delete the old project (`prometheus`, `grafana`, `snmp-exporter`, `nginx`). Port 8080 is then free for nasmon.
2. Optionally delete the old `prometheus_data` and `grafana_data` volumes. Old history is not imported.
3. SNMP is no longer needed. You can turn it off under **Control Panel → Terminal & SNMP**.

## Configuration

All settings are environment variables, set in `.env`:

| Variable | Default | Meaning |
|---|---|---|
| `DSM_USER`, `DSM_PASSWORD` | — | DSM account. Without them only host metrics are shown. `DSM_PASSWORD_FILE` reads the password from a file instead. |
| `DSM_URL` | `http://127.0.0.1:5000` | DSM Web API address |
| `DSM_INSECURE_TLS` | `false` | Accept DSM's self-signed certificate |
| `NASMON_AUTH_USER`, `NASMON_AUTH_PASSWORD` | — | If set, the dashboard asks for this login (HTTP basic auth). Recommended if the NAS is reachable beyond your LAN. |
| `NASMON_LISTEN` | `:8080` | Listen address |
| `NASMON_NET_INCLUDE` | `^(eth\d+\|bond\d+\|ovs_eth\d+\|ovs_bond\d+)$` | Regular expression for the network interfaces to chart. With Open vSwitch enabled (Virtual Machine Manager), traffic shows on `ovs_eth*`. |
| `NASMON_HOST_INTERVAL` | `15s` | `/proc` sampling interval |
| `NASMON_DSM_INTERVAL` | `60s` | DSM polling interval |
| `NASMON_UPDATE_INTERVAL` | `6h` | DSM update check interval |
| `NASMON_DB` | `/data/nasmon.db` | SQLite file |

## API

- `GET /api/status`: the current snapshot (system, storage, containers, current values, data source errors).
- `GET /api/series?range=24h&keys=cpu.user,mem.used`: history. `range` is one of `1h 6h 24h 7d 30d`. Keys include `cpu.{user,system,iowait,busy}`, `mem.{used,cache}`, `load.{1,5,15}`, `net.<if>.{rx,tx}_bps`, `disk.<id>.{read_bps,write_bps,read_iops,write_iops,util,temp}`, `sys.temp`, `vol.<id>.{used,total}`.
- `GET /healthz`

## Troubleshooting

- **A section says "Failing"**: the error text is under *Data sources* at the bottom of the page, and in `docker logs nasmon`. DSM error 105 means the account is not an administrator. Auth error 403 or 406 means the account has 2FA.
- **A field looks wrong or empty**: DSM's API is not officially documented and field names vary between DSM versions. This prints the raw responses nasmon parses:
  ```sh
  docker exec nasmon /nasmon dump > dsm-dump.json
  ```
  The output contains serial numbers, so review it before sharing.
- **No network chart**: check the interface names with `cat /proc/net/dev` on the NAS and set `NASMON_NET_INCLUDE`.

## Development

Go 1.27, no CGO (pure-Go SQLite via `modernc.org/sqlite`). The UI is plain HTML/CSS/JS in `internal/web/static`, embedded in the binary. The UI fonts are IBM Plex Sans and Chakra Petch (both SIL Open Font License, see `OFL-LICENSE.txt` and `OFL-LICENSE-chakra-petch.txt` in `internal/web/static/fonts/`), bundled so the dashboard needs no internet access.

```sh
sudo dnf install golang    # once
go test ./...
```

### Working on the UI

```sh
scripts/dev.sh
```

Open http://127.0.0.1:8090, edit files in `internal/web/static/`, and refresh the browser: no rebuild needed. The script starts a local nasmon that reads the NAS's DSM API with the credentials in `.env` (drives, volumes, containers, temperatures are the NAS's), while CPU, memory, network and disk I/O charts show your computer. Its history goes to `dev.db` (git-ignored).

Once nasmon runs on the NAS, use its data instead, history included:

```sh
NASMON_DEV_API=http://192.168.1.5:8080 scripts/dev.sh
```

Both modes run `nasmon dev`, which serves the UI from disk and forwards `/api/` to another nasmon. Changes to Go code still need a restart of the script.

```
cmd/nasmon/          entry point (serve, dump, healthcheck, dev)
scripts/dev.sh       UI development server
internal/host/       /proc readers
internal/dsm/        DSM Web API client and parsers
internal/store/      SQLite storage, rollups, growth estimate
internal/collector/  polling loops and the current snapshot
internal/web/        HTTP server, JSON API, embedded dashboard
```

## Planned

- DownloadStation: compare the queue and active tasks with the files in the torrent download folders, to keep them in sync.
