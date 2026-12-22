import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  appIconFileError,
  appIconRequest,
  appIconTooLarge,
  bytesToBase64,
  nativeAppIcon,
  normalizeAppIcon,
} from "./app-icon.mjs";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

test("the shell receives the saved icon, or an empty png to restore the default", () => {
  const saved = normalizeAppIcon({ custom: true, png: "iVBORw0K", menu_bar_icon: true, max_bytes: 1024 });
  assert.deepEqual(nativeAppIcon(saved), { png: "iVBORw0K", menuBarIcon: true });
  assert.deepEqual(nativeAppIcon(normalizeAppIcon({ custom: false, menu_bar_icon: false })), { png: "", menuBarIcon: false });
  // A response without an image never claims a custom icon.
  assert.equal(normalizeAppIcon({ custom: true }).custom, false);
  // The menu bar item stays off unless it was turned on.
  assert.equal(normalizeAppIcon(undefined).menuBarIcon, false);
});

test("the picker refuses an oversized file before reading it and matches the desktop profile limit", () => {
  const source = read("../../internal/desktopclient/app_icon.go");
  const limit = normalizeAppIcon({}).maxBytes;
  assert.match(source, /AppIconSourceLimit = 8 << 20/);
  assert.equal(limit, 8 << 20);
  assert.ok(source.includes(`errors.New("${appIconTooLarge}")`), "UI and desktop profile must share the size message");
  assert.equal(appIconFileError({ size: limit + 1 }, limit), appIconTooLarge);
  assert.equal(appIconFileError({ size: limit }, limit), "");
  assert.notEqual(appIconFileError({ size: 0 }, limit), "");
});

test("requests match the desktop profile's actions and Base64 survives large buffers", () => {
  const source = read("../../internal/desktopclient/app_icon.go");
  for (const body of [appIconRequest.replace("x"), appIconRequest.reset(), appIconRequest.menuBar(true)])
    assert.ok(source.includes(`case "${body.action}":`), `unknown action ${body.action}`);
  const bytes = new Uint8Array(70000).map((_, i) => i % 251);
  assert.equal(bytesToBase64(bytes), Buffer.from(bytes).toString("base64"));
});

test("the settings section exists only where a native shell can apply it", () => {
  const settings = read("./appearance-settings.jsx");
  assert.match(settings, /\{nativeAvailable\(\) && <AppIconSettings \/>\}/);
  // The menu bar switch is a macOS feature.
  assert.match(settings, /\{isMac && \(\s*<SettingRow\s+label=\{tr\("在菜单栏显示 Cage 图标"\)\}/);
});
