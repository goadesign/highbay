// File lists show a shared directory once while keeping each path selectable.

// filePathGroups collects siblings in the order their directories first appear.
export function filePathGroups<T>(files: readonly T[], path: (file: T) => string): Map<string, T[]> {
  const groups = new Map<string, T[]>();
  for (const file of files) {
    const name = path(file);
    const directory = name.slice(0, name.lastIndexOf("/") + 1);
    const siblings = groups.get(directory);
    if (siblings === undefined) groups.set(directory, [file]);
    else siblings.push(file);
  }
  return groups;
}
