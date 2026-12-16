import { LineChart, el, svgEl } from './chart.js';

const RANGES = ['1h', '6h', '24h', '7d', '30d'];
const SERIES_REFRESH = { '1h': 15e3, '6h': 30e3, '24h': 60e3, '7d': 300e3, '30d': 300e3 };
const STATUS_REFRESH = 15e3;
const SPARK_REFRESH = 60e3;

const TABS = [
  { id: 'overview', label: 'Overview' },
  { id: 'performance', label: 'Performance', charts: true },
  { id: 'storage', label: 'Storage', charts: true },
  { id: 'containers', label: 'Containers' },
];

// Addresses that open a tab and scroll to one of its groups (e.g. a drive bay links to #drives).
const ANCHORS = { drives: ['storage', 'drives-group'], temperatures: ['storage', 'temperatures-group'], volumes: ['storage', 'volumes-group'] };

let range = new URLSearchParams(location.search).get('range') || localStorage.getItem('nasmon.range');
if (!RANGES.includes(range)) range = '24h';
let activeTab = tabFromHash();
let status = null;
let statusError = null;
const charts = new Map(); // id -> {def, chart, card, nowEl, loaded: {range, at}}
let chartSignature = '';
const collapsed = new Set(JSON.parse(localStorage.getItem('nasmon.collapsed') || '[]'));
let spark = { at: 0, data: {} };
let booted = false; // the drive bays play their power-on sequence once
let gradientSeq = 0;
let pendingAnchor = null;

const $ = id => document.getElementById(id);

/* ---------- formatting ---------- */

const nf = d => new Intl.NumberFormat(undefined, { maximumFractionDigits: d, minimumFractionDigits: 0 });
const nf0 = nf(0), nf1 = nf(1), nf2 = nf(2);

