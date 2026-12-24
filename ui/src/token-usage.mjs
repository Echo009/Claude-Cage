const tokenCategories = [
  ["input_tokens", "输入"], ["output_tokens", "输出"],
  ["cache_read_input_tokens", "缓存读取"], ["cache_creation_input_tokens", "缓存写入"],
];
export const tokenMetrics = [["total", "全部 Token"], ...tokenCategories, ["cost", "费用"]];
export const tokenFields = tokenCategories.map(([key]) => key);
export const usageClients = [
  ["terminal", "Claude Code · 终端"], ["desktop_code", "Claude Desktop · Code"],
  ["cowork", "Claude Desktop · Cowork"], ["ide", "IDE 扩展"],
  ["automation", "SDK / 自动化"], ["remote", "远程入口"],
  ["other", "其他已知入口"], ["unknown", "未知入口"],
];
export const usageClient = row => usageClients.some(([key])=>key===row.client) ? row.client : "unknown";
const dayMillis = 86400000;
const isoDate = (millis) => new Date(millis).toISOString().slice(0, 10);
export function localToday() {
  const now = new Date();
  return `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2,"0")}-${String(now.getDate()).padStart(2,"0")}`;
}
export function metricValue(day, metric) {
  if (!day) return null;
  if (metric === "cost") return day.cost ?? null;
  return metric === "total" ? tokenFields.reduce((sum, field) => sum + (day[field] || 0), 0) : day[metric] || 0;
}
export function filterUsage(rows, { model = "all", source = "all", client = "all", year } = {}) {
  return (rows || []).filter(row => (model === "all" || row.model === model)
    && (source === "all" || row.source === source) && (client === "all" || usageClient(row) === client)
    && (!year || row.date.startsWith(year+"-")));
}
export function usageBreakdown(rows, filters, metric) {
  const groups = new Map();
  for (const row of filterUsage(rows,filters)) {
    const key=usageClient(row);
    const item=groups.get(key) || {client:key,value:null,requests:0};
    const value=metricValue(row,metric);
    if (value !== null) item.value=(item.value ?? 0)+value;
    if (metric === "cost") item.unpriced=(item.unpriced || 0)+(row.unpriced || 0);
    item.requests+=row.requests || 0;
    groups.set(key,item);
  }
  return [...groups.values()].sort((a,b)=>b.value-a.value || a.client.localeCompare(b.client));
}
export function addUsage(sum, row) {
  for (const field of [...tokenFields,"requests","unpriced"]) sum[field] = (sum[field] || 0) + (row[field] || 0);
  if (row.cost != null) sum.cost = (sum.cost ?? 0) + row.cost;
  return sum;
}
export function summarizeUsage(rows, filters = {}) {
  const days = new Map();
  for (const row of filterUsage(rows,filters)) {
    const day = days.get(row.date) || { date: row.date };
    days.set(row.date, addUsage(day,row));
  }
  return days;
}
export function yearCalendar(year) {
  const start = Date.UTC(Number(year), 0, 1);
  const end = Date.UTC(Number(year) + 1, 0, 1);
  const padding = (new Date(start).getUTCDay() + 6) % 7;
  return Array.from({ length: (end - start) / dayMillis }, (_,index) => ({
    date: isoDate(start + index * dayMillis), column: Math.floor((index + padding) / 7), row: (index + padding) % 7,
  }));
}
export function usageSeries(calendar, days, metric, mode, today) {
  const buckets = [];
  for (const item of calendar) {
    if (item.date > today) continue;
    const value = metricValue(days.get(item.date), metric);
    if (mode !== "weekly") buckets.push({ date: item.date, value });
    else {
      let bucket = buckets.at(-1);
      if (!bucket || bucket.column !== item.column) {
        bucket = { date: item.date, value: null, column: item.column };
        buckets.push(bucket);
      }
      if (value !== null) bucket.value = (bucket.value || 0) + value;
    }
  }
  if (mode === "cumulative") {
    let sum = 0, recorded = false;
    return buckets.map(bucket => {
      if (bucket.value !== null) { sum += bucket.value; recorded = true; }
      return { ...bucket, value: recorded ? sum : null };
    });
  }
  return buckets;
}
export function compactTokens(value, locale = "zh-CN") {
  return new Intl.NumberFormat(locale, { notation: "compact", maximumFractionDigits: 1 }).format(value);
}
export function heatLevel(value, max) {
  if (value === null) return -1;
  if (value === 0) return 0;
  return Math.min(4, Math.max(1, Math.ceil(value / (max || 1) * 4)));
}
export function heatmapTooltipPosition({ anchor, container, tooltip, viewport, scale = 1, gap = 8, margin = 8 }) {
  const safeScale = scale > 0 ? scale : 1;
  const centerX = (anchor.left - container.left + anchor.width / 2) / safeScale;
  const minLeft = Math.max(0, (margin - container.left) / safeScale);
  const maxContainerLeft = Math.max(0, container.width / safeScale - tooltip.width);
  const maxViewportLeft = (viewport.width - margin - container.left) / safeScale - tooltip.width;
  const maxLeft = Math.max(minLeft, Math.min(maxContainerLeft, maxViewportLeft));
  const left = Math.max(minLeft, Math.min(maxLeft, centerX - tooltip.width / 2));
  const arrowLeft = Math.max(10, Math.min(tooltip.width - 10, centerX - left));
  const spaceAbove = anchor.top - margin;
  const placement = spaceAbove >= (tooltip.height + gap) * safeScale ? "top" : "bottom";
  const top = placement === "top"
    ? (anchor.top - container.top) / safeScale - tooltip.height - gap
    : (anchor.bottom - container.top) / safeScale + gap;
  return { left, top, arrowLeft, placement };
}
