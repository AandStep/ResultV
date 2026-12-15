export const HIDE_LEFTOVER_NOTICE_KEY = "resultv_hide_leftover_notice";

function resolveStorage(storage) {
  if (storage !== undefined) return storage;
  try {
    return typeof localStorage !== "undefined" ? localStorage : null;
  } catch {
    return null;
  }
}

export function isLeftoverNoticeHidden(storage) {
  try {
    return resolveStorage(storage)?.getItem(HIDE_LEFTOVER_NOTICE_KEY) === "1";
  } catch {
    return false;
  }
}

export function hideLeftoverNotice(storage) {
  try {
    resolveStorage(storage)?.setItem(HIDE_LEFTOVER_NOTICE_KEY, "1");
  } catch {
    // Без хранилища скрытие действует только до закрытия окна.
  }
}
