import { clone, create } from "@bufbuild/protobuf";
import { timestampFromMs, timestampNow } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";

import { ContentType, LibraryChangedSchema } from "@/gen/vigo/core/v1/core_pb";
import {
  ArtworkOrigin,
  ImportStagedConflictSchema,
  ImportStagedResultSchema,
  ItemResultSchema,
  LibraryArtworkSchema,
  ListArtworksRequestSchema,
  SourceSchema,
  StagedPhotoSchema,
  SyncState,
  TagOrigin,
  TagSchema,
  TVStorageSchema,
  type ImportStagedItem,
  type LibraryArtwork,
  type ListArtworksRequest,
  type Rect,
  type Source,
  type StagedPhoto,
  type Tag,
  type TVStorage,
} from "@/gen/vigo/core/v1/library_pb";
import { FAVOURITES } from "@/lib/mock/fixtures";
import type { MockTv } from "@/lib/mock/tv";

const VIGO_SLIDESHOW = "slideshow/vigo";
const UPLOAD = "upload";
const ART_STORE = "art-store";
const OTHER_TV = "tv";
const MAX_TITLE = 120;
export const DEFAULT_TV_STORAGE_LIMIT = 5_000_000_000n;
const MIN_TV_STORAGE_LIMIT = 100_000_000n;

/** "default": two folders and the Art Store; "single": one folder; "no-art-store": the Art Store disabled. */
export type MockSources = "default" | "single" | "no-art-store";

export type MockLibraryOptions = {
  sources: MockSources;
  transitionMs: number;
};

function fail(code: Code, message: string): never {
  throw new ConnectError(message, code);
}

function hex(seed: string): string {
  let h1 = 0x811c9dc5;
  let h2 = 0x01000193;
  for (let i = 0; i < seed.length; i++) {
    h1 = Math.imul(h1 ^ seed.charCodeAt(i), 16777619) >>> 0;
    h2 = Math.imul(h2 ^ seed.charCodeAt(i), 2246822519) >>> 0;
  }
  return (h1.toString(16).padStart(8, "0") + h2.toString(16).padStart(8, "0")).repeat(4);
}

/** The generated name of a seeded artwork, e.g. for tests: UPLOAD- and the hash's first 8 hex digits. */
export function seedName(sourceId: string, path: string): string {
  return `UPLOAD-${hex(`${sourceId}/${path}`).slice(0, 8)}`;
}

const sys = (name: string) => create(TagSchema, { name, origin: TagOrigin.SYSTEM });
const user = (name: string) => create(TagSchema, { name, origin: TagOrigin.USER });

function issueTags(width: number, height: number): Tag[] {
  const tags: Tag[] = [];
  const longSide = Math.max(width, height);
  const shortSide = Math.min(width, height);
  if (longSide < 3840 || shortSide < 2160) tags.push(sys("issue/low-resolution"));
  if (Math.abs(width / height / (16 / 9) - 1) > 0.01) tags.push(sys("issue/aspect-ratio"));
  return tags;
}

/** Roughly what the 3840x2160 TV upload of an image weighs. */
function tvSize(seed: string): bigint {
  return BigInt(1_800_000 + (parseInt(hex(seed).slice(0, 6), 16) % 2_400_000));
}

const isManaged = (a: LibraryArtwork) => a.sourceId !== ART_STORE && a.sourceId !== OTHER_TV;

type Seed = {
  path: string;
  width: number;
  height: number;
  title?: string;
  /** Wanted on the TV; on it unless `pending`. */
  want?: boolean;
  pending?: boolean;
  /** On the TV, no longer wanted: leaves at the next sync. */
  leaving?: boolean;
  error?: string;
  userTags?: string[];
};

