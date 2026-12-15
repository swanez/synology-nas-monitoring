// A small SVG time-series line chart: hairline grid, 2px lines, crosshair
// tooltip listing every series, legend for 2+ series, and a table view.

const NS = 'http://www.w3.org/2000/svg';
const M = { top: 10, right: 14, bottom: 24, left: 64 };
const HEIGHT = 200;
const TABLE_STEP = 15 * 60; // seconds per table row
let chartSeq = 0; // unique ids for per-chart SVG gradients

function el(tag, attrs = {}, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === 'class') e.className = v;
    else if (k === 'text') e.textContent = v;
    else if (k === 'style') e.style.cssText = v; // CSSOM: allowed by the CSP, unlike style attributes
    else e.setAttribute(k, v);
  }
  for (const k of kids) if (k != null) e.append(k);
  return e;
}

function s(tag, attrs = {}) {
  const e = document.createElementNS(NS, tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === 'style') e.style.cssText = v;
    else e.setAttribute(k, v);
  }
  return e;
}

function niceStep(range, count) {
  const raw = range / count;
  const mag = 10 ** Math.floor(Math.log10(raw));
  const n = raw / mag;
  return (n <= 1 ? 1 : n <= 2 ? 2 : n <= 2.5 ? 2.5 : n <= 5 ? 5 : 10) * mag;
}

const TIME_STEPS = [60, 300, 900, 1800, 3600, 7200, 10800, 21600, 43200, 86400, 172800, 604800, 1209600, 2592000, 7776000];

function timeTicks(from, to, width) {
  const want = Math.max(2, Math.min(7, Math.floor(width / 90)));
  const span = to - from;
  const step = TIME_STEPS.find(t => span / t <= want) ?? TIME_STEPS[TIME_STEPS.length - 1];
  const tz = new Date(from * 1000).getTimezoneOffset() * 60; // align ticks to local time
  const ticks = [];
  for (let t = Math.ceil((from - tz) / step) * step + tz; t <= to; t += step) ticks.push(t);
  return { ticks, step };
}

const fmtHM = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' });
const fmtDay = new Intl.DateTimeFormat(undefined, { day: 'numeric', month: 'short' });
const fmtFull = new Intl.DateTimeFormat(undefined, { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });

function tickLabel(t, step) {
  const d = new Date(t * 1000);
  return step >= 86400 ? fmtDay.format(d) : fmtHM.format(d);
}

export class LineChart {
  /**
   * @param {HTMLElement} root  element to render into
   * @param {object} opt
   *   format(v)   formats a value for tooltip and table
   *   axisFormat  formats y-axis ticks (default: format)
   *   yMax        fixed top of the y axis (e.g. 100 for percent), or a function returning it
   *   base        1024 for byte sizes: y ticks step in whole KiB/MiB/GiB/TiB
   *   ref()       returns {label, value} for a dashed reference line (e.g. capacity)
   *   zero        start the y axis at 0 (default true)
   *   area        draw a fading wash under a single series
   *   label       accessible name of the chart
   */
  constructor(root, opt) {
    this.opt = { zero: true, ...opt };
    this.uid = ++chartSeq;
    this.data = null;
    this.hoverT = null;
    this.legend = el('div', { class: 'legend' });
    this.plot = el('div', { class: 'plot' });
    this.tip = el('div', { class: 'tooltip', hidden: '' });
    this.tableBox = el('div', { class: 'chart-table', hidden: '' });
    this.plot.append(this.tip);
    root.append(this.legend, this.plot, this.tableBox);
    new ResizeObserver(() => this.render()).observe(this.plot);
  }

  setLoading(on) { this.plot.classList.toggle('loading', on); }

  /** data: {from, to, step, series: [{label, color, points: [[t, v], ...]}]} (step: seconds between points) */
  setData(data) {
    this.data = data;
    this.renderLegend();
    this.render();
    if (!this.tableBox.hidden) this.renderTable();
  }

  toggleTable() {
    this.tableBox.hidden = !this.tableBox.hidden;
    if (!this.tableBox.hidden) this.renderTable();
    return !this.tableBox.hidden;
  }

  renderLegend() {
    this.legend.replaceChildren();
    const ser = this.data.series;
    if (ser.length < 2) return; // one series: the card title names it
    for (const sr of ser) {
      this.legend.append(el('span', { class: 'key' },
        el('span', { class: 'linekey', style: `background: var(${sr.color})` }),
        el('span', { text: sr.label })));
    }
  }

