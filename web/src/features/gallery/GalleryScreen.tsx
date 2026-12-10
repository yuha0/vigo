import { HardDrive, ImagePlus, ListChecks, LoaderCircle, RefreshCw, Search, SlidersHorizontal, X } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link, useSearchParams } from "react-router";
import { toast } from "sonner";

import { Page, PageHeader, Section } from "@/components/Page";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { ArtworkSheet } from "@/features/gallery/ArtworkSheet";
import { ArtworkTile, SlideshowIcon } from "@/features/gallery/ArtworkTile";
import { CropEditor } from "@/features/gallery/CropEditor";
import { FilterSheet } from "@/features/gallery/FilterSheet";
import { useArtworks, useSources, useSyncTV, useTags, useTVStorage } from "@/features/gallery/library-queries";
import { useSourceChoice } from "@/features/gallery/source-choice";
import { SourcePicker } from "@/features/gallery/SourcePicker";
import { SourcesPanel } from "@/features/gallery/SourcesPanel";
import { SelectionBar } from "@/features/gallery/SelectionBar";
import { ART_STORE, formatBytes, isDeleting, OTHER_TV, tagLabel, UPLOAD } from "@/features/gallery/tags";
import { TvStorageDialog } from "@/features/gallery/TvStorage";
import { UploadDialog } from "@/features/gallery/UploadDialog";
import { useSelectArtwork } from "@/features/gallery/useSelectArtwork";
import { describeError } from "@/lib/errors";
import { useStatus } from "@/lib/queries";
import { selectedContentId } from "@/lib/tv-state";

const SEARCH_DEBOUNCE_MS = 250;

function useDebounced<T>(value: T, ms: number): T {
  const [v, setV] = useState(value);
  useEffect(() => {
    const t = setTimeout(() => setV(value), ms);
    return () => clearTimeout(t);
  }, [value, ms]);
  return v;
}