const uploadSeeds: Seed[] = [
  { path: "IMG_2041.jpg", width: 4032, height: 2268, title: "Harbour at dusk", want: true, userTags: ["favorites"] },
  { path: "IMG_2077.jpg", width: 3840, height: 2160, title: "Snow on the pines", want: true },
  { path: "IMG_2102.jpg", width: 3024, height: 4032, title: "Grandmother's garden" },
  { path: "IMG_2150.jpg", width: 3840, height: 2160 },
];

const photoSeeds: Seed[] = [
  { path: "2024/iceland/vik-beach.jpg", width: 6000, height: 3375, want: true, userTags: ["favorites"] },
  { path: "2024/iceland/skogafoss.jpg", width: 4032, height: 3024, want: true, userTags: ["winter"] },
  { path: "2024/iceland/aurora.jpg", width: 5472, height: 3078, title: "Aurora over Thingvellir", want: true, userTags: ["favorites", "winter"] },
  { path: "2024/lisbon/alfama.jpg", width: 3024, height: 4032 },
  { path: "2024/lisbon/tram-28.jpg", width: 3840, height: 2160, want: true },
  { path: "2023/kyoto/fushimi-inari.jpg", width: 2048, height: 1365 },
  { path: "2023/kyoto/arashiyama.jpg", width: 3840, height: 2160, want: true, pending: true },
  { path: "2023/kyoto/kinkaku-ji.jpg", width: 5184, height: 2916, want: true, pending: true },
  { path: "scans/grandmother-1962.png", width: 2400, height: 1800, want: true, pending: true, error: "the TV didn't answer the upload in time" },
  { path: "scans/wedding-1988.jpg", width: 3840, height: 2160, leaving: true },
  { path: "paintings/water-lilies.jpg", width: 4000, height: 2250, want: true, userTags: ["favorites"] },
];

const familySeeds: Seed[] = [
  { path: "kids/first-day.jpg", width: 4032, height: 2268, want: true },
  { path: "kids/beach-day.jpg", width: 4032, height: 2268 },
  { path: "garden.jpg", width: 3840, height: 2160 },
];

type Staged = { photo: StagedPhoto; image: string; thumbnail: string };

/** A realistic stand-in for vigo-core's library: sources, the TV mirror, sync, staging and titles. */
export class MockLibrary {
  artworks: LibraryArtwork[] = [];
  sources: Source[] = [];
  /** Every ListArtworks request, for tests. */
  readonly requests: ListArtworksRequest[] = [];
  /** Image URLs of artworks made from browser uploads, by artwork id. */
  readonly images = new Map<string, { thumbnail: string; image: string }>();
  readonly staged = new Map<string, Staged>();
  limitBytes = DEFAULT_TV_STORAGE_LIMIT;
  private timers: ReturnType<typeof setTimeout>[] = [];
  /** vigo slideshow's artwork ids in play order: position i+1. */
  private vigoSlideshow: string[] = [];
  private artStore: boolean;
  private stagingSeq = 0;

