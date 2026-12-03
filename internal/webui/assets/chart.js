// The panel's charts, drawn as inline SVG by hand, as Keera Gateway's: a
// charting library would be the largest dependency in a binary with almost
// none.

import { h, svg, compact, num, empty, plural } from "./ui.js";

const PAD = { top: 12, right: 8, bottom: 22, left: 42 };

// The width before the chart can be measured, close to a real card so the
// first paint does not shift.
const GUESS_W = 900;
const MIN_W = 280;
const HEIGHT = 190;

/**
 * areaChart draws tasks over time with failures as a baseline bar.
 * points: [{ at, tasks, failed }]. Given key, it draws that number of each
 * point instead, which value formats in the tip and axis on the axis; title
 * names the chart and none says it is empty.
 */
export function areaChart(
  points,
  {
    bucket = "day",
    key = "tasks",
    value = (n) => `${num(n)} ${plural(n, "task")}`,
    axis = compact,
    title = "Tasks over time",
    none = "No tasks in this period",
  } = {},
) {
  if (!points || points.every((p) => !p[key])) {
    return noData(none);
  }
  // A single point has no line, so it becomes a flat pair.
  const data = points.length === 1 ? [points[0], { ...points[0] }] : points;
  return responsive((w, tip) => paintArea(data, w, HEIGHT, { bucket, tip, key, value, axis, title }));
}

/**
 * lineChart draws one line per series over the same times, with a legend.
 * lines: [{ label, color, counts, dashed }], counts holding one number per
 * time in at. value formats a count in the tip, axis on the axis, title
 * names the chart and none says it is empty.
 */
export function lineChart(
  at,
  lines,
  { bucket = "day", value = num, axis = compact, title = "Tasks over time", none = "No tasks in this period" } = {},
) {
  if (!at || at.length === 0 || !lines || lines.length === 0) {
    return noData(none);
  }
  const times = at.length === 1 ? [at[0], at[0]] : at;
  const series = at.length === 1 ? lines.map((l) => ({ ...l, counts: [l.counts[0], l.counts[0]] })) : lines;
  const holder = responsive((w, tip) => paintLines(times, series, w, HEIGHT, { bucket, tip, value, axis, title }));
  holder.append(
    h(
      "div",
      { class: "chart-legend" },
      lines.map((l) => h("span", { class: "chart-key" }, swatch(l), l.label)),
    ),
  );
  return holder;
}

function noData(text) {
  return h("div", { class: "chart-holder" }, empty(text));
}

function swatch(l) {
  return h("span", { class: "chart-swatch" + (l.dashed ? " dashed" : ""), style: { background: l.color } });
}

// responsive draws in real pixels, as a stretched grid would stretch the
// labels too. A detached element has no width, so it is drawn at a guess and
// redrawn once its width is known.
function responsive(paint) {
  const holder = h("div", { class: "chart-holder" });
  const tip = h("div", { class: "chart-tip", style: { display: "none" } });
  let drawnAt = 0;
  function draw(width) {
    const w = Math.max(MIN_W, Math.round(width));
    if (w === drawnAt) return;
    drawnAt = w;
    const plot = paint(w, tip);
    const old = holder.querySelector("svg.chart");
    if (old) {
      // The shape the pointer was over is gone.
      tip.style.display = "none";
      old.replaceWith(plot);
    } else {
      holder.prepend(plot);
    }
  }

  draw(GUESS_W);
  holder.append(tip);
  // The height does not follow the width, so a redraw cannot cause another
  // resize.
  new ResizeObserver((entries) => {
    draw(entries[entries.length - 1].contentRect.width);
  }).observe(holder);
  return holder;
}

// frame is what every chart shares: scales, grid, time labels, and a hover
// target per time that fills the tip through describe.
function frame(times, maxY, W, H, { bucket, tip, describe, axis = compact }) {
  const n = times.length;
  const innerW = W - PAD.left - PAD.right;
  const innerH = H - PAD.top - PAD.bottom;
  const niceMax = niceCeil(Math.max(1, maxY));
  const x = (i) => PAD.left + (n === 1 ? innerW / 2 : (i / (n - 1)) * innerW);
  const y = (v) => PAD.top + innerH - (v / niceMax) * innerH;
  const path = (values) =>
    values.map((v, i) => `${i === 0 ? "M" : "L"}${x(i).toFixed(1)},${y(v).toFixed(1)}`).join(" ");

  // Counts are whole, so a scale up to 1 has no half line.
  const ticks = [...new Set([0, 0.5, 1].map((f) => Math.round(niceMax * f)))];
  const grid = ticks.map((t) => [
    svg("line", {
      class: "grid-line",
      x1: PAD.left,
      x2: W - PAD.right,
      y1: y(t).toFixed(1),
      y2: y(t).toFixed(1),
    }),
    svg("text", { class: "axis-text", x: PAD.left - 7, y: (y(t) + 3.5).toFixed(1), "text-anchor": "end" }, axis(t)),
  ]);

  const cursor = svg("line", {
    class: "cursor-line",
    x1: 0,
    x2: 0,
    y1: PAD.top,
    y2: PAD.top + innerH,
    opacity: 0,
  });

  const hits = times.map((at, i) => {
    const w = innerW / n;
    return svg("rect", {
      class: "hit",
      x: (PAD.left + i * w).toFixed(1),
      y: PAD.top,
      width: w.toFixed(1),
      height: innerH,
      onMouseenter: () => {
        cursor.setAttribute("x1", x(i).toFixed(1));
        cursor.setAttribute("x2", x(i).toFixed(1));
        cursor.setAttribute("opacity", 1);
        tip.style.display = "";
        tip.replaceChildren(h("div", { class: "t" }, bucketLabel(at, bucket, true)), ...describe(i));
        placeTip(tip, x(i), x(i), 12, W);
        tip.style.top = "6px";
      },
      onMouseleave: () => {
        cursor.setAttribute("opacity", 0);
        tip.style.display = "none";
      },
    });
  });

  // Label as many positions as fit: a date needs about 70 pixels. The last
  // bucket is always named, and a label that would overlap it is dropped.
  const last = n - 1;
  const step = Math.max(1, Math.ceil(n / Math.max(2, Math.floor(innerW / 70))));
  const labelled = new Set([last]);
  for (let i = 0; i < last; i += step) {
    if (x(last) - x(i) >= 60) labelled.add(i);
  }
  const labels = times.map((at, i) =>
    labelled.has(i)
      ? svg(
          "text",
          {
            class: "axis-text",
            x: x(i).toFixed(1),
            y: H - 6,
            "text-anchor": i === 0 ? "start" : i === last ? "end" : "middle",
          },
          bucketLabel(at, bucket, false),
        )
      : null,
  );

  const chart = (label, ...marks) =>
    svg(
      "svg",
      { class: "chart", viewBox: `0 0 ${W} ${H}`, width: W, height: H, role: "img", "aria-label": label },
      grid,
      ...marks,
      cursor,
      labels,
      hits,
    );
  return { x, path, innerW, innerH, chart };
}