export function GalleryScreen() {
  const { data: status } = useStatus();
  const selectedId = selectedContentId(status);
  const { selectArtwork, pendingId } = useSelectArtwork();

  // Links may open the Gallery filtered, e.g. to vigo slideshow's artworks, or on the TV storage screen.
  const [searchParams, setSearchParams] = useSearchParams();
  const [tags, setTags] = useState<string[]>(() => searchParams.getAll("tag"));
  const [search, setSearch] = useState("");
  const query = useDebounced(search, SEARCH_DEBOUNCE_MS);
  const sourcesQuery = useSources();
  const sources = useMemo(() => sourcesQuery.data ?? [], [sourcesQuery.data]);
  const { sourceId, choose } = useSourceChoice(sources);
  const source = sources.find((s) => s.id === sourceId);
  const artworks = useArtworks({ tags, query, sourceId });
  const tagCounts = useTags(sourceId);
  const storage = useTVStorage();
  const sync = useSyncTV();

  const [filtersOpen, setFiltersOpen] = useState(false);
  const [uploadOpen, setUploadOpen] = useState(false);
  const storageOpen = searchParams.get("storage") === "1";
  const setStorageOpen = useCallback(
    (open: boolean) =>
      setSearchParams(
        (p) => {
          const next = new URLSearchParams(p);
          if (open) next.set("storage", "1");
          else next.delete("storage");
          return next;
        },
        { replace: true },
      ),
    [setSearchParams],
  );
  const chooseSource = (id: string) => {
    choose(id);
    // Folders and tags differ between sources.
    setTags([]);
  };
  const startSync = () =>
    sync.mutate(undefined, {
      onSuccess: (st) =>
        st?.overLimit
          ? toast.warning("Over the TV storage limit", {
              description: "The sync deletes from the TV but won't upload. Take some artworks off the TV to make room.",
              action: { label: "Manage", onClick: () => setStorageOpen(true) },
              duration: 10_000,
            })
          : toast.success("Syncing with the TV", { description: "Deletions first, then uploads." }),
    });
  const [openId, setOpenId] = useState<string | null>(null);
  const [cropId, setCropId] = useState<string | null>(null);

  const items = useMemo(() => artworks.data?.pages.flatMap((p) => p.artworks) ?? [], [artworks.data]);
  const total = artworks.data?.pages[0]?.total ?? 0;
  const find = (id: string | null) => (id ? (items.find((a) => a.id === id) ?? null) : null);
  const opened = find(openId);
  const cropping = find(cropId);

  const toggleTag = useCallback((t: string) => setTags((cur) => (cur.includes(t) ? cur.filter((x) => x !== t) : [...cur, t])), []);
  const onOpen = useCallback((id: string) => setOpenId(id), []);

  const sentinel = useRef<HTMLDivElement>(null);
  const { hasNextPage, isFetchingNextPage, fetchNextPage } = artworks;
  useEffect(() => {
    const el = sentinel.current;
    if (!el || !hasNextPage || typeof IntersectionObserver === "undefined") return;
    const io = new IntersectionObserver((entries) => {
      if (entries.some((e) => e.isIntersecting) && !isFetchingNextPage) void fetchNextPage();
    }, { rootMargin: "800px 0px" });
    io.observe(el);
    return () => io.disconnect();
  }, [hasNextPage, isFetchingNextPage, fetchNextPage]);

  const filtering = tags.length > 0 || query.trim() !== "";

  // Multi-select. The selection belongs to one view: changing tabs, tags or search starts it over.
  const viewKey = JSON.stringify([sourceId, [...tags].sort(), query.trim()]);
  const [selecting, setSelecting] = useState(false);
  const [selection, setSelection] = useState<{ view: string; ids: string[]; anchor: string | null }>({ view: "", ids: [], anchor: null });
  const checkedIds = useMemo(() => new Set(selection.view === viewKey ? selection.ids : []), [selection, viewKey]);
  const selectable = useMemo(() => items.filter((a) => !isDeleting(a)), [items]);
  const selectedItems = useMemo(() => selectable.filter((a) => checkedIds.has(a.id)), [selectable, checkedIds]);
  const exitSelect = useCallback(() => {
    setSelecting(false);
    setSelection({ view: "", ids: [], anchor: null });
  }, []);
  const toggleChecked = useCallback(
    (id: string, range: boolean) =>
      setSelection((cur) => {
        const ids = new Set(cur.view === viewKey ? cur.ids : []);
        const anchor = cur.view === viewKey ? cur.anchor : null;
        if (range && anchor && anchor !== id) {
          const order = selectable.map((a) => a.id);
          const [from, to] = [order.indexOf(anchor), order.indexOf(id)].sort((x, y) => x - y);
          if (from >= 0) for (const x of order.slice(from, to + 1)) ids.add(x);
        } else if (ids.has(id)) ids.delete(id);
        else ids.add(id);
        return { view: viewKey, ids: [...ids], anchor: id };
      }),
    [viewKey, selectable],
  );
  const startSelect = useCallback(
    (id?: string) => {
      setSelecting(true);
      setSelection({ view: viewKey, ids: id ? [id] : [], anchor: id ?? null });
    },
    [viewKey],
  );
  useEffect(() => {
    if (!selecting) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || document.querySelector('[role="dialog"], [role="alertdialog"], [role="listbox"]')) return;
      exitSelect();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [selecting, exitSelect]);

  return (
    <Page className="max-w-6xl">
      <PageHeader
        title="Gallery"
        description={
          artworks.data
            ? `${total} artwork${total === 1 ? "" : "s"}${filtering ? " match" : ""}. Tap one to select it on the TV.`
            : "Your art, stored in vigo and on the TV."
        }
        titleAside={
          <Button variant="outline" size="sm" asChild>
            <Link to="/gallery/slideshow" aria-label="vigo slideshow order">
              <SlideshowIcon /> Slideshow
            </Link>
          </Button>
        }
      />

      {/* Where the art comes from, and how it gets to the TV. */}
      <div className="mb-5 flex flex-wrap items-center gap-2">
        <SourcePicker sources={sources} value={sourceId} onChange={chooseSource} />
        <Button
          variant="outline"
          className="h-12"
          onClick={startSync}
          disabled={sync.isPending}
          title="Send what's marked for the TV and remove the rest. Deletions go first."
        >
          {sync.isPending ? <LoaderCircle className="animate-spin" /> : <RefreshCw />} Sync
        </Button>
        {storage.data?.storage && (
          <button
            type="button"
            onClick={() => setStorageOpen(true)}
            className={
              storage.data.storage.overLimit
                ? "inline-flex min-h-11 items-center gap-2 rounded-full bg-warning-surface px-4 text-sm font-medium text-warning-foreground ring-1 ring-warning/30"
                : "inline-flex min-h-11 items-center gap-2 rounded-full px-4 text-sm text-muted-foreground hover:bg-muted hover:text-foreground"
            }
          >
            <HardDrive className="size-4" />
            <span className="tabular-nums">
              {formatBytes(storage.data.storage.usedBytes)} of {formatBytes(storage.data.storage.limitBytes)} on the TV
            </span>
            {storage.data.storage.overLimit && <span>· over the limit</span>}
          </button>
        )}
        {/* Adding photos belongs to the Uploads source only. */}
        {sourceId === UPLOAD && (
          <Button className="h-12 sm:ml-auto" onClick={() => setUploadOpen(true)}>
            <ImagePlus /> Upload
          </Button>
        )}
      </div>

      <div className="mb-4 flex gap-2">
        <div className="relative min-w-0 flex-1">
          <Search className="pointer-events-none absolute top-1/2 left-3.5 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input
            type="search"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="Search titles, names and tags"
            aria-label="Search"
            className="pl-10"
            enterKeyHint="search"
          />
        </div>
        <Button variant="outline" onClick={() => setFiltersOpen(true)} aria-label={`Filters${tags.length ? `, ${tags.length} active` : ""}`}>
          <SlidersHorizontal />
          <span className="hidden sm:inline">Filters</span>
          {tags.length > 0 && (
            <span className="flex size-5 items-center justify-center rounded-full bg-primary text-[0.6875rem] text-primary-foreground tabular-nums">{tags.length}</span>
          )}
        </Button>
        <Button variant={selecting ? "secondary" : "outline"} aria-pressed={selecting} onClick={() => (selecting ? exitSelect() : startSelect())}>
          <ListChecks /> {selecting ? "Done" : "Select"}
        </Button>
      </div>

      {artworks.isError && artworks.data && (
        // Keep showing what loaded; a failed background refresh shouldn't empty the gallery.
        <div role="status" className="mb-4 flex flex-wrap items-center justify-between gap-3 rounded-2xl bg-muted/70 px-4 py-2.5 text-sm">
          <span className="text-muted-foreground">Couldn't refresh the gallery. Showing what was loaded.</span>
          <Button variant="outline" onClick={() => void artworks.refetch()}>
            <RefreshCw /> Retry
          </Button>
        </div>
      )}

      {tags.length > 0 && (
        <ul className="mb-6 flex flex-wrap gap-2" aria-label="Active filters">
          {tags.map((t) => (
            <li key={t}>
              <button
                type="button"
                onClick={() => toggleTag(t)}
                aria-label={`Remove filter ${tagLabel(t)}`}
                className="inline-flex h-9 items-center gap-1.5 rounded-full bg-primary pr-2.5 pl-3.5 text-sm font-medium text-primary-foreground outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50 [@media(pointer:coarse)]:h-11"
              >
                {tagLabel(t)}
                <X className="size-3.5 opacity-70" />
              </button>
            </li>
          ))}
          <li>
            <Button variant="ghost" size="sm" onClick={() => setTags([])} className="[@media(pointer:coarse)]:h-11">
              Clear
            </Button>
          </li>
        </ul>
      )}

      {artworks.isPending || !sourceId ? (
        <ul className="grid grid-cols-2 gap-x-3 gap-y-6 sm:grid-cols-3 lg:grid-cols-4" aria-label="Loading artworks">
          {Array.from({ length: 12 }, (_, i) => (
            <li key={i}>
              <Skeleton className="aspect-video w-full" />
              <Skeleton className="mt-2 h-3 w-2/3" />
            </li>
          ))}
        </ul>
      ) : artworks.isError && !artworks.data ? (
        <Card>
          <CardContent className="flex flex-wrap items-center justify-between gap-3">
            <div>
              <p className="font-medium">{describeError(artworks.error)?.title ?? "Couldn't load the gallery"}</p>
              <p className="mt-1 text-sm text-muted-foreground">{describeError(artworks.error)?.description}</p>
            </div>
            <Button variant="outline" onClick={() => void artworks.refetch()}>
              <RefreshCw /> Retry
            </Button>
          </CardContent>
        </Card>
      ) : items.length === 0 ? (
        <p className="py-16 text-center text-muted-foreground">
          {filtering
            ? "Nothing matches these filters."
            : sourceId === UPLOAD
              ? "No uploads yet. Add photos with Upload."
              : sourceId === ART_STORE
                ? "No Art Store art on the TV."
                : sourceId === OTHER_TV
                  ? "Nothing uploaded to the TV elsewhere."
                  : `Nothing imported from ${source?.display ?? "this folder"} yet.`}
        </p>
      ) : (
        <>
          <ul className="grid grid-cols-2 gap-x-3 gap-y-4 sm:grid-cols-3 sm:gap-x-4 sm:gap-y-6 lg:grid-cols-4" aria-label="Artworks">
            {items.map((a) => (
              <ArtworkTile
                key={a.id}
                artwork={a}
                selected={!!a.tvContentId && a.tvContentId === selectedId}
                pending={!!a.tvContentId && a.tvContentId === pendingId}
                busy={!!pendingId}
                onSelect={selectArtwork}
                onOpen={onOpen}
                selectMode={selecting}
                checked={checkedIds.has(a.id)}
                onToggle={toggleChecked}
                onLongPress={startSelect}
              />
            ))}
          </ul>
          <div ref={sentinel} className="flex justify-center pt-8">
            {hasNextPage && (
              <Button variant="outline" onClick={() => void fetchNextPage()} disabled={isFetchingNextPage}>
                {isFetchingNextPage && <LoaderCircle className="animate-spin" />}
                Load more
              </Button>
            )}
          </div>
        </>
      )}

      {source?.kind === "file" && (
        <Section title="Folder" description="vigo imports new photos from this folder. It never changes or deletes its files." className="mt-14">
          <SourcesPanel sources={[source]} />
        </Section>
      )}

      <FilterSheet
        open={filtersOpen}
        onOpenChange={setFiltersOpen}
        tags={tagCounts.data ?? []}
        selected={tags}
        onToggle={toggleTag}
        onClear={() => setTags([])}
      />
      <ArtworkSheet
        artwork={opened}
        sources={sources}
        selected={!!opened?.tvContentId && opened.tvContentId === selectedId}
        pending={!!opened?.tvContentId && opened.tvContentId === pendingId}
        busy={!!pendingId}
        onOpenChange={(o) => !o && setOpenId(null)}
        onSelect={selectArtwork}
        onCrop={(id) => {
          setOpenId(null);
          setCropId(id);
        }}
      />
      <CropEditor artwork={cropping} onOpenChange={(o) => !o && setCropId(null)} onSaved={() => setCropId(null)} />
      {selecting && (
        <SelectionBar
          selected={selectedItems}
          selectableCount={selectable.length}
          onSelectAll={() => setSelection({ view: viewKey, ids: selectable.map((a) => a.id), anchor: null })}
          onClear={() => setSelection({ view: viewKey, ids: [], anchor: null })}
          onCancel={exitSelect}
          onDone={exitSelect}
        />
      )}

      <UploadDialog open={uploadOpen} onOpenChange={setUploadOpen} />
      <TvStorageDialog open={storageOpen} onOpenChange={setStorageOpen} />
    </Page>
  );
}
