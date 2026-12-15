import test from "node:test";
import assert from "node:assert/strict";
import {
  HIDE_LEFTOVER_NOTICE_KEY,
  hideLeftoverNotice,
  isLeftoverNoticeHidden,
} from "./leftoverNotice.js";

function createMemoryStorage() {
  const map = new Map();
  return {
    getItem: (key) => (map.has(key) ? map.get(key) : null),
    setItem: (key, value) => map.set(key, String(value)),
  };
}

test("leftover notice is visible by default", () => {
  const storage = createMemoryStorage();
  assert.equal(isLeftoverNoticeHidden(storage), false);
});

test("hideLeftoverNotice persists hidden state", () => {
  const storage = createMemoryStorage();
  hideLeftoverNotice(storage);
  assert.equal(storage.getItem(HIDE_LEFTOVER_NOTICE_KEY), "1");
  assert.equal(isLeftoverNoticeHidden(storage), true);
});

test("storage errors do not throw", () => {
  const broken = {
    getItem() {
      throw new Error("denied");
    },
    setItem() {
      throw new Error("denied");
    },
  };
  assert.equal(isLeftoverNoticeHidden(broken), false);
  assert.doesNotThrow(() => hideLeftoverNotice(broken));
  assert.equal(isLeftoverNoticeHidden(null), false);
  assert.doesNotThrow(() => hideLeftoverNotice(null));
});