  constructor(
    private tv: MockTv,
    private opts: MockLibraryOptions,
  ) {
    this.artStore = opts.sources !== "no-art-store";
    this.sources = [
      create(SourceSchema, {
        id: "photos",
        kind: "file",
        display: "/srv/photos",
        lastSyncedAt: timestampFromMs(Date.now() - 4 * 60_000),
      }),
    ];
    if (opts.sources !== "single") {
      this.sources.push(
        create(SourceSchema, {
          id: "family",
          kind: "file",
          display: "/mnt/nas/family",
          lastSyncedAt: timestampFromMs(Date.now() - 52 * 60_000),
        }),
      );
    }
    // What's on the TV before vigo's own uploads; those belong to vigo's artworks, not to TV-only ones.
    const tvOnly = [...tv.artworks];
    for (const seed of uploadSeeds) this.artworks.push(this.fromSeed(UPLOAD, seed));
    for (const seed of photoSeeds) this.artworks.push(this.fromSeed("photos", seed));
    if (opts.sources !== "single") for (const seed of familySeeds) this.artworks.push(this.fromSeed("family", seed));
    for (const t of tvOnly) {
      const store = t.contentType === ContentType.SERVER || t.contentType === ContentType.PREINSTALL;
      this.artworks.push(
        create(LibraryArtworkSchema, {
          id: `tv:${t.contentId}`,
          sourceId: store ? ART_STORE : OTHER_TV,
          name: t.contentId,
          displayName: t.contentId,
          tvContentId: t.contentId,
          onTv: true,
          contentType: t.contentType,
          width: store ? t.width : t.height,
          height: store ? t.height : t.width,
          tags: [...t.categoryIds.map((c) => sys(`tv-category/${c}`)), sys("status/on-tv")],
          syncState: SyncState.TV_ONLY,
          updatedAt: timestampFromMs(Date.now() - 30 * 86_400_000),
        }),
      );
    }
    tv.playlist = () =>
      this.vigoSlideshow
        .map((id) => this.artworks.find((a) => a.id === id))
        .filter((a) => !!a && a.onTv && !!a.tvContentId && !a.deleted)
        .map((a) => a!.tvContentId);
  }

  private fromSeed(sourceId: string, seed: Seed): LibraryArtwork {
    const onTv = (!!seed.want && !seed.pending) || !!seed.leaving;
    const a = this.make(sourceId, seed.path, seed.width, seed.height, {
      title: seed.title,
      want: !!seed.want,
      tvContentId: onTv ? this.tv.addUpload(seed.width, seed.height) : "",
      userTags: seed.userTags,
      size: Math.round(seed.width * seed.height * 0.35),
    });
    if (seed.error) {
      a.syncState = SyncState.ERROR;
      a.syncError = seed.error;
    }
    return a;
  }

  private make(
    sourceId: string,
    path: string,
    width: number,
    height: number,
    o: { title?: string; want: boolean; tvContentId?: string; userTags?: string[]; size: number; seed?: string; hash?: string },
  ): LibraryArtwork {
    const hash = o.hash ?? hex(o.seed ?? `${sourceId}/${path}`);
    const dir = path.includes("/") ? path.slice(0, path.lastIndexOf("/")) : "";
    const file = sourceId !== UPLOAD;
    const name = `UPLOAD-${hash.slice(0, 8)}`;
    const a = create(LibraryArtworkSchema, {
      id: `sha256:${hash}`,
      sourceId,
      name,
      title: o.title ?? "",
      displayName: o.title || name,
      wantOnTv: o.want,
      onTv: !!o.tvContentId,
      tvContentId: o.tvContentId ?? "",
      tvSizeBytes: tvSize(hash),
      contentType: o.tvContentId ? ContentType.MOBILE : ContentType.UNSPECIFIED,
      width,
      height,
      sizeBytes: BigInt(o.size),
      sources: file ? [{ sourceId, path }] : [],
      tags: [
        ...(file && dir ? [sys(`folder/${dir}`)] : []),
        ...(o.tvContentId ? [sys("status/on-tv")] : []),
        ...issueTags(width, height),
        ...(o.userTags ?? []).map(user),
      ],
      updatedAt: timestampNow(),
    });
    this.settle(a);
    return a;
  }

  /** The sync state from want, on-TV and deleted, as vigo-core's settle does. In-flight and failed states stay. */
  private settle(a: LibraryArtwork) {
    if (!isManaged(a)) return;
    a.onTv = !!a.tvContentId;
    a.tags = a.tags.filter((t) => t.name !== "status/on-tv");
    if (a.onTv) a.tags.push(sys("status/on-tv"));
    a.displayName = a.title || a.name;
    if (a.syncState === SyncState.UPLOADING || a.syncState === SyncState.DELETING) return;
    const leave = a.deleted || !a.wantOnTv;
    if (a.syncState === SyncState.ERROR && !leave && !a.onTv) return;
    a.syncError = "";
    a.syncState = a.onTv
      ? leave
        ? SyncState.PENDING_DELETE
        : SyncState.IN_SYNC
      : a.wantOnTv && !a.deleted
        ? SyncState.PENDING_UPLOAD
        : SyncState.LIBRARY_ONLY;
  }