function scaled(v, base, units, digits = 1) {
  let i = 0;
  while (Math.abs(v) >= base && i < units.length - 1) { v /= base; i++; }
  const f = Math.abs(v) >= 100 ? nf0 : digits === 2 ? nf2 : nf1;
  return `${f.format(v)} ${units[i]}`;
}
const bytes = v => scaled(v, 1024, ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']);
const bytesSI = v => scaled(v, 1000, ['B', 'KB', 'MB', 'GB', 'TB', 'PB']);
const byteRate = v => scaled(v, 1000, ['B/s', 'kB/s', 'MB/s', 'GB/s']);
const bitRate = v => scaled(v * 8, 1000, ['bit/s', 'kbit/s', 'Mbit/s', 'Gbit/s']);
const pct = v => `${nf1.format(v)}%`;
const pctAxis = v => `${nf0.format(v)}%`;
const temp = v => `${nf0.format(v)} °C`;
const num = v => nf2.format(v);
const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;

function duration(sec) {
  sec = Math.max(0, Math.floor(sec));
  const d = Math.floor(sec / 86400), h = Math.floor(sec % 86400 / 3600), m = Math.floor(sec % 3600 / 60);
  if (d) return `${d} d ${h} h`;
  if (h) return `${h} h ${m} min`;
  return `${m} min`;
}
function since(iso) {
  const t = Date.parse(iso);
  if (!t || t < 0) return null;
  return (Date.now() - t) / 1000;
}
const cleanCPU = s => (s || '').replace(/\((R|TM|tm)\)/g, '').replace(/\s+CPU\b/, '').replace(/\s+/g, ' ').trim();
const listText = items => items.length <= 1 ? items.join('') : `${items.slice(0, -1).join(', ')} and ${items[items.length - 1]}`;

/* ---------- status levels ---------- */

const RANK = { neutral: 0, good: 1, warning: 2, serious: 3, critical: 4 };

function level(st) {
  const v = String(st || '').toLowerCase().replace(/[\s_-]/g, '');
  if (!v) return 'neutral';
  if (['normal', 'healthy', 'running', 'online', 'ok', 'good'].includes(v)) return 'good';
  if (['crashed', 'failing', 'failed', 'abnormal', 'critical', 'broken', 'dead'].includes(v)) return 'critical';
  if (['warning', 'attention', 'degraded', 'unhealthy', 'repairing', 'notinitialized'].includes(v)) return 'warning';
  return 'neutral';
}
const worst = levels => levels.reduce((a, b) => (RANK[b] > RANK[a] ? b : a), 'neutral');
const isProblem = lv => RANK[lv] >= RANK.warning;
const LABEL = { good: 'Normal', warning: 'Warning', serious: 'Attention', critical: 'Critical', neutral: 'Unknown' };
const humanize = s => String(s || '').replace(/_/g, ' ').replace(/^./, c => c.toUpperCase());

const badge = (lv, text) => el('span', { class: `badge ${lv}`, text: text ?? LABEL[lv] });
const statusBadge = raw => badge(level(raw), raw ? humanize(raw) : LABEL[level(raw)]);
const led = lv => el('span', { class: `led ${lv}`, 'aria-hidden': 'true' });

/* ---------- data access ---------- */

const cur = k => status?.current?.[k];
const disks = () => status?.storage?.disks ?? [];
const volumes = () => status?.storage?.volumes ?? [];
const pools = () => status?.storage?.pools ?? [];
const containers = () => status?.containers ?? [];

function diskIDs() {
  if (disks().length) return disks().map(d => d.id);
  return Object.keys(status?.current ?? {}).filter(k => /^disk\..+\.read_bps$/.test(k)).map(k => k.split('.')[1]).sort();
}
function ifaces() {
  return Object.keys(status?.current ?? {}).filter(k => /^net\..+\.rx_bps$/.test(k)).map(k => k.split('.')[1]).sort();
}
const diskName = id => disks().find(d => d.id === id)?.name || id;
const netTotal = dir => ifaces().reduce((a, i) => a + (cur(`net.${i}.${dir}_bps`) ?? 0), 0);

function diskLevel(d) {
  return worst([level(d.overviewStatus || d.status), level(d.smartStatus), d.badSectorAlert || d.lowLifeAlert ? 'warning' : 'good']);
}
function diskProblems(d) {
  return [
    level(d.overviewStatus || d.status) !== 'good' && d.status && `status ${humanize(d.overviewStatus || d.status).toLowerCase()}`,
    level(d.smartStatus) !== 'good' && d.smartStatus && `S.M.A.R.T. ${d.smartStatus.toLowerCase()}`,
    d.badSectors > 0 && plural(d.badSectors, 'bad sector'),
    d.lowLifeAlert && 'low remaining life',
  ].filter(Boolean);
}
const containerLevel = c => c.health === 'unhealthy' ? 'warning'
  : c.status === 'running' ? 'good' : c.exitCode ? 'warning' : 'neutral';

/* ---------- tabs ---------- */

function tabFromHash() {
  const id = location.hash.slice(1);
  if (ANCHORS[id]) return ANCHORS[id][0];
  return TABS.some(t => t.id === id) ? id : 'overview';
}

function tabAlert(id) {
  if (!status) return null;
  let levels = [];
  if (id === 'storage') levels = [...pools().map(p => level(p.status)), ...volumes().map(v => level(v.status)), ...disks().map(diskLevel)];
  if (id === 'containers') levels = containers().map(containerLevel);
  if (id === 'overview') levels = Object.values(status.sources).map(s => (s.error ? 'warning' : 'good'));
  const bad = levels.filter(isProblem);
  return bad.length ? { level: worst(bad), count: bad.length } : null;
}

function renderTabs() {
  const list = $('tabs');
  list.replaceChildren(...TABS.map(t => {
    const selected = t.id === activeTab;
    const alert = tabAlert(t.id);
    const b = el('button', {
      class: 'tab', type: 'button', role: 'tab', id: `tab-${t.id}`,
      'aria-selected': String(selected), 'aria-controls': `panel-${t.id}`, tabindex: selected ? '0' : '-1',
    }, el('span', { text: t.label }));
    if (alert) {
      b.append(el('span', { class: `badge ${alert.level} flag`, text: String(alert.count), 'aria-hidden': 'true' }));
      b.setAttribute('aria-label', `${t.label}, ${plural(alert.count, 'problem')}`);
    }
    b.addEventListener('click', () => selectTab(t.id));
    return b;
  }));
}

// Arrow keys move between tabs (WAI-ARIA tabs pattern).
$('tabs').addEventListener('keydown', e => {
  const i = TABS.findIndex(t => t.id === activeTab);
  const next = { ArrowRight: i + 1, ArrowLeft: i - 1, Home: 0, End: TABS.length - 1 }[e.key];
  if (next == null) return;
  e.preventDefault();
  selectTab(TABS[(next + TABS.length) % TABS.length].id, true);
});

// anchorId: scroll to this group after showing the tab (the address is already set).
function selectTab(id, focusTab = false, anchorId = null) {
  const changed = activeTab !== id;
  activeTab = id;
  if (!anchorId && location.hash.slice(1) !== id) history.pushState(null, '', `#${id}`);
  if (changed && !anchorId) window.scrollTo({ top: 0 });
  for (const t of TABS) $(`panel-${t.id}`).hidden = t.id !== id;
  $('range-box').hidden = !TABS.find(t => t.id === id).charts;
  renderTabs();
  if (focusTab) $(`tab-${id}`).focus();
  if (anchorId) {
    pendingAnchor = status ? null : anchorId; // before the first data the group is still empty: scroll again then
    requestAnimationFrame(() => $(anchorId)?.scrollIntoView({ block: 'start' }));
  }
  if (status) {
    if (id === 'overview') loadSparks(); else loadSeries();
  }
}
// Links such as a drive bay (#drives) and the back button both arrive here.
function route() {
  const a = ANCHORS[location.hash.slice(1)];
  if (a) selectTab(a[0], false, a[1]); else selectTab(tabFromHash());
}
window.addEventListener('hashchange', route);

/* ---------- masthead ---------- */

function renderHeader() {
  const sys = status.system, host = status.host;
  const name = host.hostname || sys?.model || 'NAS';
  $('title').textContent = name;
  document.title = `${name} – NAS monitor`;
  $('model').textContent = sys?.model || '';
  $('dsm').textContent = sys?.dsmVersion || '';
  const upd = $('updated');
  upd.textContent = `Updated ${new Date(status.now).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' })}`;
  upd.classList.toggle('stale', !!statusError);
  if (!statusError) { upd.classList.remove('tick'); void upd.offsetWidth; upd.classList.add('tick'); } // restart the ping
}

function renderVerdict(rows) {
  let lv = worst(rows.map(r => r.level));
  let text = { good: 'All systems normal', warning: 'Needs attention', serious: 'Needs attention', critical: 'Problem detected', neutral: 'Waiting for data' }[lv];
  if (statusError) { lv = 'critical'; text = 'Monitor unreachable'; }
  $('overall').replaceChildren(badge(lv, text));
}

/* ---------- overview ---------- */

function renderBays() {
  const box = $('bays');
  const ds = disks();
  const host = status.host, sys = status.system;
  const uptime = host.uptimeSec || sys?.uptimeSec;
  $('power').replaceChildren(led(statusError ? 'critical' : 'good'), el('span', { text: uptime ? `Running for ${duration(uptime)}` : 'Running' }));
  if (!ds.length) {
    $('bays-sub').textContent = '';
    box.replaceChildren(el('p', { class: 'empty-bays', text: status.dsmEnabled ? 'No drives reported yet.' : 'Drive bays appear once the DSM API is configured.' }));
    return;
  }
  const raw = ds.reduce((a, d) => a + (d.sizeBytes || 0), 0);
  $('bays-sub').textContent = `${plural(ds.length, 'drive')}, ${bytesSI(raw)} raw`;

  const byEnclosure = new Map();
  for (const d of ds) {
    const k = d.container || '';
    if (!byEnclosure.has(k)) byEnclosure.set(k, []);
    byEnclosure.get(k).push(d);
  }
  const multi = byEnclosure.size > 1;
  let i = 0;
  box.replaceChildren(...[...byEnclosure].map(([name, list]) => el('div', { class: 'enclosure' },
    multi ? el('div', { class: 'enclosure-name', text: name || 'Enclosure' }) : null,
    el('div', { class: 'bays' }, ...list.map(d => bay(d, i++))))));
  box.classList.toggle('boot', !booted);
  booted = true;
}

// The activity LED blinks while the drive is busy, faster the busier it is,
// like the one on the real tray.
function activityLed(id) {
  const util = cur(`disk.${id}.util`);
  const on = util > 0.5;
  const period = on ? Math.max(0.14, 1.1 - util / 100).toFixed(2) : 0;
  return el('span', { class: `act${on ? ' on' : ''}`, 'aria-hidden': 'true', style: on ? `--period: ${period}s` : '' });
}

// One drive tray as it looks from the front of the NAS: a label plate with the
// readings, a light pipe with the status and activity LEDs, and the vented
// lower face, backlit harder the busier the drive is.
function bay(d, i) {
  const lv = diskLevel(d);
  const problems = diskProblems(d);
  const statusText = lv === 'good' ? 'Healthy' : humanize(problems[0] || LABEL[lv]);
  const model = [d.vendor, d.model].filter(Boolean).join(' ');
  const util = cur(`disk.${d.id}.util`);
  const load = util > 0 ? Math.min(1, util / 60) : 0; // full glow from 60% busy
  const reading = (label, value) => el('span', { class: 'reading' }, el('span', { class: 'r-label', text: label }), el('span', { class: 'r-value', text: value }));
  return el('a', {
    class: `bay ${lv}`, href: '#drives', style: `--i: ${i}; --load: ${load.toFixed(2)}`,
    'aria-label': `${d.name}: ${statusText}, ${d.tempC ? temp(d.tempC) : 'temperature unknown'}, ${bytesSI(d.sizeBytes)} ${model}${util != null ? `, ${pct(util)} busy` : ''}`,
  },
  el('div', { class: 'tray-plate' },
    el('div', { class: 'bay-top' }, el('span', { class: 'bay-name', text: d.name }), el('span', { class: 'bay-temp', text: d.tempC ? temp(d.tempC) : '' })),
    el('div', { class: 'bay-cap', text: bytesSI(d.sizeBytes) }),
    el('div', { class: 'bay-model', text: model || d.type || '', title: model }),
    el('div', { class: 'bay-foot' },
      badge(lv, statusText),
      reading('Busy', util != null ? pct(util) : '–'))),
  el('span', { class: 'tray-leds', 'aria-hidden': 'true' }, led(lv), activityLed(d.id)),
  el('div', { class: 'tray-grille', 'aria-hidden': 'true' }));
}

function healthRows() {
  const rows = [];
  const row = (name, lvl, detail, tab) => rows.push({ name, level: lvl, detail, tab });
  if (status.dsmEnabled && status.storage) {
    const pl = pools();
    row('Storage pools', worst(pl.map(p => level(p.status))), pl.map(p =>
      `${p.name}, ${p.raidType || 'unknown RAID'}${p.action ? `, ${humanize(p.action).toLowerCase()}${p.progress >= 0 ? ` ${nf0.format(p.progress)}%` : ''}` : ''}`).join('; '), 'storage');
    const vl = volumes();
    row('Volumes', worst(vl.map(v => level(v.status))), vl.map(v =>
      `${v.name} ${v.totalBytes ? pct(100 * v.usedBytes / v.totalBytes) : ''} used`).join('; '), 'storage');
    const dl = disks();
    const bad = dl.filter(d => isProblem(diskLevel(d)));
    const temps = dl.map(d => d.tempC).filter(t => t > 0);
    row('Drives', worst(dl.map(diskLevel)), bad.length
      ? `${listText(bad.map(d => d.name))}: ${diskProblems(bad[0]).join(', ')}`
      : `${plural(dl.length, 'drive')}${temps.length ? `, ${Math.min(...temps)} to ${Math.max(...temps)} °C` : ''}`, 'drives');
  }
  if (status.system) {
    row('Temperature', status.system.tempWarning ? 'warning' : 'good', `System ${temp(status.system.tempC)}`, 'temperatures');
  }
  if (status.dsmEnabled && status.containers) {
    const cs = containers();
    const running = cs.filter(c => c.status === 'running').length;
    const bad = cs.filter(c => isProblem(containerLevel(c)));
    row('Containers', bad.length ? 'warning' : cs.length ? 'good' : 'neutral',
      `${running} of ${cs.length} running${bad.length ? `; ${listText(bad.map(c => c.name))} need${bad.length === 1 ? 's' : ''} a look` : ''}`, 'containers');
  }
  const errs = Object.values(status.sources).filter(s => s.error);
  if (errs.length) row('Monitor', 'warning', `${plural(errs.length, 'data source')} failing, see Data sources below`);
  return rows;
}

function renderHealth(rows) {
  $('health').replaceChildren(...rows.map(r => el('li', {},
    r.tab ? el('a', { class: 'name', href: `#${r.tab}`, text: r.name }) : el('span', { class: 'name', text: r.name }),
    badge(r.level),
    el('span', { class: 'detail', text: r.detail }))));
}

function sparkline(points, { zero = true, max } = {}) {
  const w = 200, h = 40;
  const svg = svgEl('svg', { class: 'spark', viewBox: `0 0 ${w} ${h}`, preserveAspectRatio: 'none', 'aria-hidden': 'true' });
  if (!points || points.length < 2) return svg;
  const vs = points.map(p => p[1]);
  const lo = zero ? 0 : Math.min(...vs);
  const hi = Math.max(max ?? -Infinity, ...vs, lo + 1e-9);
  const t0 = points[0][0], t1 = points[points.length - 1][0];
  const X = t => ((t - t0) / (t1 - t0 || 1)) * w;
  const Y = v => h - 3 - ((v - lo) / (hi - lo || 1)) * (h - 6);
  const line = points.map(p => `${X(p[0]).toFixed(1)},${Y(p[1]).toFixed(1)}`).join(' L');
  const id = `spark-fade-${++gradientSeq}`;
  const grad = svgEl('linearGradient', { id, x1: '0', y1: '0', x2: '0', y2: '1' });
  grad.append(svgEl('stop', { offset: '0', class: 'fade-top' }), svgEl('stop', { offset: '1', class: 'fade-bottom' }));
  const defs = svgEl('defs');
  defs.append(grad);
  svg.append(defs,
    svgEl('path', { class: 'fill', d: `M${X(t0)},${h} L${line} L${X(t1)},${h} Z`, fill: `url(#${id})` }),
    svgEl('path', { class: 'line', d: `M${line}`, 'vector-effect': 'non-scaling-stroke' }));
  return svg;
}

function tile({ label, value, sub, tab, points, opts, desc }) {
  const a = el('a', { class: 'tile', href: `#${tab}` },
    el('span', { class: 'label', text: label }),
    el('span', { class: 'value', text: value }),
    el('span', { class: 'sub', text: sub || '' }),
    sparkline(points, opts));
  if (desc) a.setAttribute('title', desc);
  return a;
}

/* A 270° instrument dial: ticks every 5%, the arc lit up to the current value,
   and an optional notch at the last hour's peak. */
const GAUGE_SWEEP = 270;
function gaugePoint(p, r) {
  const a = (-GAUGE_SWEEP / 2 + GAUGE_SWEEP * p / 100) * Math.PI / 180;
  return [50 + r * Math.sin(a), 50 - r * Math.cos(a)];
}
function gaugeDial(value, peak) {
  const clamp = v => Math.min(100, Math.max(0, v));
  const R = 38;
  const [x0, y0] = gaugePoint(0, R), [x1, y1] = gaugePoint(100, R);
  const arc = `M${x0.toFixed(2)},${y0.toFixed(2)} A${R},${R} 0 1 1 ${x1.toFixed(2)},${y1.toFixed(2)}`;
  const svg = svgEl('svg', { class: 'dial', viewBox: '0 0 100 100', 'aria-hidden': 'true' });
  const ticks = [];
  for (let p = 0; p <= 100; p += 5) {
    const major = p % 25 === 0;
    const [ax, ay] = gaugePoint(p, major ? 44 : 45.5), [bx, by] = gaugePoint(p, 48.5);
    ticks.push(`M${ax.toFixed(2)},${ay.toFixed(2)} L${bx.toFixed(2)},${by.toFixed(2)}`);
  }
  svg.append(
    svgEl('path', { class: 'ticks', d: ticks.join(' ') }),
    svgEl('path', { class: 'track', d: arc, pathLength: '100' }));
  if (value != null) {
    const v = clamp(value);
    svg.append(svgEl('path', { class: 'level', d: arc, pathLength: '100', 'stroke-dasharray': `${v.toFixed(2)} 100` }));
    if (v > 0.5) {
      const [ex, ey] = gaugePoint(v, R);
      svg.append(svgEl('circle', { class: 'tip', cx: ex.toFixed(2), cy: ey.toFixed(2), r: '2.2' }));
    }
  }
  if (peak != null) {
    const [ax, ay] = gaugePoint(clamp(peak), R - 6.5), [bx, by] = gaugePoint(clamp(peak), R + 6.5);
    svg.append(svgEl('path', { class: 'peak', d: `M${ax.toFixed(2)},${ay.toFixed(2)} L${bx.toFixed(2)},${by.toFixed(2)}` }));
  }
  return svg;
}

// value and peak are percentages (0-100); null means no reading yet.
function gaugeTile({ label, value, sub, sub2, tab, peak, desc }) {
  // The inner wrapper is what the narrow-tile container query restyles.
  const a = el('a', { class: 'tile gauge', href: `#${tab}` }, el('span', { class: 'gauge-body' },
    el('span', { class: 'dial-wrap' },
      gaugeDial(value, peak),
      el('span', { class: 'value' },
        value != null ? nf1.format(value) : '–',
        value != null ? el('span', { class: 'unit', text: '%' }) : null)),
    el('span', { class: 'gauge-text' },
      el('span', { class: 'label', text: label }),
      el('span', { class: 'sub', text: sub || '' }),
      sub2 ? el('span', { class: 'sub dim', text: sub2 }) : null)));
  if (desc) a.setAttribute('title', desc);
  return a;
}

// Highest point of a series, as a percentage of full (cpu.busy is already a percentage).
const peakOf = (points, full = 100) => points?.length ? 100 * Math.max(...points.map(p => p[1])) / full : null;

function renderTiles() {
  const memT = status.host.memTotal;
  const used = cur('mem.used');
  const sysT = status.system?.tempC;
  const hottest = Math.max(0, ...disks().map(d => d.tempC || 0));
  const vol = volumes().find(v => v.totalBytes > 0);
  const d = spark.data;
  const netPts = sumPoints(ifaces().map(i => d[`net.${i}.rx_bps`] || []));
  const cpuPeak = peakOf(d['cpu.busy']), memPeak = memT ? peakOf(d['mem.used'], memT) : null;
  const peakText = p => p != null ? `1 h peak ${pct(p)}` : '';
  // The capacity gauges sit together, then the trend tiles.
  const gauges = [
    { label: 'CPU', tab: 'performance', value: cur('cpu.busy'), peak: cpuPeak,
      sub: cur('load.1') != null ? `Load ${num(cur('load.1'))}, ${num(cur('load.5'))}, ${num(cur('load.15'))}` : '',
      sub2: peakText(cpuPeak), desc: 'CPU busy now; the notch marks the peak of the last hour' },
    { label: 'Memory', tab: 'performance', value: used != null && memT ? 100 * used / memT : null, peak: memPeak,
      sub: used != null ? `${bytes(used)} of ${bytes(memT)}` : '', sub2: peakText(memPeak),
      desc: 'Memory used now (total minus available); the notch marks the peak of the last hour' },
  ];
  if (vol) {
    gauges.push({ label: `${vol.name} used`, tab: 'volumes', value: 100 * vol.usedBytes / vol.totalBytes,
      sub: `${bytes(vol.totalBytes - vol.usedBytes)} free`, sub2: `of ${bytes(vol.totalBytes)}`, desc: 'Space used on the volume' });
  }
  const tiles = [
    { label: 'Network in', tab: 'performance', value: bitRate(netTotal('rx')), sub: `Out ${bitRate(netTotal('tx'))}`,
      points: netPts, desc: 'Line: incoming traffic over the last hour' },
  ];
  if (sysT) {
    tiles.push({ label: 'System temperature', tab: 'temperatures', value: temp(sysT), sub: hottest ? `Hottest drive ${temp(hottest)}` : '',
      points: d['sys.temp'], opts: { zero: false }, desc: 'Line: system temperature over the last hour' });
  }
  $('tiles').replaceChildren(...gauges.map(gaugeTile), ...tiles.map(tile));
}

async function loadSparks(force = false) {
  if (!status || activeTab !== 'overview') return;
  if (!force && Date.now() - spark.at < SPARK_REFRESH) { renderTiles(); return; }
  const keys = ['cpu.busy', 'mem.used', 'sys.temp', ...ifaces().map(i => `net.${i}.rx_bps`)];
  try {
    const r = await fetch(`api/series?${new URLSearchParams({ range: '1h', keys: keys.join(',') })}`);
    if (r.ok) spark = { at: Date.now(), data: (await r.json()).series };
  } catch (e) {
    console.error('sparklines', e);
  }
  renderTiles();
}

function renderSystem() {
  const sys = status.system, host = status.host;
  // On ARM, /proc only knows the core type (e.g. "ARM Cortex-A55"); DSM names the SoC ("Realtek RTD1619B").
  const cpu = (host.cpuModelGeneric && sys?.cpu) || cleanCPU(host.cpuModel) || sys?.cpu || '–';
  const cores = host.cpuCores || sys?.cpuCores;
  const clock = sys?.cpuClockMHz ? `${nf2.format(sys.cpuClockMHz / 1000)} GHz` : '';
  const upd = status.update;
  const facts = [
    ['Model', sys?.model || '–'],
    ['CPU', cpu],
    ['Serial', sys?.serial || '–'],
    ['Cores', [cores && plural(cores, 'core'), host.cpuThreads && plural(host.cpuThreads, 'thread'), clock].filter(Boolean).join(', ') || '–'],
    ['DSM', sys?.dsmVersion || '–'],
    ['Memory', host.memTotal ? bytes(host.memTotal) : '–'],
    ['Updates', upd ? (upd.available ? badge('warning', `${upd.version || 'New version'} available`) : badge('good', 'Up to date')) : '–'],
    ['Swap', host.swapTotal ? `${bytes(cur('swap.used') ?? 0)} of ${bytes(host.swapTotal)} used` : 'None'],
    ['Uptime', duration(host.uptimeSec || sys?.uptimeSec || 0)],
    ['Kernel', host.kernel || '–'],
  ];
  $('system').replaceChildren(...facts.flatMap(([k, v]) => [el('dt', { text: k }), el('dd', {}, v)]));
}

function renderSources() {
  const names = { host: 'Host /proc', system: 'DSM system', storage: 'DSM storage', containers: 'Containers', update: 'DSM updates' };
  $('sources').replaceChildren(...Object.entries(names).filter(([k]) => status.sources[k]).map(([k, label]) => {
    const s = status.sources[k];
    const age = s.updatedAt ? since(s.updatedAt) : null;
    return el('li', {},
      el('span', { text: label }),
      s.error ? badge('warning', 'Failing') : badge('good', 'OK'),
      el('span', { class: 'meta', text: age == null ? 'No success yet' : age < 60 ? 'Last success just now' : `Last success ${duration(age)} ago` }),
      s.error ? el('span', { class: 'err', text: s.error }) : null);
  }));
}

function renderNotice() {
  $('notice').replaceChildren(...(status.dsmEnabled ? [] : [el('div', { class: 'notice',
    text: 'The DSM API is not configured, so only host metrics are shown. Set DSM_USER and DSM_PASSWORD to add drives, volumes, storage pools, containers and updates.' })]));
}

/* ---------- tables ---------- */

function table(id, head, rows, empty) {
  const thead = el('thead', {}, el('tr', {}, ...head.map(([h, cls]) => el('th', { class: cls || '', scope: 'col', text: h }))));
  const body = rows.length ? rows.map(r => el('tr', {}, ...r.map((c, i) => {
    const td = el('td', { class: head[i][1] || '' });
    if (Array.isArray(c)) td.append(...c.filter(x => x != null)); else if (c instanceof Node) td.append(c); else td.textContent = c ?? '–';
    return td;
  }))) : [el('tr', {}, el('td', { colspan: head.length, class: 'meta', text: empty }))];
  $(id).replaceChildren(thead, el('tbody', {}, ...body));
}
const subText = text => text ? el('span', { class: 'sub', text }) : null;
const stacked = (a, b) => [document.createTextNode(a || '–'), subText(b)];
const withLed = (lv, node) => el('span', { class: 'cell-status' }, led(lv), node);

function renderDisks() {
  const poolName = id => pools().find(p => p.id === id)?.name || id || '–';
  const ids = diskIDs();
  const rate = (k, f) => cur(k) != null ? f(cur(k)) : '–';
  const rows = ids.map(id => {
    const d = disks().find(x => x.id === id);
    const io = [rate(`disk.${id}.read_bps`, byteRate), rate(`disk.${id}.write_bps`, byteRate), rate(`disk.${id}.util`, pct)];
    if (!d) return [id, '–', '–', '–', '–', '–', '–', '–', '–', '–', '–', ...io];
    const alerts = [d.badSectorAlert && 'Bad sectors over threshold', d.lowLifeAlert && 'Low remaining life'].filter(Boolean).join(', ');
    return [
      withLed(diskLevel(d), el('span', {}, el('strong', { text: d.name }), subText([d.id, d.container].filter(Boolean).join(', ')))),
      stacked(d.model, d.vendor),
      d.serial,
      d.firmware,
      stacked(bytesSI(d.sizeBytes), d.isSSD ? 'SSD' : d.type),
      d.tempC ? temp(d.tempC) : '–',
      [statusBadge(d.overviewStatus || d.status), subText(alerts)],
      statusBadge(d.smartStatus),
      d.badSectors >= 0 ? nf0.format(d.badSectors) : '–',
      d.remainLifePct >= 0 ? pct(d.remainLifePct) : '–',
      poolName(d.pool),
      ...io,
    ];
  });
  table('disks', [['Drive'], ['Model'], ['Serial'], ['Firmware'], ['Capacity', 'num'], ['Temp', 'num'], ['Status'], ['S.M.A.R.T.'],
    ['Bad sectors', 'num'], ['SSD life', 'num'], ['Pool'], ['Read', 'num'], ['Write', 'num'], ['Busy', 'num']], rows,
  status.dsmEnabled ? 'No drives reported.' : 'Drive details appear once the DSM API is configured.');
  $('disk-count').textContent = ids.length ? plural(ids.length, 'drive') : '';

  const dl = disks();
  const bad = dl.filter(d => isProblem(diskLevel(d)));
  const temps = dl.map(d => d.tempC).filter(t => t > 0);
  $('drives-summary').textContent = !dl.length ? '' : [
    `${plural(dl.length, 'drive')}${temps.length ? ` between ${Math.min(...temps)} and ${Math.max(...temps)} °C` : ''}.`,
    bad.length ? `${listText(bad.map(d => `${d.name} (${diskProblems(d).join(', ')})`))} need${bad.length === 1 ? 's' : ''} attention.` : 'All drives are healthy.',
  ].join(' ');
}

function cellBar(value, max, text) {
  if (!(value >= 0)) return '–';
  const w = max > 0 ? Math.min(100, (100 * value) / max) : 0;
  return el('span', { class: 'cellbar' },
    el('span', { class: 'track' }, el('span', { class: 'fill', style: `width: ${w.toFixed(1)}%` })),
    el('span', { text }));
}

function renderContainers() {
  // Problems first, then running, then stopped; alphabetical within each.
  const order = c => (isProblem(containerLevel(c)) ? 0 : c.status === 'running' ? 1 : 2);
  const cs = [...containers()].sort((a, b) => order(a) - order(b) || a.name.localeCompare(b.name));
  const running = cs.filter(c => c.status === 'running');
  const bad = cs.filter(c => isProblem(containerLevel(c)));
  const stopped = cs.length - running.length;

  const stat = (lv, value, label) => el('div', { class: 'stat' }, el('span', { class: 'value', text: String(value) }), el('span', { class: 'label' }, led(lv), el('span', { text: label })));
  $('container-stats').replaceChildren(...(cs.length ? [
    stat('good', running.length, 'Running'),
    stat('neutral', stopped, 'Stopped'),
    stat(bad.length ? 'warning' : 'neutral', bad.length, 'Need attention'),
  ] : []));
  $('containers-summary').textContent = !status.dsmEnabled ? 'Container status appears once the DSM API is configured.'
    : !cs.length ? 'No containers in Container Manager.'
      : `${running.length} of ${cs.length} running.${bad.length ? ` ${listText(bad.map(c => c.name))} need${bad.length === 1 ? 's' : ''} a look.` : ''}`;

  const memT = status.host.memTotal;
  table('containers', [['Status'], ['Container'], ['Health'], ['Up for', 'num'], ['CPU', 'num'], ['Memory', 'num']],
    cs.map(c => {
      const lv = containerLevel(c);
      const up = since(c.startedAt), down = since(c.finishedAt);
      return [
        withLed(lv, el('span', { text: c.status === 'running' ? 'Running' : `${humanize(c.status) || 'Stopped'}${c.exitCode ? ` (code ${c.exitCode})` : ''}` })),
        [el('strong', { text: c.name }), subText(c.image)],
        c.health ? statusBadge(c.health) : el('span', { class: 'meta', text: 'No health check' }),
        c.status === 'running' ? (up != null ? duration(up) : '–') : (down != null ? `stopped ${duration(down)} ago` : '–'),
        cellBar(c.cpuPct, 100, c.cpuPct >= 0 ? pct(c.cpuPct) : ''),
        cellBar(c.memBytes, memT, c.memBytes >= 0 ? bytes(c.memBytes) : ''),
      ];
    }), status.dsmEnabled ? 'No containers.' : 'Needs the DSM API.');
}

/* ---------- storage ---------- */

function meter(fillPct, label) {
  return el('div', { class: `meter ${fillPct >= 90 ? 'critical' : fillPct >= 80 ? 'warning' : ''}`, role: 'meter',
    'aria-valuenow': fillPct.toFixed(1), 'aria-valuemin': '0', 'aria-valuemax': '100', 'aria-label': label },
  el('div', { style: `width: ${Math.min(100, fillPct).toFixed(2)}%` }));
}

function growthText(v) {
  const g = status.growth?.[v.id];
  if (!g) return 'Growth estimate after one day of history';
  if (g.bytesPerDay <= 0) return `Shrinking ${bytes(-g.bytesPerDay)} per day`;
  const full = g.daysToFull < 0 ? '' : g.daysToFull > 3650 ? ', full in 10+ years' : `, full in about ${duration(g.daysToFull * 86400).replace(/ \d+ h$/, '')}`;
  return `Growing ${bytes(g.bytesPerDay)} per day${full}`;
}

function volumeSummary(v) {
  const fill = v.totalBytes ? (100 * v.usedBytes) / v.totalBytes : 0;
  return el('div', { class: 'vol-summary' },
    el('div', { class: 'vol-line' },
      el('span', { class: 'vol-big', text: pct(fill) }),
      el('span', { class: 'meta', text: `${bytes(v.usedBytes)} of ${bytes(v.totalBytes)} used` }),
      statusBadge(v.status)),
    meter(fill, `${v.name} used`),
    el('div', { class: 'vol-facts' },
      el('span', {}, el('strong', { text: bytes(v.totalBytes - v.usedBytes) }), document.createTextNode(' free')),
      v.fs ? el('span', { text: v.fs }) : null,
      v.raidType ? el('span', { text: v.raidType }) : null,
      el('span', { text: growthText(v) })));
}

function renderPools() {
  const pl = pools();
  $('pool-count').textContent = pl.length ? plural(pl.length, 'pool') : '';
  if (!pl.length) {
    $('pools').replaceChildren(el('div', { class: 'card span-12 meta', text: status.dsmEnabled ? 'No storage pools reported.' : 'Storage pools appear once the DSM API is configured.' }));
    return;
  }
  $('pools').replaceChildren(...pl.map(p => {
    const fill = p.totalBytes ? (100 * p.usedBytes) / p.totalBytes : 0;
    const members = (p.disks || []).map(id => {
      const d = disks().find(x => x.id === id);
      return el('a', { class: 'chip', href: '#drives' }, led(d ? diskLevel(d) : 'neutral'), el('span', { text: diskName(id) }));
    });
    const activity = p.action
      ? el('div', { class: 'activity' },
        el('span', { text: `${humanize(p.action)}${p.progress >= 0 ? `, ${nf0.format(p.progress)}% done` : ''}` }),
        p.progress >= 0 ? meter(p.progress, `${humanize(p.action)} progress`) : null)
      : el('div', { class: 'activity meta', text: 'No maintenance running' });
    return el('article', { class: `card pool ${pl.length === 1 ? 'span-12' : 'span-6'}` },
      el('div', { class: 'pool-head' }, el('h4', { text: p.name }), el('span', { class: 'raid', text: p.raidType || '' }), statusBadge(p.status)),
      el('div', { class: 'vol-facts' }, el('span', {}, el('strong', { text: bytes(p.usedBytes) }), document.createTextNode(` of ${bytes(p.totalBytes)} allocated to volumes (${pct(fill)})`))),
      el('div', { class: 'chips' }, ...members),
      activity);
  }));

  const vl = volumes();
  $('vol-count').textContent = vl.length ? plural(vl.length, 'volume') : '';
  $('storage-summary').textContent = !vl.length ? '' : [
    listText(vl.map(v => `${v.name} is ${v.totalBytes ? pct((100 * v.usedBytes) / v.totalBytes) : '?'} full`)) + '.',
    ...pl.filter(p => p.action).map(p => `${p.name}: ${humanize(p.action).toLowerCase()} in progress.`),
  ].join(' ');
}

/* ---------- charts ---------- */

function chartDefs() {
  const nics = ifaces();
  const ds = diskIDs();
  const perf = [
    { id: 'compute', title: 'Compute', desc: 'Processor, memory and load', charts: [
      { id: 'cpu', title: 'CPU', span: 4, format: pctAxis, tipFormat: pct, yMax: 100,
        keys: [['cpu.user', 'User'], ['cpu.system', 'System'], ['cpu.iowait', 'I/O wait']],
        now: () => cur('cpu.busy') != null && `${pct(cur('cpu.busy'))} busy` },
      { id: 'mem', title: 'Memory', span: 4, format: bytes, base: 1024, ref: () => ({ label: 'Installed', value: status.host.memTotal }),
        keys: [['mem.used', 'Used by apps'], ['mem.cache', 'Cache']],
        now: () => cur('mem.used') != null && `${bytes(cur('mem.used'))} used` },
      { id: 'load', title: 'Load average', span: 4, format: num,
        keys: [['load.1', '1 min'], ['load.5', '5 min'], ['load.15', '15 min']],
        now: () => cur('load.1') != null && `${num(cur('load.1'))} now, ${plural(status.host.cpuThreads || 0, 'thread')}` },
    ] },
  ];
  if (nics.length) {
    perf.push({ id: 'network', title: 'Network', desc: 'Traffic per interface', charts: [
      { id: 'net', title: 'Network traffic', span: 12, format: bitRate,
        keys: nics.flatMap(i => [[`net.${i}.rx_bps`, nics.length > 1 ? `${i} in` : 'In'], [`net.${i}.tx_bps`, nics.length > 1 ? `${i} out` : 'Out']]),
        now: () => `${bitRate(netTotal('rx'))} in, ${bitRate(netTotal('tx'))} out` },
    ] });
  }
  if (ds.length) {
    perf.push({ id: 'disk', title: 'Disk activity', desc: 'Reads, writes and how busy each drive is', charts: [
      { id: 'diskio', title: 'Throughput, all drives', span: 6, format: byteRate,
        keys: ds.flatMap(d => [[`disk.${d}.read_bps`, 'r'], [`disk.${d}.write_bps`, 'w']]),
        derive: data => [
          { label: 'Read', points: sumPoints(ds.map(d => data[`disk.${d}.read_bps`] || [])) },
          { label: 'Write', points: sumPoints(ds.map(d => data[`disk.${d}.write_bps`] || [])) },
        ],
        now: () => {
          const r = ds.reduce((a, d) => a + (cur(`disk.${d}.read_bps`) ?? 0), 0), w = ds.reduce((a, d) => a + (cur(`disk.${d}.write_bps`) ?? 0), 0);
          return `${byteRate(r)} read, ${byteRate(w)} write`;
        } },
      { id: 'diskutil', title: 'Drive busy time', span: 6, format: pctAxis, tipFormat: pct, yMax: 100,
        keys: ds.slice(0, 8).map(d => [`disk.${d}.util`, diskName(d)]),
        now: () => {
          const busiest = Math.max(0, ...ds.map(d => cur(`disk.${d}.util`) ?? 0));
          return `busiest ${pct(busiest)}`;
        } },
    ] });
  }

  const drive = status.dsmEnabled ? [
    { id: 'temps', title: 'Temperatures', span: 12, format: temp, zero: false,
      keys: [['sys.temp', 'System'], ...ds.slice(0, 7).map(d => [`disk.${d}.temp`, diskName(d)])],
      now: () => status.system?.tempC && `system ${temp(status.system.tempC)}` },
  ] : [];

  const vl = volumes().filter(v => v.totalBytes > 0);
  const vols = vl.map(v => ({
    id: `vol-${v.id}`, title: v.name, span: vl.length === 1 ? 12 : 6, volume: v.id, format: bytes, base: 1024, area: true,
    ref: () => ({ label: 'Capacity', value: volumes().find(x => x.id === v.id)?.totalBytes ?? 0 }),
    keys: [[`vol.${v.id}.used`, 'Used']],
    now: () => {
      const x = volumes().find(y => y.id === v.id);
      return x && `${pct((100 * x.usedBytes) / x.totalBytes)} used`;
    },
  }));
  return { perf, drive, vols };
}

function sumPoints(lists) {
  const m = new Map();
  for (const l of lists) for (const [t, v] of l) m.set(t, (m.get(t) ?? 0) + v);
  return [...m.entries()].sort((a, b) => a[0] - b[0]);
}

function chevron() {
  const svg = svgEl('svg', { class: 'chevron', viewBox: '0 0 16 16', 'aria-hidden': 'true' });
  svg.append(svgEl('path', { d: 'M4 6l4 4 4-4', fill: 'none', stroke: 'currentColor', 'stroke-width': '1.75', 'stroke-linecap': 'round', 'stroke-linejoin': 'round' }));
  return svg;
}

function chartCard(def, panel) {
  const bodyId = `chart-body-${def.id}`;
  const isCollapsed = collapsed.has(def.id);
  const toggle = el('button', { class: 'collapse-btn', type: 'button', 'aria-expanded': String(!isCollapsed), 'aria-controls': bodyId },
    chevron(), el('span', { text: def.title }));
  const nowEl = el('span', { class: 'now' });
  const tbl = el('button', { class: 'ghost table-toggle', type: 'button', text: 'Table', 'aria-pressed': 'false' });
  const inner = el('div', { class: 'inner' });
  if (def.volume) inner.append(el('div', { class: 'vol-slot' }));
  const chartRoot = el('div');
  inner.append(chartRoot);
  const body = el('div', { class: 'chart-body', id: bodyId }, inner);
  const card = el('article', { class: `card chart-card span-${def.span || 6}${isCollapsed ? ' collapsed' : ''}` },
    el('div', { class: 'chart-head' }, toggle, nowEl, tbl), body);
  if (isCollapsed) body.inert = true;

  const chart = new LineChart(chartRoot, {
    format: def.tipFormat ?? def.format, axisFormat: def.format,
    yMax: def.yMax, base: def.base, ref: def.ref, zero: def.zero ?? true, area: def.area, label: `${def.title}, last ${range}`,
  });
  toggle.addEventListener('click', () => setCollapsed(def.id, !collapsed.has(def.id)));
  tbl.addEventListener('click', () => tbl.setAttribute('aria-pressed', String(chart.toggleTable())));
  charts.set(def.id, { def, chart, card, nowEl, toggle, body, panel, loaded: null });
  return card;
}

function setCollapsed(id, on) {
  const c = charts.get(id);
  if (on) collapsed.add(id); else collapsed.delete(id);
  localStorage.setItem('nasmon.collapsed', JSON.stringify([...collapsed]));
  if (c) {
    c.card.classList.toggle('collapsed', on);
    c.toggle.setAttribute('aria-expanded', String(!on));
    c.body.inert = on;
    if (!on) loadSeries();
  }
  updateCollapseAll();
}

function updateCollapseAll() {
  for (const btn of document.querySelectorAll('[data-collapse-all]')) {
    const inPanel = [...charts.values()].filter(c => c.panel === btn.dataset.collapseAll);
    const anyOpen = inPanel.some(c => !collapsed.has(c.def.id));
    btn.textContent = anyOpen ? 'Collapse all' : 'Expand all';
    btn.hidden = !inPanel.length;
  }
}
for (const btn of document.querySelectorAll('[data-collapse-all]')) {
  btn.addEventListener('click', () => {
    const inPanel = [...charts.values()].filter(c => c.panel === btn.dataset.collapseAll);
    const collapse = inPanel.some(c => !collapsed.has(c.def.id));
    for (const c of inPanel) setCollapsed(c.def.id, collapse);
  });
}

function group({ id, title, desc, charts: defs }, panel) {
  return el('section', { class: 'group', 'aria-labelledby': `group-${id}` },
    el('div', { class: 'group-head' },
      el('h3', { id: `group-${id}`, text: title }),
      el('span', { class: 'meta', text: desc }),
      el('span', { class: 'count', text: plural(defs.length, 'chart') })),
    el('div', { class: 'grid' }, ...defs.map(d => chartCard(d, panel))));
}

function syncCharts() {
  const defs = chartDefs();
  const sig = JSON.stringify([defs.perf.map(g => g.charts), defs.drive, defs.vols].flat(2).map(d => [d.id, d.keys]));
  if (sig !== chartSignature) {
    chartSignature = sig;
    charts.clear();
    $('perf-groups').replaceChildren(...defs.perf.map(g => group(g, 'panel-performance')));
    $('drive-charts').replaceChildren(...defs.drive.map(d => chartCard(d, 'panel-storage')));
    $('volumes').replaceChildren(...(defs.vols.length ? defs.vols.map(d => chartCard(d, 'panel-storage')) :
      [el('div', { class: 'card span-12 meta', text: status.dsmEnabled ? 'No volumes reported yet.' : 'Volume usage appears once the DSM API is configured.' })]));
    updateCollapseAll();
    loadSeries();
  }
  for (const { def, nowEl, card } of charts.values()) {
    nowEl.textContent = def.now?.() || '';
    if (def.volume) {
      const v = volumes().find(x => x.id === def.volume);
      if (v) card.querySelector('.vol-slot').replaceChildren(volumeSummary(v));
    }
  }
  const cpuNow = cur('cpu.busy'), memT = status.host.memTotal, used = cur('mem.used');
  $('perf-summary').textContent = cpuNow == null ? 'Collecting the first samples.'
    : `Right now: CPU ${pct(cpuNow)} busy, memory ${memT ? pct((100 * used) / memT) : '?'} used, network ${bitRate(netTotal('rx'))} in and ${bitRate(netTotal('tx'))} out.`;
}

// Fetch history only for charts that are on the visible tab, expanded, and stale.
async function loadSeries() {
  const now = Date.now();
  const jobs = [...charts.values()].filter(c => c.panel === `panel-${activeTab}` && !collapsed.has(c.def.id)
    && (!c.loaded || c.loaded.range !== range || now - c.loaded.at >= SERIES_REFRESH[range]))
    .map(async c => {
      c.loaded = { range, at: now };
      c.chart.setLoading(true);
      try {
        const r = await fetch(`api/series?${new URLSearchParams({ range, keys: c.def.keys.map(k => k[0]).join(',') })}`);
        if (!r.ok) throw new Error(await r.text());
        const res = await r.json();
        const raw = c.def.derive ? c.def.derive(res.series) : c.def.keys.map(([k, label]) => ({ label, points: res.series[k] || [] }));
        c.chart.opt.label = `${c.def.title}, last ${range}`;
        c.chart.setData({ from: res.from, to: res.to, step: res.step, series: raw.map((sr, i) => ({ ...sr, color: `--s${i + 1}` })) });
      } catch (e) {
        c.loaded = null;
        console.error(c.def.id, e);
      } finally {
        c.chart.setLoading(false);
      }
    });
  await Promise.all(jobs);
}

/* ---------- range filter ---------- */

function renderRanges() {
  $('ranges').replaceChildren(...RANGES.map(r => {
    const b = el('button', { type: 'button', role: 'radio', 'aria-checked': String(r === range), text: r });
    b.addEventListener('click', () => {
      range = r;
      localStorage.setItem('nasmon.range', r);
      renderRanges();
      loadSeries();
    });
    return b;
  }));
}

/* ---------- main loop ---------- */

async function loadStatus() {
  try {
    const r = await fetch('api/status');
    if (!r.ok) throw new Error(`HTTP ${r.status}`);
    status = await r.json();
    statusError = null;
  } catch (e) {
    statusError = e;
  }
  if (status) {
    const rows = healthRows();
    renderHeader();
    renderVerdict(rows);
    renderNotice();
    renderBays();
    renderHealth(rows);
    renderSystem();
    renderSources();
    renderPools();
    renderDisks();
    renderContainers();
    syncCharts();
    renderTabs();
    if (activeTab === 'overview') loadSparks(); else renderTiles();
    if (pendingAnchor) {
      const id = pendingAnchor;
      pendingAnchor = null;
      requestAnimationFrame(() => $(id)?.scrollIntoView({ block: 'start' }));
    }
  } else {
    renderVerdict([]);
  }
  setTimeout(loadStatus, STATUS_REFRESH);
}

renderRanges();
route();
loadStatus();
setInterval(() => (activeTab === 'overview' ? loadSparks() : loadSeries()), 15e3);
