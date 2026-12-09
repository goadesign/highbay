// Go's source positions count UTF-8 bytes. The browser renders the same text
// from UTF-16 strings, so each token records its physical byte column.
export interface SourceToken {
  text: string;
  column: number;
  kind?: "comment" | "string" | "number" | "keyword" | "identifier";
}

const keywords = new Set([
  "break", "case", "chan", "const", "continue", "default", "defer", "else", "fallthrough",
  "for", "func", "go", "goto", "if", "import", "interface", "map", "package", "range",
  "return", "select", "struct", "switch", "type", "var",
]);

// tokenizeSource preserves whitespace and handles comments and strings that
// cross line boundaries. Only identifiers can use the server's definition links.
export function tokenizeSource(source: string): SourceToken[][] {
  const lex = /(?<comment>\/\/[^\n]*|\/\*[\s\S]*?(?:\*\/|$))|(?<string>`[^`]*(?:`|$)|"(?:\\[^\n]|[^"\\\n])*"?|'(?:\\[^\n]|[^'\\\n])*'?)|(?<identifier>[\p{L}_][\p{L}\p{Nd}_]*)|(?<number>(?:0[xX][\da-fA-F_]+(?:\.[\da-fA-F_]*)?(?:[pP][+-]?[\d_]+)?|0[bBoO][\d_]+|(?:\d[\d_]*(?:\.[\d_]*)?|\.\d[\d_]*)(?:[eE][+-]?[\d_]+)?)i?)/gu;
  const encoder = new TextEncoder();
  const rows: SourceToken[][] = [[]];
  let row = rows[0];
  let column = 1;
  let cursor = 0;

  function append(text: string, kind?: SourceToken["kind"]) {
    for (const [index, part] of text.split("\n").entries()) {
      if (index > 0) {
        row = [];
        rows.push(row);
        column = 1;
      }
      if (part !== "") {
        row.push({ text: part, column, kind });
        column += encoder.encode(part).length;
      }
    }
  }

  for (const match of source.matchAll(lex)) {
    const text = match[0];
    append(source.slice(cursor, match.index));
    const kind = match.groups?.comment !== undefined ? "comment" :
      match.groups?.string !== undefined ? "string" :
      match.groups?.number !== undefined ? "number" :
      keywords.has(text) ? "keyword" : "identifier";
    append(text, kind);
    cursor = match.index + text.length;
  }
  append(source.slice(cursor));
  return rows;
}
