// Channel display keeps attachment metadata visible without showing saved paths
// and rewrites internal role handles to product role names.

import type { TeamRoleState } from "../types";
import { formatSenderName } from "./roles";

interface ChannelAttachment {
  name: string;
  mediaType: string;
  size: string;
}

// channelMessageContent recognizes the final attachment list Highbay appends
// to an uploaded message. It keeps unrelated text intact.
export function channelMessageContent(text: string): { prose: string; files: ChannelAttachment[] } {
  const manifest = /(?:^|\n\n|^@[a-zA-Z0-9_-]+\s+)\*\*Attached files\*\* \(read from disk if needed\):\n([\s\S]*)$/.exec(text);
  if (manifest === null) return { prose: text, files: [] };
  const files: ChannelAttachment[] = [];
  for (const line of manifest[1].split("\n")) {
    const attachment = /^- `([^`]+)` \(([^,)]+),\s*([^)]+)\)\s*—\s*saved at `[^`]+`$/.exec(line);
    if (attachment === null) return { prose: text, files: [] };
    files.push({ name: attachment[1], mediaType: attachment[2], size: attachment[3] });
  }
  return { prose: text.slice(0, manifest.index).trim(), files };
}

// rewriteTeamMentions replaces internal Chorus role handles (@guide-...,
// @builder-1-..., @test_writer-...) in displayed prose with plain role names.
export function rewriteTeamMentions(
  prose: string,
  roles: readonly TeamRoleState[],
  serviceTitles?: ReadonlyMap<string, string>,
  singleServiceKey?: string,
): string {
  if (!prose.includes("@")) return prose;
  const byHandle = new Map<string, string>();
  for (const role of roles) {
    byHandle.set(role.handle, "@" + formatSenderName(role.role, role.service_key, serviceTitles, singleServiceKey));
  }
  return prose.replace(/@([a-zA-Z0-9][a-zA-Z0-9_-]*)/g, (full, handle: string) => {
    const known = byHandle.get(handle);
    if (known !== undefined) return known;
    if (/^guide-[0-9a-f]{6,}$/i.test(handle)) return "@Architect";
    if (/^skeptic-[0-9a-f]{6,}$/i.test(handle)) return "@Skeptic";
    if (/^test_writer-[0-9a-f]{6,}$/i.test(handle)) return "@Tester";
    if (/^builder(?:-\d+)?-[0-9a-f]{6,}$/i.test(handle)) return "@Builder";
    if (/^you-[0-9a-f]{6,}$/i.test(handle)) return "@You";
    if (/^highbay-[0-9a-f]{6,}$/i.test(handle)) return "@Highbay";
    return full;
  });
}
