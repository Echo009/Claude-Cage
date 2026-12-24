import { rm } from "node:fs/promises";

// A just-exited process can briefly keep the directory busy on Windows.
// Wait for the lock to clear and still surface a persistent cleanup failure.
export function removeTestDirectory(folder) {
  return rm(folder, { recursive: true, force: true, maxRetries: 5, retryDelay: 200 });
}
