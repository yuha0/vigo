import { CloudOff, HardDrive, LoaderCircle, RefreshCw, TriangleAlert } from "lucide-react";
import { useId, useState, type FormEvent } from "react";
import { toast } from "sonner";

import { ArtImage } from "@/components/ArtImage";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import type { LibraryArtwork, TVStorage } from "@/gen/vigo/core/v1/library_pb";
import { batchToast } from "@/features/gallery/batch";
import { useSetTVStorageLimit, useSetWantOnTV, useSyncTV, useTVStorage } from "@/features/gallery/library-queries";
import { artworkName, formatBytes } from "@/features/gallery/tags";
import { useArtApi } from "@/lib/backend";
import { cn } from "@/lib/utils";

/** The smallest limit vigo-core accepts (internal/library/tvsync.go). */
const MIN_LIMIT_BYTES = 100_000_000n;

/** Used and planned against the limit. vigo counts only its own uploads: the TV reports no free space. */
export function StorageMeter({ storage }: { storage: TVStorage }) {
  const limit = Number(storage.limitBytes) || 1;
  const used = Math.min(1, Number(storage.usedBytes) / limit);
  const planned = Math.min(1, Number(storage.plannedBytes) / limit);
  return (
    <div className="grid gap-2" data-testid="storage-meter">
      <div
        role="meter"
        aria-label="TV storage used by vigo"
        aria-valuemin={0}
        aria-valuemax={limit}
        aria-valuenow={Number(storage.usedBytes)}
        aria-valuetext={`${formatBytes(storage.usedBytes)} of ${formatBytes(storage.limitBytes)}`}
        className="relative h-2.5 overflow-hidden rounded-full bg-muted"
      >
        <span
          className={cn("absolute inset-y-0 left-0 rounded-full", storage.overLimit ? "bg-destructive/35" : "bg-brass/35")}
          style={{ width: `${planned * 100}%` }}
        />
        <span className={cn("absolute inset-y-0 left-0 rounded-full", storage.overLimit ? "bg-destructive" : "bg-brass")} style={{ width: `${used * 100}%` }} />
      </div>
      <p className="flex flex-wrap justify-between gap-x-4 gap-y-1 text-sm text-muted-foreground tabular-nums">
        <span>
          <span className="font-medium text-foreground">{formatBytes(storage.usedBytes)}</span> on the TV
          {storage.plannedBytes !== storage.usedBytes && <> · {formatBytes(storage.plannedBytes)} after the next sync</>}
        </span>
        <span>Limit {formatBytes(storage.limitBytes)}</span>
      </p>
    </div>
  );
}

/** The limit in GB, as people think of TV storage. */
export function LimitForm({ storage }: { storage: TVStorage }) {
  const set = useSetTVStorageLimit();
  const id = useId();
  const [draft, setDraft] = useState(() => (Number(storage.limitBytes) / 1e9).toString());
  const gb = Number(draft);
  const bytes = Number.isFinite(gb) ? BigInt(Math.round(gb * 1e9)) : 0n;
  const invalid = !draft.trim() || !Number.isFinite(gb) || bytes < MIN_LIMIT_BYTES;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (invalid) return;
    set.mutate(bytes, { onSuccess: (st) => toast.success(`TV storage limit set to ${formatBytes(st?.limitBytes ?? bytes)}`) });
  };
  return (
    <form onSubmit={submit} className="grid gap-2">
      <Label htmlFor={id}>Storage limit</Label>
      <div className="flex gap-2">
        <div className="relative min-w-0 flex-1">
          <Input
            id={id}
            inputMode="decimal"
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            aria-invalid={invalid || undefined}
            aria-describedby={`${id}-hint`}
            className="pr-12"
          />
          <span className="pointer-events-none absolute top-1/2 right-4 -translate-y-1/2 text-sm text-muted-foreground">GB</span>
        </div>
        <Button type="submit" variant="outline" disabled={invalid || set.isPending || bytes === storage.limitBytes}>
          {set.isPending && <LoaderCircle className="animate-spin" />}
          Save
        </Button>
      </div>
      <p id={`${id}-hint`} className={cn("text-sm", invalid ? "text-destructive" : "text-muted-foreground")}>
        {invalid
          ? "Enter at least 0.1 GB."
          : "The TV doesn't report its free space, so vigo stops uploading once its own uploads would pass this. Art Store art and uploads made elsewhere don't count."}
      </p>
    </form>
  );
}