/**
 * placeTip shows a tip right of what spans from..to, or left of it where it
 * would not fit in width. It is measured once filled, as its width follows
 * the labels.
 */
function placeTip(tip, from, to, gap, width) {
  tip.style.display = "";
  const tw = tip.offsetWidth;
  let left = to + gap;
  if (left + tw > width) left = Math.max(0, from - gap - tw);
  tip.style.left = `${left.toFixed(1)}px`;
}

function paintArea(data, W, H, { bucket, tip, key, value, axis, title }) {
  const f = frame(
    data.map((p) => p.at),
    Math.max(...data.map((p) => p[key])),
    W,
    H,
    {
      bucket,
      tip,
      axis,
      describe: (i) => {
        const p = data[i];
        return [
          h("div", { class: "muted" }, value(p[key])),
          p.failed ? h("div", { class: "muted" }, `${num(p.failed)} failed`) : null,
        ];
      },
    },
  );
  const { x, innerW, innerH } = f;
  const n = data.length;
  const line = f.path(data.map((p) => p[key]));
  const base = (PAD.top + innerH).toFixed(1);
  const area = `${line} L${x(n - 1).toFixed(1)},${base} L${x(0).toFixed(1)},${base} Z`;

  // Failures are short bars along the baseline: they are rare enough to
  // vanish on the tasks' scale, and matter more.
  const maxErr = Math.max(1, ...data.map((p) => p.failed));
  const barW = Math.max(1.5, Math.min(9, innerW / n - 1.5));
  const errBars = data.map((p, i) => {
    if (!(p.failed > 0)) return null;
    const bh = (p.failed / maxErr) * (innerH * 0.28);
    return svg("rect", {
      class: "err-bar",
      x: (x(i) - barW / 2).toFixed(1),
      y: (PAD.top + innerH - bh).toFixed(1),
      width: barW.toFixed(1),
      height: bh.toFixed(1),
      rx: 1,
    });
  });

  return f.chart(title, svg("path", { class: "area", d: area }), svg("path", { class: "line", d: line }), errBars);
}

function paintLines(times, lines, W, H, { bucket, tip, value, axis, title }) {
  const f = frame(times, Math.max(...lines.flatMap((l) => l.counts)), W, H, {
    bucket,
    tip,
    axis,
    describe: (i) =>
      lines.map((l) =>
        h(
          "div",
          { class: "chart-tip-row" },
          swatch(l),
          h("span", { class: "muted" }, l.label),
          h("span", { class: "v" }, value(l.counts[i])),
        ),
      ),
  });
  // Reversed so the named lines sit on top of the rest.
  const paths = lines
    .map((l) => {
      const path = svg("path", { class: "series" + (l.dashed ? " dashed" : ""), d: f.path(l.counts) });
      // Through the style object: the panel's CSP refuses a style attribute.
      path.style.stroke = l.color;
      return path;
    })
    .reverse();
  return f.chart(title, paths);
}

/** axisMoney labels the axis in francs without the currency, which the
 *  card's title names. The axis is narrow, so it keeps two digits at most. */
export function axisMoney(micros) {
  const v = micros / 1e6;
  if (v === 0) return "0";
  if (v < 10) return String(Number(v.toPrecision(2)));
  return compact(Math.round(v));
}

let dayZone;

/** setDayZone names the time zone the server counts days in, so a day's
 *  label is that day wherever the reader is. */
export function setDayZone(zone) {
  dayZone = zone || undefined;
}

function bucketLabel(iso, bucket, long) {
  const d = new Date(iso);
  if (bucket === "hour") {
    return long
      ? d.toLocaleString(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })
      : d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
  }
  try {
    return d.toLocaleDateString(undefined, { month: "short", day: "numeric", timeZone: dayZone });
  } catch {
    // A zone this browser does not know: its own.
    return d.toLocaleDateString(undefined, { month: "short", day: "numeric" });
  }
}

/** niceCeil rounds a scale's top up to 1, 1.5, 2, 3 or 5 times a power of ten. */
function niceCeil(v) {
  const mag = Math.pow(10, Math.floor(Math.log10(v)));
  for (const m of [1, 1.5, 2, 3, 5, 10]) {
    if (v <= m * mag) return m * mag;
  }
  return 10 * mag;
}
