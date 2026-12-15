# Synology NAS Monitoring

**nasmon** is a monitoring web app for Synology NAS, written in Go and backed by SQLite. It runs as a single Docker container on the NAS and shows system health, storage, drives, performance and containers in your browser, with 30 days of history.

![The nasmon Overview tab: system facts, health, key numbers, drive bays and data sources](images/nas-monitoring.png)

## What it shows

- **Overview**: model, DSM version and updates, CPU, memory, uptime, a health summary and the drive bays.
- **Performance**: CPU, memory, load, network and disk activity charts.
- **Storage**: volumes with daily growth and a "full in N days" estimate, storage pools, drive details (S.M.A.R.T., bad sectors, temperature) and temperature history.
- **Containers**: status, health, uptime, CPU and memory of the Container Manager containers.

Performance data comes from the NAS's `/proc`; everything else comes from the DSM Web API. History is stored in SQLite: every reading for 48 hours, then 5-minute averages for 30 days.

## Setup

1. **Create a DSM account** for nasmon under **Control Panel → User & Group**. Add it to the **administrators** group (the storage and container APIs require it), and leave 2-factor authentication off for it.
2. **Copy this repository** to the NAS, e.g. to `/volume1/docker/nasmon`, and create a `.env` file next to `docker-compose.yml`:
   ```sh
   DSM_USER=nasmon
   DSM_PASSWORD='your-password'
   ```
   Keep the single quotes, so characters such as `$` or `#` in the password work.
3. **Start it** in **Container Manager → Project → Create**: select the folder and use the included `docker-compose.yml`.
4. Open `http://<nas-ip>:8080`.