  private visible(a: LibraryArtwork) {
    return this.artStore || a.sourceId !== ART_STORE;
  }

  private changed(artworkIds: string[], sourceIds: string[] = []) {
    // A deleted artwork leaves vigo once it's off the TV.
    this.artworks = this.artworks.filter((a) => !(a.deleted && !a.onTv));
    this.vigoSlideshow = this.vigoSlideshow.filter((id) => this.artworks.some((a) => a.id === id && !a.deleted));
    for (const a of this.artworks) {
      const pos = this.vigoSlideshow.indexOf(a.id) + 1;
      a.vigoSlideshowPosition = pos;
      a.tags = a.tags.filter((t) => t.name !== VIGO_SLIDESHOW);
      if (pos) a.tags.push(sys(VIGO_SLIDESHOW));
    }
    this.tv.vigoSlideshowChanged();
    this.tv.emit({ case: "libraryChanged", value: create(LibraryChangedSchema, { artworkIds, sourceIds }) });
  }

  private later(fn: () => void, steps = 1) {
    this.timers.push(setTimeout(fn, Math.max(this.opts.transitionMs, 1) * steps));
  }

  private find(id: string): LibraryArtwork {
    const a = this.artworks.find((x) => x.id === id && !x.deleted && this.visible(x));
    if (!a) fail(Code.NotFound, `no artwork ${id}`);
    return a;
  }

  // ---- reads -------------------------------------------------------------------

  private beingDeleted(a: LibraryArtwork) {
    return a.deleted || (!isManaged(a) && (a.syncState === SyncState.PENDING_DELETE || a.syncState === SyncState.DELETING));
  }

