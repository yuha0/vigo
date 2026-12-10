import {
  closestCenter,
  DndContext,
  KeyboardSensor,
  PointerSensor,
  TouchSensor,
  useSensor,
  useSensors,
  type DragEndEvent,
} from "@dnd-kit/core";
import { restrictToVerticalAxis } from "@dnd-kit/modifiers";
import { arrayMove, SortableContext, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from "@dnd-kit/sortable";
import { CSS } from "@dnd-kit/utilities";
import { Code, ConnectError } from "@connectrpc/connect";
import { ArrowDown, ArrowLeft, ArrowUp, GripVertical, LoaderCircle, Undo2, X } from "lucide-react";
import { useState } from "react";
import { Link } from "react-router";
import { toast } from "sonner";

import { ArtImage } from "@/components/ArtImage";
import { Page, PageHeader } from "@/components/Page";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import type { LibraryArtwork } from "@/gen/vigo/core/v1/library_pb";
import { SlideshowIcon } from "@/features/gallery/ArtworkTile";
import { useSaveVigoSlideshow, useVigoSlideshow } from "@/features/gallery/library-queries";
import { artworkName, provenance } from "@/features/gallery/tags";
import { useArtApi } from "@/lib/backend";
import { describeError } from "@/lib/errors";
import { cn } from "@/lib/utils";

/** The order being edited and the one it started from; nothing is stored until Save. */
type Draft = { items: LibraryArtwork[]; base: string[] };

/**
 * vigo slideshow's artworks in play order. Reordering and removing change a
 * draft; Save stores the whole order in one step, and fails if the slideshow
 * changed meanwhile, e.g. an artwork was deleted in another tab.
 */
export function VigoSlideshowScreen() {
  const list = useVigoSlideshow();
  const save = useSaveVigoSlideshow();
  const [draft, setDraft] = useState<Draft | null>(null);
  const server = list.data ?? [];
  // A draft keeps its own artworks: it stays as edited while the server's list changes underneath.
  const items = draft?.items ?? server;
  const ids = items.map((a) => a.id);
  const dirty = !!draft && ids.join("\n") !== draft.base.join("\n");
  const edit = (next: LibraryArtwork[]) => setDraft((d) => ({ items: next, base: d?.base ?? server.map((a) => a.id) }));

  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 4 } }),
    // On touch the handle starts a drag after a short hold, so the list still scrolls.
    useSensor(TouchSensor, { activationConstraint: { delay: 150, tolerance: 6 } }),
    useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }),
  );
  const onDragEnd = ({ active, over }: DragEndEvent) => {
    if (!over || active.id === over.id) return;
    edit(arrayMove(items, ids.indexOf(String(active.id)), ids.indexOf(String(over.id))));
  };
  const move = (from: number, to: number) => edit(arrayMove(items, from, to));

  const onSave = () => {
    if (!draft) return;
    save.mutate(
      { ids, expectedIds: draft.base },
      {
        onSuccess: () => {
          setDraft(null);
          toast.success("Saved vigo slideshow");
        },
        onError: (err) => {
          if (ConnectError.from(err).code === Code.Aborted) {
            toast.error("vigo slideshow changed elsewhere", {
              description: "Nothing was saved. It now shows the current order; make your changes again.",
              duration: 10_000,
            });
            setDraft(null);
            void list.refetch();
            return;
          }
          const d = describeError(err, { action: "Save vigo slideshow" });
          if (d) toast.error(d.title, { description: d.description });
        },
      },
    );
  };

  return (
    <Page>
      <Button variant="ghost" asChild className="-ml-3 mb-2">
        <Link to="/gallery">
          <ArrowLeft /> Gallery
        </Link>
      </Button>
      <PageHeader
        eyebrow="Gallery"
        title="vigo slideshow"
        description={
          <>
            Plays these in this order while the TV shows art. Drag to reorder; nothing changes until you save. Start it and set the interval in{" "}
            <Link to="/tv" className="underline underline-offset-2">
              TV settings
            </Link>
            .
          </>
        }
      />

      {list.isPending ? (
        <div className="grid gap-2">
          {[0, 1, 2].map((i) => (
            <Skeleton key={i} className="h-20 rounded-2xl" />
          ))}
        </div>
      ) : list.isError ? (
        <Card className="p-6 text-sm text-muted-foreground">{describeError(list.error)?.title ?? "Couldn't load vigo slideshow."}</Card>
      ) : ids.length === 0 && !dirty ? (
        <Card className="flex flex-col items-center gap-3 p-10 text-center">
          <SlideshowIcon className="size-8 text-muted-foreground" aria-hidden="true" />
          <p className="font-medium">No artworks yet</p>
          <p className="max-w-sm text-sm text-muted-foreground">
            In the Gallery, open an artwork and choose Add to vigo slideshow, or select several and add them at once.
          </p>
          <Button variant="outline" asChild>
            <Link to="/gallery">Open the Gallery</Link>
          </Button>
        </Card>
      ) : (
        <DndContext sensors={sensors} collisionDetection={closestCenter} modifiers={[restrictToVerticalAxis]} onDragEnd={onDragEnd}>
          <SortableContext items={ids} strategy={verticalListSortingStrategy}>
            <ol aria-label="Play order" className="grid gap-2">
              {items.map((a, i) => (
                <Row
                  key={a.id}
                  artwork={a}
                  index={i}
                  count={items.length}
                  disabled={save.isPending}
                  onMove={move}
                  onRemove={() => edit(items.filter((x) => x !== a))}
                />
              ))}
            </ol>
          </SortableContext>
          {ids.length === 0 && <p className="mt-4 text-sm text-muted-foreground">Saving will leave vigo slideshow empty.</p>}
        </DndContext>
      )}

      {dirty && (
        <div
          role="toolbar"
          aria-label="Unsaved changes"
          className="sticky bottom-[max(0.75rem,env(safe-area-inset-bottom))] z-20 mt-6 flex flex-wrap items-center gap-2 rounded-2xl border border-border/70 bg-popover/95 p-3 shadow-[0_12px_40px_-12px_rgb(0_0_0/0.35)] backdrop-blur-xl animate-in fade-in slide-in-from-bottom-4"
        >
          <p className="min-w-0 flex-1 basis-40 px-1 text-[0.9375rem] font-medium">Unsaved changes</p>
          <Button variant="ghost" onClick={() => setDraft(null)} disabled={save.isPending}>
            <Undo2 /> Discard
          </Button>
          <Button onClick={onSave} disabled={save.isPending}>
            {save.isPending && <LoaderCircle className="animate-spin" />}
            Save
          </Button>
        </div>
      )}
    </Page>
  );
}

