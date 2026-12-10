import { CloudOff, Heart, ImageDown, LoaderCircle, Trash2, Tv, X } from "lucide-react";

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import type { LibraryArtwork } from "@/gen/vigo/core/v1/library_pb";
import { batchToast } from "@/features/gallery/batch";
import { SlideshowIcon } from "@/features/gallery/ArtworkTile";
import { useDeleteArtworks, useRefreshThumbnails, useSetFavourite, useSetVigoSlideshowMembership, useSetWantOnTV } from "@/features/gallery/library-queries";
import { artworkName, canDelete, canFavourite, canJoinVigoSlideshow, canRefresh, canWant, FAVOURITE, hasTag, isManaged, VIGO_SLIDESHOW } from "@/features/gallery/tags";

/** The action bar of select mode, pinned to the bottom of the screen. */
export function SelectionBar({
  selected,
  selectableCount,
  onSelectAll,
  onClear,
  onCancel,
  onDone,
}: {
  selected: LibraryArtwork[];
  selectableCount: number;
  onSelectAll: () => void;
  onClear: () => void;
  onCancel: () => void;
  onDone: () => void;
}) {
  const del = useDeleteArtworks();
  const refresh = useRefreshThumbnails();
  const deletable = selected.filter(canDelete);
  const refreshable = selected.filter(canRefresh);
  const skipped = selected.length - deletable.length;
  const name = (id: string) => {
    const a = selected.find((x) => x.id === id);
    return a ? artworkName(a) : id;
  };
  const managedDeletes = deletable.filter(isManaged).length;
  const want = useSetWantOnTV();
  // Like the other toggles: mark what isn't marked yet, or unmark all once all are.
  const wantable = selected.filter(canWant);
  const notWanted = wantable.filter((a) => !a.wantOnTv);
  const wantTargets = notWanted.length ? notWanted : wantable;
  const membership = useSetVigoSlideshowMembership();
  const favourite = useSetFavourite();
  // Each button adds what isn't in yet, or removes everything once all are in.
  const joinable = selected.filter(canJoinVigoSlideshow);
  const notInVigo = joinable.filter((a) => !hasTag(a, VIGO_SLIDESHOW));
  const vigoTargets = notInVigo.length ? notInVigo : joinable;
  const favable = selected.filter(canFavourite);
  const notFav = favable.filter((a) => !hasTag(a, FAVOURITE));
  const favTargets = notFav.length ? notFav : favable;

  return (
    <div
      role="toolbar"
      aria-label="Selection"
      className="sticky bottom-[max(0.75rem,env(safe-area-inset-bottom))] z-20 mt-8 rounded-2xl border border-border/70 bg-popover/95 p-3 shadow-[0_12px_40px_-12px_rgb(0_0_0/0.35)] backdrop-blur-xl animate-in fade-in slide-in-from-bottom-4"
    >
      <div className="flex flex-wrap items-center gap-2">
        <p className="min-w-0 flex-1 basis-40 px-1 text-[0.9375rem] font-medium" aria-live="polite">
          {selected.length} selected
          {skipped > 0 && (
            <span className="block text-xs font-normal text-muted-foreground">
              {skipped} can't be deleted (Art Store or already deleting)
            </span>
          )}
        </p>
        <Button variant="ghost" onClick={onSelectAll} disabled={selected.length === selectableCount}>
          Select all
        </Button>
        <Button variant="ghost" onClick={onClear} disabled={!selected.length}>
          Clear
        </Button>
        <Button variant="ghost" size="icon" onClick={onCancel} aria-label="Cancel selecting">
          <X />
        </Button>
      </div>
      <div className="mt-2 flex flex-wrap gap-2 border-t border-border/70 pt-3">
        <Button
          variant="outline"
          className="flex-1"
          disabled={!wantTargets.length || want.isPending}
          title="Marks them for the TV, or takes them off. The next sync does it."
          onClick={() => {
            const on = notWanted.length > 0;
            want.mutate(
              { ids: wantTargets.map((a) => a.id), want: on },
              { onSuccess: (results) => batchToast(on ? "Marked for the TV:" : "Taking off the TV:", "artwork", results, name) },
            );
          }}
        >
          {want.isPending ? <LoaderCircle className="animate-spin" /> : notWanted.length || !wantable.length ? <Tv /> : <CloudOff />}
          {notWanted.length || !wantable.length ? "Keep on the TV" : "Take off the TV"}
          {wantTargets.length > 0 && <span className="tabular-nums opacity-60">{wantTargets.length}</span>}
        </Button>
        <Button
          variant="outline"
          className="flex-1"
          disabled={!vigoTargets.length || membership.isPending}
          onClick={() => {
            const included = notInVigo.length > 0;
            membership.mutate(
              { ids: vigoTargets.map((a) => a.id), included },
              { onSuccess: (results) => batchToast(included ? "Added to vigo slideshow:" : "Removed from vigo slideshow:", "artwork", results, name) },
            );
          }}
        >
          {membership.isPending ? <LoaderCircle className="animate-spin" /> : <SlideshowIcon />}
          {notInVigo.length || !joinable.length ? "Add to vigo slideshow" : "Remove from vigo slideshow"}
          {vigoTargets.length > 0 && <span className="tabular-nums opacity-60">{vigoTargets.length}</span>}
        </Button>
        <Button
          variant="outline"
          className="flex-1"
          disabled={!favTargets.length || favourite.isPending}
          title="The TV takes only Art Store art into Favourites, which its native slideshow can play."
          onClick={() => {
            const fav = notFav.length > 0;
            favourite.mutate(
              { ids: favTargets.map((a) => a.id), favourite: fav },
              { onSuccess: (results) => batchToast(fav ? "Added to Favourites:" : "Removed from Favourites:", "artwork", results, name) },
            );
          }}
        >
          {favourite.isPending ? <LoaderCircle className="animate-spin" /> : <Heart />}
          {notFav.length || !favable.length ? "Add to Favourites" : "Remove from Favourites"}
          {favTargets.length > 0 && <span className="tabular-nums opacity-60">{favTargets.length}</span>}
        </Button>
      </div>
      <div className="mt-2 flex flex-wrap gap-2">
        <Button
          variant="outline"
          className="flex-1"
          disabled={!refreshable.length || refresh.isPending}
          title="Downloads these thumbnails from the TV again. vigo keeps the TV's thumbnail and doesn't re-download it unless asked."
          onClick={() =>
            refresh.mutate(
              refreshable.map((a) => a.id),
              { onSuccess: (results) => batchToast("Refreshed", "thumbnail", results, name) },
            )
          }
        >
          {refresh.isPending ? <LoaderCircle className="animate-spin" /> : <ImageDown />}
          Refresh thumbnail{refreshable.length === 1 ? "" : "s"}
          {refreshable.length > 0 && <span className="tabular-nums opacity-60">{refreshable.length}</span>}
        </Button>
        <AlertDialog>
          <AlertDialogTrigger asChild>
            <Button variant="destructive-outline" className="flex-1" disabled={!deletable.length || del.isPending}>
              {del.isPending ? <LoaderCircle className="animate-spin" /> : <Trash2 />}
              Delete
              {deletable.length > 0 && <span className="tabular-nums opacity-70">{deletable.length}</span>}
            </Button>
          </AlertDialogTrigger>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>
                Delete {deletable.length} artwork{deletable.length === 1 ? "" : "s"}?
              </AlertDialogTitle>
              <AlertDialogDescription asChild>
                <div className="grid gap-2">
                  {managedDeletes > 0 && (
                    <p>
                      vigo deletes its copies, and removes them from the TV on the next sync. Files in your folders aren't touched and
                      aren't imported again.
                    </p>
                  )}
                  {managedDeletes < deletable.length && <p>Uploads made elsewhere, which vigo has no copy of, are removed from the TV.</p>}
                  <p>This can't be undone.</p>
                  {skipped > 0 && <p>{skipped} selected item{skipped === 1 ? " is" : "s are"} skipped: Art Store art can't be deleted.</p>}
                </div>
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel>Keep</AlertDialogCancel>
              <AlertDialogAction
                onClick={() =>
                  del.mutate(
                    deletable.map((a) => a.id),
                    {
                      onSuccess: (results) => {
                        batchToast("Deleted", "artwork", results, name);
                        onDone();
                      },
                    },
                  )
                }
              >
                Delete {deletable.length}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </div>
    </div>
  );
}
