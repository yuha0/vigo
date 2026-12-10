import { ContentType } from "@/gen/vigo/core/v1/core_pb";
import { SyncState, type LibraryArtwork, type Source } from "@/gen/vigo/core/v1/library_pb";

export type TagGroupId = "folder" | "status" | "issue" | "user" | "other" | "tv-category";

export const tagGroups: { id: TagGroupId; title: string; advanced?: boolean }[] = [
  { id: "folder", title: "Folder" },
  { id: "status", title: "Status" },
  { id: "issue", title: "Issues" },
  { id: "user", title: "Your tags" },
  { id: "other", title: "Other" },
  // The TV's category ids are opaque (it reports no names), so they stay out of the way.
  { id: "tv-category", title: "TV category", advanced: true },
];

export const LOW_RES = "issue/low-resolution";
/** In vigo's slideshow (docs/design.md "Slideshows"). */
export const VIGO_SLIDESHOW = "slideshow/vigo";
/** In the TV's Favourites, which its native slideshow can play. */
export const FAVOURITE = "tv-category/MY-C0004";

/** The TV categories vigo knows the names of; the TV reports none. */
const tvCategoryNames: Record<string, string> = { "MY-C0002": "My Photos", "MY-C0004": "Favourites" };
export const ASPECT = "issue/aspect-ratio";

export const issueText: Record<string, string> = {
  [LOW_RES]: "Low resolution: the TV will upscale",
  [ASPECT]: "Not 16:9",
};

export function tagGroup(name: string): TagGroupId {
  const slash = name.indexOf("/");
  if (slash < 0) return "user";
  const ns = name.slice(0, slash);
  return ns === "folder" || ns === "status" || ns === "issue" || ns === "tv-category" ? ns : "other";
}

export function tagLabel(name: string): string {
  const slash = name.indexOf("/");
  if (slash < 0) return name;
  const ns = name.slice(0, slash);
  const value = name.slice(slash + 1);
  switch (ns) {
    case "status":
      return value === "on-tv" ? "On the TV" : value.replace(/-/g, " ").replace(/^./, (c) => c.toUpperCase());
    case "slideshow":
      return value === "vigo" ? "vigo slideshow" : value;
    case "tv-category":
      return tvCategoryNames[value] ?? value;
    case "issue":
      return value === "low-resolution" ? "Low resolution" : value === "aspect-ratio" ? "Not 16:9" : value;
    default:
      return value;
  }
}

export function hasTag(a: LibraryArtwork, name: string): boolean {
  return a.tags.some((t) => t.name === name);
}

/** Built-in sources (docs/design.md "Art library and sources"). */
export const ART_STORE = "art-store";
export const UPLOAD = "upload";
export const OTHER_TV = "tv";

export function isArtStore(a: LibraryArtwork): boolean {
  return a.sourceId === ART_STORE || a.contentType === ContentType.SERVER || a.contentType === ContentType.PREINSTALL;
}

export type Provenance = "managed" | "art-store" | "elsewhere";

/** Managed artworks are stored in vigo; the rest exist only on the TV, and vigo doesn't manage them. */
export function provenance(a: LibraryArtwork): Provenance {
  if (a.sourceId === ART_STORE || (!a.sourceId && isArtStore(a))) return "art-store";
  if (a.sourceId === OTHER_TV || !a.sourceId) return "elsewhere";
  return "managed";
}

export function isManaged(a: LibraryArtwork): boolean {
  return provenance(a) === "managed";
}

/** Greyed out: deleted in vigo and waiting for its TV copy to go, or a TV-only artwork being deleted. */
export function isDeleting(a: LibraryArtwork): boolean {
  return a.deleted || (!isManaged(a) && (a.syncState === SyncState.PENDING_DELETE || a.syncState === SyncState.DELETING));
}

/** The title, else the generated or TV name. */
export function artworkName(a: LibraryArtwork): string {
  return a.displayName || a.title || a.name || a.tvContentId || a.id.replace(/^sha256:(.{12}).*/, "$1");
}

/** Shown on a source's own label. */
export function sourceLabel(id: string, sources: readonly Source[] = []): string {
  return sources.find((s) => s.id === id)?.display || id;
}

/** Any artwork stored in vigo can be cropped; the crop is a new artwork that takes its place. */
export function canCrop(a: LibraryArtwork): boolean {
  return isManaged(a) && !isDeleting(a);
}

/** Every artwork stored in vigo has an editable title; TV-only ones are named by the TV. */
export function canTitle(a: LibraryArtwork): boolean {
  return isManaged(a) && !isDeleting(a);
}

/** Only artworks stored in vigo can be sent to the TV by a sync. */
export function canWant(a: LibraryArtwork): boolean {
  return isManaged(a) && !isDeleting(a);
}

/** The TV takes only Art Store art into Favourites; uploads are refused (docs/tv-api.md). */
export function canFavourite(a: LibraryArtwork): boolean {
  return isArtStore(a) && !!a.tvContentId && !isDeleting(a);
}

/** Any artwork can join vigo's slideshow; it plays once it is on the TV. */
export function canJoinVigoSlideshow(a: LibraryArtwork): boolean {
  return !isDeleting(a);
}

/** Art Store art can't be deleted; artworks stored in vigo and uploads made elsewhere can. */
export function canDelete(a: LibraryArtwork): boolean {
  return !isArtStore(a) && !isDeleting(a);
}

/** Only TV-only artworks have a TV thumbnail to download again. */
export function canRefresh(a: LibraryArtwork): boolean {
  return !isManaged(a) && !isDeleting(a);
}

/** "1.2 GB", "340 MB": decimal units, as the storage limit is set. */
export function formatBytes(n: bigint | number): string {
  const v = Number(n);
  if (v >= 1e9) return `${(v / 1e9).toFixed(v >= 1e10 ? 0 : 1)} GB`;
  if (v >= 1e6) return `${(v / 1e6).toFixed(v >= 1e7 ? 0 : 1)} MB`;
  if (v >= 1e3) return `${Math.round(v / 1e3)} kB`;
  return `${v} B`;
}
