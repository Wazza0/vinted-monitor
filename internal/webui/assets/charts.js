// Small inline-SVG charts. Marks take colour from CSS classes; text always uses text tokens.
import { $, h, money, plural, svg } from "./ui.js";

const observers = new WeakMap();

/** Redraw on resize, and defer drawing while the container is hidden. */
function responsive(box, draw) {
  observers.get(box)?.disconnect();
  let last = 0;
  const observer = new ResizeObserver(() => {
    const width = Math.floor(box.clientWidth);
    if (width > 0 && width !== last) {
      last = width;
      box.replaceChildren(draw(width));
    }
  });
  observers.set(box, observer);
  observer.observe(box);
}

function tooltip(target, lines) {
  const show = () => {
    const tip = $("tooltip");
    tip.replaceChildren(...lines.map((line, i) => h("div", { class: i ? "" : "tip-title" }, line)));
    if (!tip.matches(":popover-open")) tip.showPopover();
    const box = target.getBoundingClientRect();
    const left = box.left + box.width / 2 - tip.offsetWidth / 2;
    tip.style.left = `${Math.max(8, Math.min(left, window.innerWidth - tip.offsetWidth - 8))}px`;
    tip.style.top = `${Math.max(8, box.top - tip.offsetHeight - 8)}px`;
  };
  const hide = () => {
    if ($("tooltip").matches(":popover-open")) $("tooltip").hidePopover();
  };
  target.addEventListener("pointerenter", show);
  target.addEventListener("pointerleave", hide);
  target.addEventListener("focus", show);
  target.addEventListener("blur", hide);
}

/** Bar path with a rounded data end and a square baseline. */
function barPath(x, base, width, height, down = false) {
  const r = Math.min(4, width / 2, height);
  const s = down ? 1 : -1;
  const tip = base + s * height;
  return `M${x} ${base}V${tip - s * r}Q${x} ${tip} ${x + r} ${tip}H${x + width - r}Q${x + width} ${tip} ${x + width} ${tip - s * r}V${base}Z`;
}

function niceStep(range, maxTicks) {
  const raw = range / maxTicks || 1;
  const pow = 10 ** Math.floor(Math.log10(raw));
  return pow * ([1, 2, 5, 10].find((m) => m * pow >= raw) || 10);
}

const quantile = (sorted, q) => {
  const pos = (sorted.length - 1) * q;
  const lo = Math.floor(pos);
  return sorted[lo] + (sorted[Math.min(lo + 1, sorted.length - 1)] - sorted[lo]) * (pos - lo);
};

export function summarize(prices) {
  const sorted = prices.filter((p) => p > 0).sort((a, b) => a - b);
  if (!sorted.length) return null;
  return { sorted, count: sorted.length, low: sorted[0], p25: quantile(sorted, 0.25), median: quantile(sorted, 0.5), p75: quantile(sorted, 0.75) };
}

/** Distribution of asking prices with the median and, optionally, one listing marked. */
export function priceHistogram(box, stats, { currency, marker } = {}) {
  const { sorted, p25, p75, median } = stats;
  // A few absurd asking prices would flatten everything else, so the last bin collects them.
  const cap = Math.min(sorted.at(-1), p75 + 2.5 * Math.max(p75 - p25, p75 * 0.1));
  responsive(box, (width) => {
    const height = 132;
    const top = 20;
    const base = height - 20;
    const step = niceStep(cap - Math.min(sorted[0], marker || Infinity), width < 420 ? 9 : 14);
    const from = Math.floor(Math.min(sorted[0], marker || Infinity) / step) * step;
    const count = Math.max(1, Math.floor((cap - from) / step) + 1);
    const bins = Array(count).fill(0);
    for (const p of sorted) bins[Math.min(count - 1, Math.floor((p - from) / step))]++;
    const peak = Math.max(...bins);
    const slot = width / count;
    const barWidth = Math.min(slot - 2, 48);
    const x = (price) => Math.max(0, Math.min(width, ((price - from) / step) * slot));
    const fmt = (v) => money(v, currency, { whole: step >= 1 && Number.isInteger(step) });

    const root = svg("svg", { class: "chart", width, height, viewBox: `0 0 ${width} ${height}`, role: "img",
      "aria-label": `${plural(sorted.length, "asking price")}, median ${money(median, currency)}` });
    root.append(svg("line", { class: "baseline", x1: 0, x2: width, y1: base + 0.5, y2: base + 0.5 }));
    const every = Math.ceil(count / Math.max(2, Math.floor(width / 64)));
    bins.forEach((n, i) => {
      const barHeight = n ? Math.max(3, (n / peak) * (base - top)) : 0;
      if (n) root.append(svg("path", { class: "bar", d: barPath(i * slot + (slot - barWidth) / 2, base, barWidth, barHeight) }));
      if (i % every === 0) root.append(svg("text", { class: "tick", x: i * slot + 1, y: height - 5 }, fmt(from + i * step)));
      const hit = svg("rect", { class: "hit", x: i * slot, y: 0, width: slot, height: base });
      const overflow = i === count - 1 && sorted.at(-1) > from + count * step;
      tooltip(hit, [plural(n, "listing"), overflow ? `${fmt(from + i * step)} and up` : `${fmt(from + i * step)} – ${fmt(from + (i + 1) * step)}`]);
      root.append(hit);
    });
    const mark = (price, cls, label, y) => {
      const at = x(price);
      const anchor = at < 60 ? "start" : at > width - 60 ? "end" : "middle";
      root.append(
        svg("line", { class: `marker ${cls}`, x1: at, x2: at, y1: y + 4, y2: base }),
        svg("text", { class: `marker-label ${cls}`, x: at, y, "text-anchor": anchor }, label),
      );
    };
    const close = marker && Math.abs(x(marker) - x(median)) < 110;
    if (!close) mark(median, "median", "Median", 11);
    if (marker) mark(marker, "this", "This one", 11);
    return root;
  });
}

