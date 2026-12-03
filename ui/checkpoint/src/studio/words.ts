// words.ts holds the wording rules the Studio's components share.

// plural words a count with its noun.
export function plural(n: number, singular: string, pluralNoun: string): string {
  return n + " " + (n === 1 ? singular : pluralNoun);
}
