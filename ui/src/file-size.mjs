export function formatFileSize(value, locale) {
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit++; }
  const amount = Number(value.toFixed(unit && value < 100 ? 1 : 0));
  return `${locale ? amount.toLocaleString(locale) : amount} ${units[unit]}`;
}
