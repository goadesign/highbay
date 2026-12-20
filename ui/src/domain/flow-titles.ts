interface FlowTitle {
  story: string;
  title: string;
}

// flowTitleQualifiers identifies flows whose title alone cannot distinguish them.
export function flowTitleQualifiers<T extends FlowTitle>(flows: readonly T[], flowKey: (flow: T) => string): ReadonlyMap<T, string> {
  const titleCounts = new Map<string, number>();
  const storyCounts = new Map<string, number>();
  for (const { title, story } of flows) {
    const pair = JSON.stringify([title, story]);
    titleCounts.set(title, (titleCounts.get(title) ?? 0) + 1);
    storyCounts.set(pair, (storyCounts.get(pair) ?? 0) + 1);
  }
  const qualifiers = new Map<T, string>();
  for (const flow of flows) {
    if (titleCounts.get(flow.title) === 1) continue;
    const sharedStory = storyCounts.get(JSON.stringify([flow.title, flow.story])) !== 1;
    qualifiers.set(flow, sharedStory ? `${flow.story} · ${flowKey(flow)}` : flow.story);
  }
  return qualifiers;
}