/** Grouped revenue/profit bars on one currency axis; profit may go below zero. */
export function profitChart(box, points, currency) {
  responsive(box, (width) => {
    const height = 220;
    const pad = { left: 52, right: 4, top: 12, bottom: 24 };
    const values = points.flatMap((p) => [p.revenue, p.profit]);
    const max = Math.max(...values, 1);
    const min = Math.min(...values, 0);
    const step = niceStep(max - min, 4);
    const hi = Math.ceil(max / step) * step;
    const lo = Math.floor(min / step) * step;
    const y = (v) => pad.top + ((hi - v) / (hi - lo)) * (height - pad.top - pad.bottom);
    const slot = (width - pad.left - pad.right) / points.length;
    const barWidth = Math.max(2, Math.min(24, (slot - 6) / 2));

    const root = svg("svg", { class: "chart", width, height, viewBox: `0 0 ${width} ${height}`, role: "group", "aria-label": "Revenue and profit over time" });
    for (let v = lo; v <= hi + step / 2; v += step) {
      root.append(
        svg("line", { class: Math.abs(v) < step / 2 ? "baseline" : "grid", x1: pad.left, x2: width - pad.right, y1: Math.round(y(v)) + 0.5, y2: Math.round(y(v)) + 0.5 }),
        svg("text", { class: "tick", x: pad.left - 8, y: y(v) + 4, "text-anchor": "end" }, money(v, currency, { whole: true })),
      );
    }
    const every = Math.ceil(points.length / Math.max(2, Math.floor((width - pad.left) / 70)));
    points.forEach((p, i) => {
      const left = pad.left + i * slot;
      const start = left + (slot - barWidth * 2 - 2) / 2;
      const column = svg("g", { class: "column", tabindex: "0", role: "img", "aria-label": `${p.full}: revenue ${money(p.revenue, currency)}, profit ${money(p.profit, currency)}` });
      column.append(svg("rect", { class: "hit", x: left, y: pad.top, width: slot, height: height - pad.top - pad.bottom }));
      [["revenue", start], ["profit", start + barWidth + 2]].forEach(([key, x]) => {
        const size = Math.abs(y(p[key]) - y(0));
        if (size >= 0.5) column.append(svg("path", { class: `bar bar-${key}`, d: barPath(x, y(0), barWidth, size, p[key] < 0) }));
      });
      tooltip(column, [p.full, `Revenue ${money(p.revenue, currency)}`, `Profit ${money(p.profit, currency)}`, plural(p.sales, "sale")]);
      root.append(column);
      if (i % every === 0) root.append(svg("text", { class: "tick", x: left + slot / 2, y: height - 6, "text-anchor": "middle" }, p.label));
    });
    return root;
  });
}

export function sparkline(values, width = 64, height = 20) {
  const root = svg("svg", { class: "sparkline", width, height, viewBox: `0 0 ${width} ${height}`, "aria-hidden": "true" });
  if (values.length < 2) return root;
  const max = Math.max(...values);
  const min = Math.min(...values);
  const pts = values.map((v, i) => [(i / (values.length - 1)) * (width - 4) + 1, height - 3 - ((v - min) / (max - min || 1)) * (height - 6)]);
  root.append(svg("polyline", { points: pts.map((p) => p.map((n) => n.toFixed(1)).join(",")).join(" ") }));
  root.append(svg("circle", { cx: pts.at(-1)[0], cy: pts.at(-1)[1], r: 2 }));
  return root;
}