function Row({ artwork: a, checked, onToggle }: { artwork: LibraryArtwork; checked: boolean; onToggle: () => void }) {
  const art = useArtApi();
  const name = artworkName(a);
  return (
    <li>
      <label className="flex min-h-14 cursor-pointer items-center gap-3 rounded-xl px-2 py-1.5 hover:bg-muted/60">
        <input type="checkbox" checked={checked} onChange={onToggle} className="size-5 shrink-0 accent-brass" aria-label={name} />
        <ArtImage src={art.thumbnailUrl(a.id)} alt="" className="aspect-video w-16 shrink-0 rounded-md bg-neutral-900" />
        <span className="min-w-0 flex-1">
          <span className="block truncate text-sm font-medium">{name}</span>
          <span className="block text-xs text-muted-foreground">
            {a.onTv ? (a.wantOnTv ? "On the TV" : "Leaving the TV on the next sync") : "Going to the TV on the next sync"}
          </span>
        </span>
        <span className="shrink-0 text-sm text-muted-foreground tabular-nums">{formatBytes(a.tvSizeBytes)}</span>
      </label>
    </li>
  );
}

/**
 * What vigo has on the TV or is about to send, largest first. Over the limit a
 * sync deletes but doesn't upload; this is where people make room.
 */
export function TvStorageDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-xl">{open && <StorageManager />}</DialogContent>
    </Dialog>
  );
}

function StorageManager() {
  const storage = useTVStorage();
  const want = useSetWantOnTV();
  const sync = useSyncTV();
  const [checked, setChecked] = useState<Set<string>>(new Set());
  const st = storage.data?.storage;
  const artworks = (storage.data?.artworks ?? []).filter((a) => a.wantOnTv);
  const name = (id: string) => {
    const a = artworks.find((x) => x.id === id);
    return a ? artworkName(a) : id;
  };
  const toggle = (id: string) =>
    setChecked((cur) => {
      const next = new Set(cur);
      if (!next.delete(id)) next.add(id);
      return next;
    });
  const freed = artworks.filter((a) => checked.has(a.id)).reduce((n, a) => n + a.tvSizeBytes, 0n);

  return (
    <>
      <DialogHeader>
        <DialogTitle>TV storage</DialogTitle>
        <DialogDescription>Artworks vigo keeps on the TV. Take some off to make room; they stay in vigo.</DialogDescription>
      </DialogHeader>

      {storage.isPending ? (
        <p className="py-8 text-center text-muted-foreground">
          <LoaderCircle className="mx-auto animate-spin" />
        </p>
      ) : storage.isError || !st ? (
        <p className="py-6 text-center text-muted-foreground">Couldn't load the TV storage.</p>
      ) : (
        <div className="grid gap-5">
          <StorageMeter storage={st} />
          {st.overLimit && (
            <p role="alert" className="flex gap-3 rounded-2xl bg-warning-surface px-4 py-3 text-sm text-warning-foreground ring-1 ring-warning/30">
              <TriangleAlert className="mt-0.5 size-4 shrink-0 text-warning" />
              <span>
                Over the limit by {formatBytes(st.plannedBytes - st.limitBytes)}. Syncs delete from the TV but don't upload until there's room.
                {freed > 0n && <> The selected free {formatBytes(freed)}.</>}
              </span>
            </p>
          )}
          {artworks.length ? (
            <ul className="-mx-2 grid max-h-[40dvh] gap-0.5 overflow-y-auto" aria-label="On the TV">
              {artworks.map((a) => (
                <Row key={a.id} artwork={a} checked={checked.has(a.id)} onToggle={() => toggle(a.id)} />
              ))}
            </ul>
          ) : (
            <p className="flex items-center gap-2 text-sm text-muted-foreground">
              <HardDrive className="size-4" /> vigo has nothing on the TV.
            </p>
          )}
          <details className="rounded-xl bg-muted/50 px-4 py-3">
            <summary className="cursor-pointer text-sm font-medium">Storage limit</summary>
            <div className="mt-3">
              <LimitForm key={String(st.limitBytes)} storage={st} />
            </div>
          </details>
        </div>
      )}

      <DialogFooter>
        <Button
          variant="outline"
          disabled={!checked.size || want.isPending}
          onClick={() =>
            want.mutate(
              { ids: [...checked], want: false },
              {
                onSuccess: (results) => {
                  batchToast("Taking off the TV:", "artwork", results, name);
                  setChecked(new Set());
                },
              },
            )
          }
        >
          {want.isPending ? <LoaderCircle className="animate-spin" /> : <CloudOff />}
          Take off the TV{checked.size > 0 && <span className="tabular-nums opacity-60">{checked.size}</span>}
        </Button>
        <Button
          disabled={sync.isPending}
          onClick={() =>
            sync.mutate(undefined, {
              onSuccess: (s) =>
                s?.overLimit
                  ? toast.warning("Still over the limit", { description: "The sync deletes from the TV but won't upload until there's room." })
                  : toast.success("Syncing with the TV"),
            })
          }
        >
          {sync.isPending ? <LoaderCircle className="animate-spin" /> : <RefreshCw />}
          Sync now
        </Button>
      </DialogFooter>
    </>
  );
}
