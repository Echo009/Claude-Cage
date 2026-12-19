export const defaultWidths = { name: 202, size: 92, path: 220, host_path: 220, modified: 156 };
export const columnIDs = Object.keys(defaultWidths);
export const minWidth = key => ({ name: 116, size: 72, modified: 112 }[key] || 112);
export const maxWidth = 960;
export const clampWidth = (key, width) => Math.min(maxWidth, Math.max(minWidth(key), Math.round(width)));

export function columnSettings(saved) {
  const valid = Array.isArray(saved?.order) && saved.order.length === columnIDs.length &&
    columnIDs.every(key => saved.order.includes(key));
  const widths = {};
  for (const key of columnIDs) {
    const width = saved?.widths?.[key];
    if (Number.isFinite(width)) widths[key] = clampWidth(key, width);
  }
  return { order: valid ? saved.order : columnIDs, widths,
    sort: columnIDs.includes(saved?.sort) ? saved.sort : "name", desc: saved?.desc === true };
}

export function moveColumn(order, from, to) {
  const next = [...order];
  next.splice(Math.max(0, Math.min(order.length - 1, to)), 0, ...next.splice(from, 1));
  return next;
}

// Work in logical coordinates, so the same thresholds work in RTL.
// Recalculate from the initial rectangles, never from animated positions.
export function dragColumns(order, widths, from, distance) {
  let target = from;
  const direction = Math.sign(distance);
  const shifts = { [order[from]]: distance };
  let moved = 0;
  for (let index = from + direction; direction && order[index]; index += direction) {
    const width = widths[order[index]];
    if (Math.abs(distance) < moved + width / 2) break;
    moved += width;
    shifts[order[index]] = -direction * widths[order[from]];
    target = index;
  }
  return { target, shifts, offset: distance - direction * moved };
}
