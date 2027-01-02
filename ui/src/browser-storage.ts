// Keep preferences and drafts usable in the current tab when local storage
// is blocked. Callers own each key and the format of its saved value.

/** storedValue reads a saved string or returns null when it cannot be read. */
export function storedValue(key: string): string | null {
  try {
    return window.localStorage.getItem(key);
  } catch {
    return null;
  }
}

/** storedKeys lists keys under the caller's storage prefix, when available. */
export function storedKeys(prefix: string): string[] {
  try {
    const storage = window.localStorage;
    const keys: string[] = [];
    for (let index = 0; index < storage.length; index++) {
      const key = storage.key(index);
      if (key?.startsWith(prefix)) keys.push(key);
    }
    return keys;
  } catch {
    return [];
  }
}

/** saveStoredValue reports whether it wrote the string or removed the key. */
export function saveStoredValue(key: string, value: string | null): boolean {
  try {
    if (value === null) window.localStorage.removeItem(key);
    else window.localStorage.setItem(key, value);
    return true;
  } catch {
    // The tab can continue using its current value if persistence fails.
    return false;
  }
}

// draftKey keeps browser drafts separate even when a new project reuses the
// same address. Every owner captures the authenticated scope when it opens.
export function draftKey(scope: string, name: string): string {
  return `highbay.${scope}.${name}`;
}

// StoredValueRestore is the result of putting back a value the person removed.
// "newer" means that another value took its place and stays.
export type StoredValueRestore = "restored" | "newer" | "blocked";

// restoreStoredValue undoes the removal of one saved string. It never replaces
// what another tab, or this one, has saved under the key since then.
export function restoreStoredValue(key: string, value: string): StoredValueRestore {
  try {
    const storage = window.localStorage;
    const current = storage.getItem(key);
    if (current !== null) return current === value ? "restored" : "newer";
    storage.setItem(key, value);
    return "restored";
  } catch {
    return "blocked";
  }
}
