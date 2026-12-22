// The custom application icon is a shell preference of this computer. The
// desktop profile (/client/app-icon) validates, normalizes and stores it; the
// native shell only applies the returned PNG.

export const appIconPath = "/client/app-icon";
export const appIconAccept = ".png,.ico,.icns,image/png,image/x-icon,image/vnd.microsoft.icon,image/icns";
const fallbackLimit = 8 << 20;

export function normalizeAppIcon(value) {
  const png = typeof value?.png === "string" ? value.png : "";
  return {
    custom: value?.custom === true && png.length > 0,
    png,
    menuBarIcon: value?.menu_bar_icon === true,
    maxBytes: Number.isInteger(value?.max_bytes) && value.max_bytes > 0 ? value.max_bytes : fallbackLimit,
  };
}

// The payload of native("appIcon"). An empty png restores the default icon.
export const nativeAppIcon = (icon) => ({ png: icon.custom ? icon.png : "", menuBarIcon: icon.menuBarIcon });

export const appIconRequest = {
  replace: (image) => ({ action: "replace", image }),
  reset: () => ({ action: "reset" }),
  menuBar: (enabled) => ({ action: "menu_bar", enabled }),
};

// Matches the desktop profile's message, so both are translated once.
export const appIconTooLarge = "图标文件不能超过 8 MB";

// A file over the limit is refused before it is read into memory.
export function appIconFileError(file, maxBytes) {
  if (!file || file.size === 0) return "图标文件已损坏或无法读取";
  return file.size > maxBytes ? appIconTooLarge : "";
}

export function bytesToBase64(bytes) {
  let binary = "";
  for (let i = 0; i < bytes.length; i += 0x8000)
    binary += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  return btoa(binary);
}
