import assert from "node:assert/strict";
import test from "node:test";
import {
  initialStorageValue,
  initializationStorageState,
  storageApplyState,
  storageCanChange,
  storageChangePayload,
  storageChangeSettled,
} from "./environment-storage-state.mjs";

test("missing custom storage keeps settings controls enabled and allows switching, recreating, or resetting", () => {
  const missing = {
    directory: "D:\\Cage\\CageData",
    default_directory: "C:\\Users\\alice\\.claude-cage\\state",
    custom: true,
    has_environment: false,
    missing: true,
    can_change: true,
  };
  assert.equal(storageCanChange(missing), true);

  const emptyInput = storageApplyState({ location: missing, directory: "", busy: false });
  assert.equal(emptyInput.canEdit, true);
  assert.equal(emptyInput.canApply, false);
  assert.equal(emptyInput.canResetDefault, true);

  const newTarget = storageApplyState({ location: missing, directory: "E:\\NewCageData", busy: false });
  assert.equal(newTarget.canEdit, true);
  assert.equal(newTarget.canApply, true);
  assert.equal(newTarget.recreating, false);
  assert.equal(newTarget.applyLabel, "使用此位置");
  assert.deepEqual(storageChangePayload(missing, " E:\\NewCageData "), {
    directory: "E:\\NewCageData",
    previous: "D:\\Cage\\CageData",
    migrate: false,
  });

  // Recreating the deleted path itself must remain enabled when missing=true.
  const recreate = storageApplyState({ location: missing, directory: "D:\\Cage\\CageData", busy: false });
  assert.equal(recreate.canApply, true);
  assert.equal(recreate.recreating, true);
  assert.equal(recreate.applyLabel, "重新创建并使用此位置");

  assert.deepEqual(storageChangePayload(missing, "", { resetDefault: true }), {
    directory: "C:\\Users\\alice\\.claude-cage\\state",
    previous: "D:\\Cage\\CageData",
    migrate: false,
    reset_default: true,
  });

  // Settling a recreate requires missing to have cleared when job ID no longer matches.
  assert.equal(
    storageChangeSettled({ id: "j1", path: "D:\\Cage\\CageData" }, { id: "other" }, missing).ok,
    false,
  );
  assert.equal(
    storageChangeSettled({ id: "j1", path: "D:\\Cage\\CageData" }, { id: "other" }, { ...missing, missing: false }).ok,
    true,
  );
});

test("intact storage and live manual symlinks retain migration and edit guards", () => {
  const withEnv = {
    directory: "/data/cage",
    default_directory: "/home/u/.claude-cage/state",
    custom: true,
    has_environment: true,
    can_change: true,
  };
  const same = storageApplyState({ location: withEnv, directory: "/data/cage", busy: false });
  assert.equal(same.canEdit, true);
  assert.equal(same.canApply, false);
  assert.equal(same.canResetDefault, false);

  const migrate = storageApplyState({ location: withEnv, directory: "/data/cage2", busy: false });
  assert.equal(migrate.canApply, true);
  assert.equal(migrate.applyLabel, "迁移到此位置");
  assert.deepEqual(storageChangePayload(withEnv, "/data/cage2"), {
    directory: "/data/cage2",
    previous: "/data/cage",
    migrate: true,
  });

  const manual = { directory: "/mnt/manual", custom: false, has_environment: false, can_change: false };
  assert.equal(storageCanChange(manual), false);
  assert.equal(storageApplyState({ location: manual, directory: "/mnt/new" }).canEdit, false);
});

test("initialization storage stays unlocked for missing storage and diskless base-building, locked for real disks", () => {
  const missing = {
    directory: "D:\\Cage\\CageData",
    default_directory: "C:\\Users\\alice\\.claude-cage\\state",
    custom: true,
    has_environment: false,
    missing: true,
    can_change: true,
  };
  const initMissing = initialStorageValue(missing);
  assert.equal(initMissing.directory, missing.default_directory);
  const stMissing = initializationStorageState({ value: initMissing, disabled: false });
  assert.equal(stMissing.locked, false);
  assert.equal(stMissing.missing, true);
  assert.equal(stMissing.canUseDefault, false);
  assert.equal(stMissing.canRecreateMissing, false);

  const stTypedDeleted = initializationStorageState({
    value: { location: missing, directory: missing.directory },
    disabled: false,
  });
  assert.equal(stTypedDeleted.locked, false);
  assert.equal(stTypedDeleted.canRecreateMissing, true);
  assert.equal(stTypedDeleted.canUseDefault, true);

  // Diskless base-building returns has_environment=false so onboarding stays unlocked.
  const fresh = {
    directory: "/home/u/.claude-cage/state",
    default_directory: "/home/u/.claude-cage/state",
    custom: false,
    has_environment: false,
    can_change: true,
  };
  const stFresh = initializationStorageState({ value: initialStorageValue(fresh), disabled: false });
  assert.equal(stFresh.locked, false);
  assert.equal(stFresh.missing, false);

  // Real VM disk keeps initialization storage locked.
  const existing = { ...fresh, has_environment: true };
  const stExisting = initializationStorageState({ value: initialStorageValue(existing), disabled: false });
  assert.equal(stExisting.locked, true);
});