function Row({
  artwork: a,
  index,
  count,
  disabled,
  onMove,
  onRemove,
}: {
  artwork: LibraryArtwork;
  index: number;
  count: number;
  disabled: boolean;
  onMove: (from: number, to: number) => void;
  onRemove: () => void;
}) {
  const art = useArtApi();
  const { attributes, listeners, setNodeRef, setActivatorNodeRef, transform, transition, isDragging } = useSortable({ id: a.id, disabled });
  const name = artworkName(a);
  const iconButton =
    "flex size-8 shrink-0 items-center sm:size-9 justify-center rounded-full text-muted-foreground outline-none hover:bg-muted hover:text-foreground focus-visible:ring-[3px] focus-visible:ring-ring/50 disabled:pointer-events-none disabled:opacity-35";

  return (
    <li
      ref={setNodeRef}
      style={{ transform: CSS.Transform.toString(transform), transition }}
      data-artwork-id={a.id}
      className={cn(
        // min-w-0: a grid item may shrink, so a long name truncates instead of pushing the buttons off screen.
        "flex min-w-0 items-center gap-1.5 rounded-2xl border border-border/70 bg-card p-2 pr-1 sm:gap-3",
        isDragging && "relative z-10 shadow-[0_12px_32px_-12px_rgb(0_0_0/0.45)]",
      )}
    >
      <button
        ref={setActivatorNodeRef}
        type="button"
        aria-label={`Drag ${name}`}
        className={cn(iconButton, "cursor-grab touch-none active:cursor-grabbing")}
        {...attributes}
        {...listeners}
      >
        <GripVertical className="size-4" />
      </button>
      <span className="w-5 shrink-0 text-center text-sm font-medium tabular-nums text-muted-foreground" aria-label={`Position ${index + 1}`}>
        {index + 1}
      </span>
      <ArtImage
        src={art.thumbnailUrl(a.id, provenance(a) !== "managed" && a.updatedAt ? String(a.updatedAt.seconds) : undefined)}
        alt=""
        className="aspect-video w-16 shrink-0 rounded-md bg-neutral-900 sm:w-28"
        imgClassName="object-contain"
      />
      <div className="min-w-0 flex-1">
        <p className="truncate text-[0.9375rem] font-medium">{name}</p>
        {!a.tvContentId && <p className="truncate text-xs text-muted-foreground" title="Skipped until it is on the TV">Not on the TV yet</p>}
      </div>
      {/* Phones are too narrow for these; the handle drags by touch, and by keyboard with Space and the arrows. */}
      <button type="button" className={cn(iconButton, "max-sm:hidden")} aria-label={`Move ${name} up`} disabled={disabled || index === 0} onClick={() => onMove(index, index - 1)}>
        <ArrowUp className="size-4" />
      </button>
      <button
        type="button"
        className={cn(iconButton, "max-sm:hidden")}
        aria-label={`Move ${name} down`}
        disabled={disabled || index === count - 1}
        onClick={() => onMove(index, index + 1)}
      >
        <ArrowDown className="size-4" />
      </button>
      <button type="button" className={iconButton} aria-label={`Remove ${name}`} disabled={disabled} onClick={onRemove}>
        <X className="size-4" />
      </button>
    </li>
  );
}
