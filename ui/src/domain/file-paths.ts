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

// moduleFilePath names a saved patch's repository-relative path relative to
// the checked module by removing moduleDirectory exactly once, "." naming the
// repository root. A path outside that folder has no module name.
export function moduleFilePath(repositoryPath: string, moduleDirectory: string): string | undefined {
  if (moduleDirectory === ".") return repositoryPath;
  const folder = moduleDirectory + "/";
  return repositoryPath.startsWith(folder) && repositoryPath.length > folder.length
    ? repositoryPath.slice(folder.length)
    : undefined;
}

// displayFilePath keeps significant whitespace and invisible path characters
// distinguishable in a label. Control and format characters, Unicode
// default-ignorable code points (such as U+034F or a variation selector) and
// whitespace other than a single space read \uXXXX per UTF-16 unit; a visible
// combining mark stays as it is. Spaces at either edge of a path part are escaped,
// so a directory shown alone and its file names read the same as the whole
// path. Escapes never contain "/", so callers may split a label at "/". Callers
// keep the original path for file actions.
export function displayFilePath(path: string): string {
  return path.replace(/\\|[\p{Cc}\p{Cf}\p{Default_Ignorable_Code_Point}]|[^\S ]|(?<=^|\/) +| +(?=\/|$)| {2,}/gu, (text) => {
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
