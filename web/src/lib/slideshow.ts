import { timestampDate } from "@bufbuild/protobuf/wkt";

import { NativeSlideshowSource, SlideshowKind, type Slideshow } from "@/gen/vigo/core/v1/core_pb";

/** "3 minutes", "12 hours", "1 day", "1 week". */
export function intervalLabel(minutes: number): string {
  const unit = (n: number, u: string) => `${n} ${u}${n === 1 ? "" : "s"}`;
  if (minutes % 10080 === 0) return unit(minutes / 10080, "week");
  if (minutes % 1440 === 0) return unit(minutes / 1440, "day");
  if (minutes % 60 === 0) return unit(minutes / 60, "hour");
  return unit(minutes, "minute");
}

/** "every hour", "every 15 minutes". */
function every(minutes: number): string {
  const l = intervalLabel(minutes);
  return `every ${l.startsWith("1 ") ? l.slice(2) : l}`;
}

export function sourceLabel(src: NativeSlideshowSource): string {
  return src === NativeSlideshowSource.FAVOURITES ? "Favourites" : "My Photos";
}

function clock(d: Date): string {
  return d.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
}

/**
 * What the running slideshow is, in one line, from Status alone: vigo's
 * settings come from its database and the native one from the TV, so this
 * never disagrees with the TV screen.
 */
export function slideshowSummary(s: Slideshow | undefined): { title: string; detail: string } | null {
  if (!s) return null;
  if (s.kind === SlideshowKind.VIGO && s.vigo) {
    const v = s.vigo;
    const parts = [`${v.artworkCount} artwork${v.artworkCount === 1 ? "" : "s"}`, every(v.intervalMinutes), v.shuffle ? "shuffled" : "in order"];
    const next = v.nextChangeAt ? timestampDate(v.nextChangeAt) : null;
    if (next && next.getTime() > Date.now()) parts.push(`next at ${clock(next)}`);
    return { title: "vigo slideshow", detail: parts.join(" · ") };
  }
  if (s.kind === SlideshowKind.NATIVE && s.native) {
    const n = s.native;
    return { title: "Native slideshow", detail: [sourceLabel(n.source), every(n.intervalMinutes), n.shuffle ? "shuffled" : "in order"].join(" · ") };
  }
  return null;
}