  // The table shows 15-minute averages, or the chart's own step when that is
  // coarser (e.g. hourly points on the 30-day range).
  renderTable() {
    const { series } = this.data;
    const step = Math.max(TABLE_STEP, this.data.step || 0);
    const maps = series.map(sr => {
      const acc = new Map();
      for (const [t, v] of sr.points) {
        const b = Math.floor(t / step) * step;
        const a = acc.get(b) ?? [0, 0];
        acc.set(b, [a[0] + v, a[1] + 1]);
      }
      return new Map([...acc].map(([b, [sum, n]]) => [b, sum / n]));
    });
    const times = [...new Set(maps.flatMap(m => [...m.keys()]))].sort((a, b) => b - a);
    const head = el('tr', {}, el('th', { text: 'Time' }), ...series.map(sr => el('th', { class: 'num', text: sr.label })));
    const rows = times.map(t => el('tr', {},
      el('td', { text: fmtFull.format(new Date(t * 1000)) }),
      ...maps.map(m => el('td', { class: 'num', text: m.has(t) ? this.opt.format(m.get(t)) : '–' }))));
    const ref = this.opt.ref?.();
    const res = step % 3600 === 0 ? (step === 3600 ? 'Hourly averages' : `${step / 3600}-hour averages`) : `${Math.round(step / 60)}-minute averages`;
    const caption = el('caption', { class: 'muted small', text: ref ? `${res}. ${ref.label}: ${this.opt.format(ref.value)}` : res });
    this.tableBox.replaceChildren(el('table', {}, caption, el('thead', {}, head), el('tbody', {}, ...rows)));
  }

  render() {
    if (!this.data) return;
    const width = this.plot.clientWidth;
    if (width < 50) return;
    const { from, to, series } = this.data;
    const W = width - M.left - M.right;
    const H = HEIGHT - M.top - M.bottom;

    const all = series.flatMap(sr => sr.points.map(p => p[1]));
    const ref = this.opt.ref?.();
    let lo = this.opt.zero ? 0 : Math.min(...all);
    let hi = typeof this.opt.yMax === 'function' ? this.opt.yMax() : this.opt.yMax;
    if (hi == null) hi = Math.max(all.length ? Math.max(...all) : 1, ref?.value ?? 0);
    if (!this.opt.zero && all.length) { lo = Math.floor(lo - 2); hi = Math.ceil(hi + 2); }
    if (!(hi > lo)) hi = lo + 1;
    let yStep;
    if (this.opt.base) {
      const unit = this.opt.base ** Math.max(0, Math.floor(Math.log(hi - lo) / Math.log(this.opt.base)));
      yStep = niceStep((hi - lo) / unit, 5) * unit;
    } else {
      yStep = niceStep(hi - lo, 4);
    }
    if (this.opt.yMax == null) hi = Math.ceil(hi / yStep) * yStep;
    if (!this.opt.zero) lo = Math.floor(lo / yStep) * yStep;

    const x = t => M.left + ((t - from) / (to - from)) * W;
    const y = v => M.top + H - ((v - lo) / (hi - lo)) * H;
    this.scale = { x, y, from, to, W };

    const svg = s('svg', { viewBox: `0 0 ${width} ${HEIGHT}`, height: HEIGHT, role: 'img', tabindex: '0', 'aria-label': this.opt.label || '' });

    // Grid and y labels.
    for (let v = lo; v <= hi + yStep / 1000; v += yStep) {
      const yy = Math.round(y(v)) + 0.5;
      svg.append(s('line', { class: v === lo ? 'baseline' : 'grid', x1: M.left, x2: M.left + W, y1: yy, y2: yy }));
      const t = s('text', { x: M.left - 8, y: yy + 4, 'text-anchor': 'end' });
      t.textContent = (this.opt.axisFormat ?? this.opt.format)(v);
      svg.append(t);
    }
    // X labels.
    const { ticks, step } = timeTicks(from, to, W);
    for (const t of ticks) {
      const tx = s('text', { x: x(t), y: HEIGHT - 6, 'text-anchor': 'middle' });
      tx.textContent = tickLabel(t, step);
      svg.append(tx);
    }

    // Reference line: dashed, secondary ink, named with its number.
    if (ref && ref.value > lo && ref.value <= hi) {
      const ry = y(ref.value);
      svg.append(s('line', { class: 'ref', x1: M.left, x2: M.left + W, y1: ry, y2: ry }));
      const rt = s('text', { class: 'ref-label', x: M.left + W, y: ry - 5, 'text-anchor': 'end' });
      rt.textContent = `${ref.label} ${this.opt.format(ref.value)}`;
      svg.append(rt);
    }

    if (!all.length) {
      const e = s('text', { class: 'empty', x: M.left + W / 2, y: M.top + H / 2, 'text-anchor': 'middle' });
      e.textContent = 'No data for this range yet';
      svg.append(e);
    }

    // Lines, broken at gaps longer than 2.5x the usual spacing.
    const fadeId = `chart-fade-${this.uid}`;
    if (this.opt.area && series.length === 1) {
      const grad = s('linearGradient', { id: fadeId, x1: '0', y1: '0', x2: '0', y2: '1' });
      grad.append(s('stop', { offset: '0', class: 'fade-top', style: `stop-color: var(${series[0].color})` }),
        s('stop', { offset: '1', class: 'fade-bottom', style: `stop-color: var(${series[0].color})` }));
      const defs = s('defs');
      defs.append(grad);
      svg.append(defs);
    }
    for (const sr of series) {
      const pts = sr.points;
      if (!pts.length) continue;
      const dts = pts.slice(1).map((p, i) => p[0] - pts[i][0]).sort((a, b) => a - b);
      const gap = 2.5 * (dts.length ? dts[Math.floor(dts.length / 2)] : Infinity);
      let d = '';
      const runs = [];
      let run = [];
      pts.forEach((p, i) => {
        if (i > 0 && p[0] - pts[i - 1][0] > gap) { runs.push(run); run = []; }
        run.push(p);
      });
      runs.push(run);
      for (const r of runs) {
        d += r.map((p, i) => `${i ? 'L' : 'M'}${x(p[0]).toFixed(1)},${y(p[1]).toFixed(1)}`).join('');
        if (r.length === 1) d += `h0.1`; // single point still shows as a dot
        if (this.opt.area && series.length === 1 && r.length > 1) {
          const a = `M${x(r[0][0]).toFixed(1)},${y(lo)}` + r.map(p => `L${x(p[0]).toFixed(1)},${y(p[1]).toFixed(1)}`).join('') + `L${x(r[r.length - 1][0]).toFixed(1)},${y(lo)}Z`;
          svg.append(s('path', { class: 'area', d: a, fill: `url(#${fadeId})` }));
        }
      }
      svg.append(s('path', { class: 'line', d, style: `--c: var(${sr.color})` }));
      const last = pts[pts.length - 1];
      if (to - last[0] <= 3 * (this.data.step || 60)) { // only when the line reaches "now"
        const g = s('g', { style: `--c: var(${sr.color})`, 'aria-hidden': 'true' });
        g.append(s('circle', { class: 'halo', cx: x(last[0]), cy: y(last[1]), r: 7 }), s('circle', { class: 'end', cx: x(last[0]), cy: y(last[1]), r: 3.5 }));
        svg.append(g);
      }
    }

    // Hover layer.
    this.cross = s('g', { visibility: 'hidden' });
    svg.append(this.cross);
    const hit = s('rect', { x: M.left, y: M.top, width: W, height: H, fill: 'transparent' });
    svg.append(hit);
    hit.addEventListener('pointermove', e => {
      const r = svg.getBoundingClientRect();
      this.hover(from + ((e.clientX - r.left - M.left) / W) * (to - from));
    });
    hit.addEventListener('pointerleave', () => this.hover(null));
    svg.addEventListener('blur', () => this.hover(null));
    svg.addEventListener('focus', () => this.hover(this.hoverT ?? to));
    svg.addEventListener('keydown', e => {
      if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
      e.preventDefault();
      const times = this.times();
      if (!times.length) return;
      let i = times.findIndex(t => t >= (this.hoverT ?? to));
      if (i < 0) i = times.length - 1;
      i = Math.max(0, Math.min(times.length - 1, i + (e.key === 'ArrowLeft' ? -1 : 1)));
      this.hover(times[i]);
    });

    this.plot.querySelector('svg')?.remove();
    this.plot.prepend(svg);
    if (this.hoverT != null) this.hover(this.hoverT);
  }

