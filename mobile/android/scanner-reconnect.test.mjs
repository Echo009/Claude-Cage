import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const androidDir = join(here, "src/io/github/leexeo/cage/mobile");
const iosFile = join(here, "../ios/CageMobile/CageMobile.swift");

test("Android ScanActivity decodes preview frames off the UI thread with buffered callbacks", () => {
  const src = readFileSync(join(androidDir, "ScanActivity.java"), "utf8");
  assert.match(src, /volatile\s+int\s+cameraGeneration/);
  assert.match(src, /setPreviewCallbackWithBuffer\(this\)/);
  assert.match(src, /addCallbackBuffer\(/);
  assert.match(src, /decoder\.execute\(/);
  assert.match(src, /decoder\.shutdownNow\(/);
  assert.match(src, /IllegalArgumentException/);
  assert.doesNotMatch(src, /setPreviewCallback\(this\)/);
  const stopBody = src.slice(src.indexOf("private void stop("), src.indexOf("private static void returnBuffer("));
  assert.doesNotMatch(stopBody, /decoding\.set\(false\)/);
  // Preview dimensions are cached in start() rather than calling getParameters() per frame.
  const previewFrame = src.slice(src.indexOf("onPreviewFrame("), src.indexOf("onResume("));
  assert.doesNotMatch(previewFrame, /getParameters\(\)/);
});

test("Android and iOS foreground resume batch device results and reconnect the originally active host", () => {
  const mainActivity = readFileSync(join(androidDir, "MainActivity.java"), "utf8");
  const creds = readFileSync(join(androidDir, "HostCredentials.java"), "utf8");
  const ios = readFileSync(iosFile, "utf8");

  assert.match(creds, /saved\(String relay,\s*String pin\)/);
  assert.match(creds, /relay\s*==\s*null\s*\|\|\s*pin\s*==\s*null/);
  assert.match(mainActivity, /connectSavedHost\(originallyActive\.relay,\s*originallyActive\.pin\)/);
  assert.match(mainActivity, /originallyActive\s*=\s*viewingWorkspace\s*\?\s*activeDevice\s*:\s*null/);

  assert.match(ios, /let originallySelectedID = selectedDeviceID/);
  assert.match(ios, /let wasShowingWorkspace = showingWorkspace/);
  assert.match(ios, /var results:\s*\[\(ConnectedDevice,\s*CMConnection,\s*Bool\)\]/);
  assert.match(ios, /if let host = reconnectHost/);
});
