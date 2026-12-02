// text-diff.ts marks the words that differ between what an item of the design
// said before a change and what it says after, so that the change list can
// show where two long, mostly equal lines differ. The server decides that
// the item changed and gives both lines; this only finds the words to mark.

// DiffPart is a run of one line's text, marked when the other line lacks it.
export interface DiffPart {
  readonly text: string;
  readonly differs: boolean;
}

// WordDiff is the two lines cut into runs: before marks what the change took
// out, after what it put in.
export interface WordDiff {
  readonly before: readonly DiffPart[];
  readonly after: readonly DiffPart[];
}

// TOKEN cuts a line into words (letters, digits and underscores), runs of
// space, and single other characters, so that "cursor)" and "cursor,
// release_tag)" differ by ", release_tag" alone.
const TOKEN = /[\p{L}\p{N}_]+|\s+|[^\p{L}\p{N}_\s]/gu;

// wordDiff marks the words of before that after lacks, and the words of
// after that before lacks, by the longest run of words both keep in order.
export function wordDiff(before: string, after: string): WordDiff {
  const a = before.match(TOKEN) ?? [];
  const b = after.match(TOKEN) ?? [];
  // The words both lines start and end with are kept; only the middle is
  // compared word by word.
  let head = 0;
  while (head < a.length && head < b.length && a[head] === b[head]) {
    head++;
  }
  let tail = 0;
  while (tail < a.length - head && tail < b.length - head && a[a.length - 1 - tail] === b[b.length - 1 - tail]) {
    tail++;
  }
  const midA = a.slice(head, a.length - tail);
  const midB = b.slice(head, b.length - tail);
  // kept(i, j) is the length of the longest run of words midA[i:] and
  // midB[j:] keep in order, in one table of (midA.length + 1) rows; a line
  // the server gives holds at most a few hundred words.
  const width = midB.length + 1;
  const table = new Uint16Array((midA.length + 1) * width);
  const kept = (i: number, j: number) => table[i * width + j];
  for (let i = midA.length - 1; i >= 0; i--) {
    for (let j = midB.length - 1; j >= 0; j--) {
      table[i * width + j] = midA[i] === midB[j] ? kept(i + 1, j + 1) + 1 : Math.max(kept(i + 1, j), kept(i, j + 1));
    }
  }
  const outA: DiffPart[] = [];
  const outB: DiffPart[] = [];
  const push = (out: DiffPart[], text: string, differs: boolean) => {
    const last = out[out.length - 1];
    if (last !== undefined && last.differs === differs) {
      out[out.length - 1] = { text: last.text + text, differs };
    } else {
      out.push({ text, differs });
    }
  };
  for (const word of a.slice(0, head)) {
    push(outA, word, false);
    push(outB, word, false);
  }
  let i = 0;
  let j = 0;
  while (i < midA.length || j < midB.length) {
    if (i < midA.length && j < midB.length && midA[i] === midB[j]) {
      push(outA, midA[i], false);
      push(outB, midB[j], false);
      i++;
      j++;
    } else if (j >= midB.length || (i < midA.length && kept(i + 1, j) >= kept(i, j + 1))) {
      push(outA, midA[i], true);
      i++;
    } else {
      push(outB, midB[j], true);
      j++;
    }
  }
  for (const word of a.slice(a.length - tail)) {
    push(outA, word, false);
    push(outB, word, false);
  }
  return { before: outA, after: outB };
}