  times() {
    return [...new Set(this.data.series.flatMap(sr => sr.points.map(p => p[0])))].sort((a, b) => a - b);
  }

  hover(t) {
    this.hoverT = t;
    if (t == null || !this.data) {
      this.cross?.setAttribute('visibility', 'hidden');
      this.tip.hidden = true;
      return;
    }
    const times = this.times();
    if (!times.length) return;
    // Snap to the nearest data time.
    let best = times[0];
    for (const tt of times) if (Math.abs(tt - t) < Math.abs(best - t)) best = tt;
    const { x, y } = this.scale;
    const cx = x(best);

    this.cross.replaceChildren(s('line', { class: 'cross', x1: Math.round(cx) + 0.5, x2: Math.round(cx) + 0.5, y1: M.top, y2: HEIGHT - M.bottom }));
    const rows = [];
    for (const sr of this.data.series) {
      const p = sr.points.find(q => q[0] === best);
      if (p) this.cross.append(s('circle', { class: 'dot', cx, cy: y(p[1]), r: 4, style: `fill: var(${sr.color})` }));
      rows.push(el('div', { class: 'row' },
        el('span', { class: 'linekey', style: `background: var(${sr.color})` }),
        el('strong', { text: p ? this.opt.format(p[1]) : '–' }),
        this.data.series.length > 1 ? el('span', { text: sr.label }) : null));
    }
    const ref = this.opt.ref?.();
    if (ref) {
      rows.push(el('div', { class: 'row' },
        el('span', { class: 'linekey dashed' }), el('strong', { text: this.opt.format(ref.value) }), el('span', { text: ref.label })));
    }
    this.cross.setAttribute('visibility', 'visible');
    this.tip.replaceChildren(el('div', { class: 'time', text: fmtFull.format(new Date(best * 1000)) }), ...rows);
    this.tip.hidden = false;
    const tw = this.tip.offsetWidth;
    const left = cx + 12 + tw > this.plot.clientWidth ? cx - 12 - tw : cx + 12;
    this.tip.style.left = `${Math.max(0, left)}px`;
    this.tip.style.top = `${M.top}px`;
  }
}

export { el, s as svgEl };
