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

// displayFilePath keeps significant whitespace and invisible path characters
// distinguishable in a label. Callers keep the original path for file actions.
export function displayFilePath(path: string): string {
  return path.replace(/\\|[\p{Cc}\p{Cf}]|[^\S ]|^ +| +$| {2,}/gu, (text) => {
    switch (text) {
      case "\\": return "\\\\";
      case "\t": return "\\t";
      case "\n": return "\\n";
      case "\r": return "\\r";
    }
    if (text[0] === " ") return "\\x20".repeat(text.length);
    return text.split("").map((unit) => "\\u" + unit.charCodeAt(0).toString(16).padStart(4, "0")).join("");
  });
}
