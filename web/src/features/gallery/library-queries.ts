import { keepPreviousData, useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { LibraryService, type ImportStagedItem, type Rect } from "@/gen/vigo/core/v1/library_pb";
import { useClient } from "@/lib/backend";
import { qk } from "@/lib/queries";

export const PAGE_SIZE = 60;

/** One source at a time; an empty sourceId waits for the sources to load. */
export type ArtworkFilter = { tags: string[]; query: string; sourceId: string };

export function useArtworks(filter: ArtworkFilter) {
  const client = useClient(LibraryService);
  const tags = [...filter.tags].sort();
  const query = filter.query.trim();
  const sourceId = filter.sourceId;
  return useInfiniteQuery({
    queryKey: [...qk.libraryArtworks, tags, query, sourceId],
    queryFn: ({ pageParam, signal }) =>
      client.listArtworks({ tags, query, sourceId, includeDeleting: true, pageSize: PAGE_SIZE, pageToken: pageParam }, { signal }),
    enabled: !!sourceId,
    initialPageParam: "",
    getNextPageParam: (last) => last.nextPageToken || undefined,
    placeholderData: keepPreviousData,
  });
}

export function useTags(sourceId: string) {
  const client = useClient(LibraryService);
  return useQuery({
    queryKey: [...qk.libraryTags, sourceId],
    queryFn: async ({ signal }) => (await client.listTags({ sourceId }, { signal })).tags,
    enabled: !!sourceId,
  });
}

export function useSources() {
  const client = useClient(LibraryService);
  return useQuery({
    queryKey: qk.librarySources,
    queryFn: async ({ signal }) => (await client.listSources({}, { signal })).sources,
  });
}

function useLibraryMutation<V, R>(fn: (v: V) => Promise<R>, action: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: fn,
    onSettled: () => qc.invalidateQueries({ queryKey: qk.library }),
    meta: { action },
  });
}

export function useUpdateTags() {
  const client = useClient(LibraryService);
  return useLibraryMutation(
    (v: { artworkId: string; add?: string[]; remove?: string[] }) => client.updateTags({ artworkId: v.artworkId, add: v.add ?? [], remove: v.remove ?? [] }),
    "Change the tags",
  );
}

export function useDeleteArtwork() {
  const client = useClient(LibraryService);
  return useLibraryMutation((id: string) => client.deleteArtwork({ id }), "Delete the artwork");
}

export function useCropArtwork() {
  const client = useClient(LibraryService);
  return useLibraryMutation((v: { id: string; rect: Rect }) => client.cropArtwork({ id: v.id, rect: v.rect }), "Crop the artwork");
}

export function useSetTitle() {
  const client = useClient(LibraryService);
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { id: string; title: string }) => (await client.setArtworkTitle(v)).artwork,
    onSettled: () => qc.invalidateQueries({ queryKey: qk.library }),
    // The title field explains a clash itself.
    meta: { silent: true },
  });
}

/** Marks artworks to be on the TV or not; the next sync does it. */
export function useSetWantOnTV() {
  const client = useClient(LibraryService);
  return useLibraryMutation(async (v: { ids: string[]; want: boolean }) => (await client.setWantOnTV(v)).results, "Change what's on the TV");
}

/** Starts a TV sync; the storage figures say whether it will upload. */
export function useSyncTV() {
  const client = useClient(LibraryService);
  return useLibraryMutation(async () => (await client.syncTV({})).storage, "Sync with the TV");
}

export function useTVStorage(enabled = true) {
  const client = useClient(LibraryService);
  return useQuery({
    queryKey: [...qk.library, "tv-storage"],
    queryFn: ({ signal }) => client.getTVStorage({}, { signal }),
    enabled,
  });
}

export function useSetTVStorageLimit() {
  const client = useClient(LibraryService);
  return useLibraryMutation(async (limitBytes: bigint) => (await client.setTVStorageLimit({ limitBytes })).storage, "Change the TV storage limit");
}

/** Imports staged photos; a title clash fails the whole request (see the dialog). */
export function useImportStaged() {
  const client = useClient(LibraryService);
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (items: Pick<ImportStagedItem, "stagingId" | "title" | "crop">[]) => (await client.importStaged({ items })).results,
    onSettled: () => qc.invalidateQueries({ queryKey: qk.library }),
    meta: { silent: true },
  });
}

export function useSyncSource() {
  const client = useClient(LibraryService);
  return useLibraryMutation((sourceId: string) => client.syncSource({ sourceId }), "Sync the source");
}

export function useDeleteArtworks() {
  const client = useClient(LibraryService);
  return useLibraryMutation(async (ids: string[]) => (await client.deleteArtworks({ ids })).results, "Delete the artworks");
}

export function useRefreshThumbnails() {
  const client = useClient(LibraryService);
  return useLibraryMutation(async (ids: string[]) => (await client.refreshThumbnails({ ids })).results, "Refresh the thumbnails");
}

export function useSetVigoSlideshowMembership() {
  const client = useClient(LibraryService);
  return useLibraryMutation(
    async (v: { ids: string[]; included: boolean }) => (await client.setVigoSlideshowMembership(v)).results,
    "Change vigo's slideshow",
  );
}

export function useSetFavourite() {
  const client = useClient(LibraryService);
  return useLibraryMutation(
    async (v: { ids: string[]; favourite: boolean }) => (await client.setFavourite(v)).results,
    "Change the TV's Favourites",
  );
}

/** vigo slideshow's artworks in play order. */
export function useVigoSlideshow() {
  const client = useClient(LibraryService);
  return useQuery({
    queryKey: [...qk.library, "vigo-slideshow"],
    queryFn: async ({ signal }) => (await client.listVigoSlideshow({}, { signal })).artworks,
  });
}

/** Saves the whole order at once; fails with aborted if it changed since `expectedIds` was loaded. */
export function useSaveVigoSlideshow() {
  const client = useClient(LibraryService);
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { ids: string[]; expectedIds: string[] }) => (await client.saveVigoSlideshow(v)).artworks,
    onSettled: () => qc.invalidateQueries({ queryKey: qk.library }),
    // The screen explains a conflict itself.
    meta: { silent: true },
  });
}