  listArtworks(req: ListArtworksRequest) {
    this.requests.push(clone(ListArtworksRequestSchema, req));
    const q = req.query.trim().toLowerCase();
    const matches = this.artworks.filter((a) => {
      if (!this.visible(a)) return false;
      if (!req.includeDeleting && this.beingDeleted(a)) return false;
      if (req.sourceId && a.sourceId !== req.sourceId) return false;
      if (req.origin === ArtworkOrigin.SOURCES && !isManaged(a)) return false;
      if (req.origin === ArtworkOrigin.TV_ONLY && isManaged(a)) return false;
      const names = a.tags.map((t) => t.name);
      for (const want of req.tags) {
        if (want.endsWith("/") ? !names.some((n) => n.startsWith(want)) : !names.includes(want)) return false;
      }
      if (q) {
        const hay = [a.name, a.title, ...names, a.tvContentId].join("\n").toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
    const size = req.pageSize > 0 ? req.pageSize : 100;
    const start = Number(req.pageToken || 0);
    const page = matches.slice(start, start + size);
    const next = start + size < matches.length ? String(start + size) : "";
    return { artworks: page.map((a) => clone(LibraryArtworkSchema, a)), nextPageToken: next, total: matches.length };
  }

  getArtwork(id: string) {
    return clone(LibraryArtworkSchema, this.find(id));
  }

  listTags(prefix: string, sourceId = "") {
    const counts = new Map<string, { tag: Tag; count: number }>();
    for (const a of this.artworks) {
      if (!this.visible(a) || this.beingDeleted(a) || (sourceId && a.sourceId !== sourceId)) continue;
      for (const t of a.tags) {
        if (prefix && !t.name.startsWith(prefix)) continue;
        const e = counts.get(t.name) ?? { tag: clone(TagSchema, t), count: 0 };
        e.count++;
        counts.set(t.name, e);
      }
    }
    return [...counts.values()].sort((x, y) => x.tag.name.localeCompare(y.tag.name));
  }

  /** Uploads, the folders, the Art Store when enabled, and other TV uploads when there are any. */
  listSources() {
    const count = (id: string) => this.artworks.filter((a) => a.sourceId === id && !this.beingDeleted(a)).length;
    const builtin = (id: string, display: string) => create(SourceSchema, { id, kind: id, display, artworkCount: count(id) });
    const files = this.sources.map((s) => {
      const c = clone(SourceSchema, s);
      c.artworkCount = count(s.id);
      return c;
    });
    const out = [builtin(UPLOAD, "Uploads"), ...files];
    if (this.artStore) out.push(builtin(ART_STORE, "Art Store"));
    if (count(OTHER_TV)) out.push(builtin(OTHER_TV, "Other TV uploads"));
    return out;
  }

  // ---- titles --------------------------------------------------------------------

  private checkTitle(title: string): string {
    const t = title.trim();
    if (t.length > MAX_TITLE) fail(Code.InvalidArgument, `a title is at most ${MAX_TITLE} characters`);
    // eslint-disable-next-line no-control-regex
    if (/[\u0000-\u001f\u007f]/.test(t)) fail(Code.InvalidArgument, "a title can't contain control characters");
    return t;
  }

  private titleTaken(title: string, exceptId = ""): boolean {
    const k = title.toLowerCase();
    return this.artworks.some((a) => a.id !== exceptId && !a.deleted && (a.title.toLowerCase() === k || a.name.toLowerCase() === k));
  }

  setTitle(id: string, title: string) {
    const t = this.checkTitle(title);
    const a = this.find(id);
    if (!isManaged(a)) fail(Code.FailedPrecondition, `${id} is on the TV only; only artworks stored in vigo have titles`);
    if (t && this.titleTaken(t, id)) fail(Code.AlreadyExists, `the title "${t}" is in use`);
    a.title = t;
    a.updatedAt = timestampNow();
    this.settle(a);
    this.changed([id]);
    return clone(LibraryArtworkSchema, a);
  }

  // ---- writes ------------------------------------------------------------------

  updateTags(id: string, add: string[], remove: string[]) {
    const a = this.find(id);
    for (const name of [...add, ...remove]) {
      if (!name.trim()) fail(Code.InvalidArgument, "tags can't be empty");
      if (name.includes("/")) fail(Code.InvalidArgument, `"${name}" is a system tag and can't be changed`);
    }
    const existing = new Set(a.tags.map((t) => t.name));
    a.tags = a.tags.filter((t) => !remove.includes(t.name));
    for (const name of add) if (!existing.has(name)) a.tags.push(user(name));
    a.updatedAt = timestampNow();
    this.changed([id]);
    return clone(LibraryArtworkSchema, a);
  }

  /**
   * vigo's own artworks are deleted from vigo at once and leave the TV at the
   * next sync; TV-only uploads made elsewhere are deleted from the TV.
   */
  deleteArtwork(id: string) {
    const a = this.find(id);
    if (a.sourceId === ART_STORE) fail(Code.InvalidArgument, "Art Store artworks can't be deleted");
    if (isManaged(a)) {
      a.deleted = true;
      a.title = "";
      a.wantOnTv = false;
      this.vigoSlideshow = this.vigoSlideshow.filter((x) => x !== id);
      this.settle(a);
      const out = clone(LibraryArtworkSchema, a);
      this.changed([id]);
      return out;
    }
    if (a.syncState === SyncState.PENDING_DELETE || a.syncState === SyncState.DELETING) return clone(LibraryArtworkSchema, a);
    a.syncState = SyncState.DELETING;
    this.changed([id]);
    this.later(() => {
      this.tv.removeContent(a.tvContentId);
      this.artworks = this.artworks.filter((x) => x !== a);
      this.changed([id]);
    }, 2);
    return clone(LibraryArtworkSchema, a);
  }

  private each(ids: string[], fn: (id: string) => void) {
    return ids.map((id) => {
      try {
        fn(id);
        return create(ItemResultSchema, { id });
      } catch (err) {
        const e = ConnectError.from(err);
        const errorCode = Code[e.code].replace(/[A-Z]/g, (c, i: number) => (i ? "_" : "") + c.toLowerCase());
        return create(ItemResultSchema, { id, errorCode, errorMessage: e.rawMessage });
      }
    });
  }

  deleteArtworks(ids: string[]) {
    return this.each(ids, (id) => this.deleteArtwork(id));
  }

  /** Re-downloads TV-only thumbnails; the new updated_at is what changes the thumbnail URL. */
  refreshThumbnails(ids: string[]) {
    const results = this.each(ids, (id) => {
      const a = this.find(id);
      if (a.syncState !== SyncState.TV_ONLY) fail(Code.InvalidArgument, "only TV-only artworks have a TV thumbnail to refresh");
      a.updatedAt = timestampFromMs(Math.max(Date.now(), (a.updatedAt ? Number(a.updatedAt.seconds) * 1000 : 0) + 1000));
    });
    this.changed(results.filter((r) => !r.errorCode).map((r) => r.id));
    return results;
  }

  /** A new artwork in the same source that takes the original's title, tags, TV wish and slideshow place. */
  cropArtwork(id: string, rect: Rect | undefined) {
    const a = this.find(id);
    if (!isManaged(a)) fail(Code.FailedPrecondition, "only artworks stored in vigo can be cropped");
    if (!rect || rect.width <= 0 || rect.height <= 0) fail(Code.InvalidArgument, "the crop rectangle is empty");
    if (rect.x < 0 || rect.y < 0 || rect.x + rect.width > a.width || rect.y + rect.height > a.height) {
      fail(Code.InvalidArgument, "the crop rectangle is outside the image");
    }
    const userTags = a.tags.filter((t) => t.origin === TagOrigin.USER).map((t) => t.name);
    const title = a.title;
    const want = a.wantOnTv;
    const ref = a.sources[0];
    a.title = "";
    const next = this.make(a.sourceId, ref?.path ?? a.name, rect.width, rect.height, {
      title,
      want,
      userTags,
      size: Math.round(rect.width * rect.height * 0.35),
      seed: `${id}@${rect.x},${rect.y},${rect.width},${rect.height}`,
    });
    const img = this.images.get(id);
    if (img) this.images.set(next.id, img);
    this.vigoSlideshow = this.vigoSlideshow.map((x) => (x === id ? next.id : x));
    a.deleted = true;
    a.wantOnTv = false;
    this.settle(a);
    this.artworks = this.artworks.flatMap((x) => (x === a ? [next, a] : [x]));
    this.changed([id, next.id]);
    return clone(LibraryArtworkSchema, next);
  }

  setWantOnTV(ids: string[], want: boolean) {
    const results = this.each(ids, (id) => {
      const a = this.find(id);
      if (!isManaged(a)) fail(Code.FailedPrecondition, `${id} is on the TV only; only artworks stored in vigo can be sent to the TV`);
      a.wantOnTv = want;
      this.settle(a);
    });
    this.changed(results.filter((r) => !r.errorCode).map((r) => r.id));
    return results;
  }

  // ---- TV sync -------------------------------------------------------------------

  storage(): TVStorage {
    const mine = this.artworks.filter(isManaged);
    const used = mine.filter((a) => a.onTv).reduce((n, a) => n + a.tvSizeBytes, 0n);
    const leaving = mine.filter((a) => a.onTv && (a.deleted || !a.wantOnTv)).reduce((n, a) => n + a.tvSizeBytes, 0n);
    const coming = mine.filter((a) => !a.onTv && a.wantOnTv && !a.deleted).reduce((n, a) => n + a.tvSizeBytes, 0n);
    const planned = used - leaving + coming;
    return create(TVStorageSchema, { limitBytes: this.limitBytes, usedBytes: used, plannedBytes: planned, overLimit: planned > this.limitBytes });
  }

  tvStorage() {
    const artworks = this.artworks
      .filter((a) => isManaged(a) && !a.deleted && (a.wantOnTv || a.onTv))
      .sort((x, y) => Number(y.tvSizeBytes - x.tvSizeBytes))
      .map((a) => clone(LibraryArtworkSchema, a));
    return { storage: this.storage(), artworks };
  }

  setTVStorageLimit(limit: bigint) {
    if (limit < MIN_TV_STORAGE_LIMIT) fail(Code.InvalidArgument, "the limit must be at least 100 MB");
    this.limitBytes = limit;
    this.changed([]);
    return this.storage();
  }

  /** Deletions first; then uploads, unless they would pass the limit. */
  syncTV(): TVStorage {
    const st = this.storage();
    const leaving = this.artworks.filter((a) => isManaged(a) && a.syncState === SyncState.PENDING_DELETE);
    const coming = st.overLimit ? [] : this.artworks.filter((a) => isManaged(a) && !a.onTv && a.wantOnTv && !a.deleted);
    for (const a of leaving) a.syncState = SyncState.DELETING;
    this.changed(leaving.map((a) => a.id));
    this.later(() => {
      for (const a of leaving) {
        this.tv.removeContent(a.tvContentId);
        a.tvContentId = "";
        a.contentType = ContentType.UNSPECIFIED;
        a.syncState = SyncState.UNSPECIFIED;
        this.settle(a);
      }
      for (const a of coming) a.syncState = SyncState.UPLOADING;
      this.changed([...leaving, ...coming].map((a) => a.id));
      this.later(() => {
        for (const a of coming) {
          if (!a.wantOnTv || a.deleted) {
            a.syncState = SyncState.UNSPECIFIED;
          } else {
            a.tvContentId = this.tv.addUpload(a.width, a.height);
            a.contentType = ContentType.MOBILE;
            a.syncState = SyncState.UNSPECIFIED;
          }
          this.settle(a);
        }
        this.changed(coming.map((a) => a.id));
      }, 2);
    });
    return st;
  }

  // ---- staging and import ------------------------------------------------------

  checkImports(hashes: string[]): Record<string, LibraryArtwork> {
    const out: Record<string, LibraryArtwork> = {};
    for (const h of hashes) {
      const a = this.artworks.find((x) => x.id === `sha256:${h}` && !x.deleted);
      if (a) out[h] = clone(LibraryArtworkSchema, a);
    }
    return out;
  }

  /** POST /library/staging, after the browser hashed and decoded the file. */
  stage(sha256: string, size: number, width: number, height: number, urls: { image: string; thumbnail: string }): StagedPhoto {
    if (!/^[0-9a-f]{64}$/.test(sha256)) fail(Code.InvalidArgument, "the sha256 field must be 64 hex digits");
    const have = this.checkImports([sha256])[sha256];
    if (have) return create(StagedPhotoSchema, { sha256, width, height, sizeBytes: BigInt(size), existing: have });
    const stagingId = hex(`staged-${this.stagingSeq++}`).slice(0, 32);
    const photo = create(StagedPhotoSchema, { stagingId, sha256, width, height, sizeBytes: BigInt(size) });
    this.staged.set(stagingId, { photo, ...urls });
    return clone(StagedPhotoSchema, photo);
  }

  importStaged(items: ImportStagedItem[]) {
    // Every title first: a clash fails the whole request, naming the photos.
    const seen = new Map<string, string>();
    const clashes: string[] = [];
    for (const it of items) {
      const t = this.checkTitle(it.title);
      if (!t) continue;
      const k = t.toLowerCase();
      if (seen.has(k) || this.titleTaken(t)) clashes.push(it.stagingId);
      else seen.set(k, it.stagingId);
    }
    if (clashes.length) {
      throw new ConnectError(`${clashes.length} title${clashes.length === 1 ? " is" : "s are"} in use`, Code.AlreadyExists, undefined, [
        { desc: ImportStagedConflictSchema, value: { stagingIds: clashes } },
      ]);
    }
    const results = items.map((it) => {
      const s = this.staged.get(it.stagingId);
      if (!s) return create(ImportStagedResultSchema, { stagingId: it.stagingId, errorCode: "not_found", errorMessage: "No staged photo; it may have expired." });
      const crop = it.crop;
      const [w, h] = crop ? [crop.width, crop.height] : [s.photo.width, s.photo.height];
      const a = this.make(UPLOAD, "", w, h, { title: it.title.trim(), want: false, size: Number(s.photo.sizeBytes), hash: s.photo.sha256 });
      this.artworks.unshift(a);
      this.images.set(a.id, { thumbnail: s.thumbnail, image: s.image });
      this.staged.delete(it.stagingId);
      return create(ImportStagedResultSchema, { stagingId: it.stagingId, artwork: clone(LibraryArtworkSchema, a) });
    });
    this.changed(results.flatMap((r) => (r.artwork ? [r.artwork.id] : [])), [UPLOAD]);
    return results;
  }

  discardStaged(ids: string[]) {
    for (const id of ids) this.staged.delete(id);
  }

  // ---- slideshows --------------------------------------------------------------

  setVigoSlideshowMembership(ids: string[], included: boolean) {
    const results = this.each(ids, (id) => {
      this.find(id);
      const has = this.vigoSlideshow.includes(id);
      if (included && !has) this.vigoSlideshow.push(id);
      else if (!included && has) this.vigoSlideshow = this.vigoSlideshow.filter((x) => x !== id);
    });
    this.changed(results.filter((r) => !r.errorCode).map((r) => r.id));
    return results;
  }

  listVigoSlideshow() {
    return this.vigoSlideshow.map((id) => clone(LibraryArtworkSchema, this.find(id)));
  }

  saveVigoSlideshow(ids: string[], expectedIds: string[]) {
    if (new Set(ids).size !== ids.length) fail(Code.InvalidArgument, "an artwork is listed twice");
    if (expectedIds.join("\n") !== this.vigoSlideshow.join("\n")) {
      fail(Code.Aborted, "vigo slideshow changed since it was loaded; reload it and try again");
    }
    if (!ids.every((id) => this.artworks.some((a) => a.id === id && !a.deleted))) {
      fail(Code.Aborted, "an artwork in the list no longer exists; reload it and try again");
    }
    const touched = [...new Set([...this.vigoSlideshow, ...ids])];
    this.vigoSlideshow = [...ids];
    this.changed(touched);
    return this.listVigoSlideshow();
  }

  /** The TV decides; it refuses uploads. Its Favourites come back through the mirror as a tv-category tag. */
  setFavourite(ids: string[], favourite: boolean) {
    const tag = `tv-category/${FAVOURITES}`;
    const results = this.each(ids, (id) => {
      const a = this.find(id);
      if (!a.tvContentId) fail(Code.InvalidArgument, `${id} is not on the TV`);
      this.tv.changeFavourite(a.tvContentId, favourite);
      a.tags = a.tags.filter((t) => t.name !== tag);
      if (favourite) a.tags.push(sys(tag));
    });
    this.changed(results.filter((r) => !r.errorCode).map((r) => r.id));
    return results;
  }

  syncSource(id: string) {
    const s = this.sources.find((x) => x.id === id);
    if (!s) fail(Code.NotFound, `no file source ${id}`);
    s.syncing = true;
    this.changed([], [id]);
    this.later(() => {
      s.syncing = false;
      s.lastSyncedAt = timestampNow();
      s.lastError = "";
      this.changed([], [id]);
    }, 3);
  }

  dispose() {
    this.timers.forEach(clearTimeout);
  }
}
