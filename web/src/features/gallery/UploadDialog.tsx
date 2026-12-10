import { Code, ConnectError } from "@connectrpc/connect";
import { Check, CircleAlert, Copy, Crop, ImagePlus, LoaderCircle, Save, X } from "lucide-react";
import { useEffect, useId, useRef, useState, type DragEvent } from "react";
import { toast } from "sonner";

import { ArtImage } from "@/components/ArtImage";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Progress } from "@/components/ui/progress";
import { ImportStagedConflictSchema, LibraryService, type LibraryArtwork, type Rect, type StagedPhoto } from "@/gen/vigo/core/v1/library_pb";
import { CropDialog } from "@/features/gallery/CropEditor";
import { useImportStaged } from "@/features/gallery/library-queries";
import { artworkName } from "@/features/gallery/tags";
import { titleErrors, titleFromFileName } from "@/features/gallery/titles";
import { sha256Hex } from "@/lib/art-api";
import { useArtApi, useClient } from "@/lib/backend";
import { describeError } from "@/lib/errors";
import { prepareForUpload } from "@/lib/heic";
import { cn } from "@/lib/utils";

type Item = {
  key: string;
  fileName: string;
  status: "reading" | "uploading" | "staged" | "existing" | "error";
  progress: number;
  hash?: string;
  staged?: StagedPhoto;
  /** Already in vigo: greyed out and not imported. */
  existing?: LibraryArtwork;
  /** The same photo earlier in this batch. */
  sameAs?: string;
  title: string;
  crop?: Rect;
  error?: string;
  titleError?: string;
};

let seq = 0;

export function UploadDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-3xl">{open && <UploadFlow onDone={() => onOpenChange(false)} />}</DialogContent>
    </Dialog>
  );
}

/**
 * Photos are staged on vigo-core first; nothing is stored in vigo until Save.
 * Content vigo already has is found by its hash before it is sent, and greyed
 * out. Closing discards what was staged and not saved.
 */
function UploadFlow({ onDone }: { onDone: () => void }) {
  const art = useArtApi();
  const client = useClient(LibraryService);
  const importStaged = useImportStaged();
  const [items, setItems] = useState<Item[]>([]);
  const [dragging, setDragging] = useState(false);
  const [cropKey, setCropKey] = useState<string | null>(null);
  const [formError, setFormError] = useState("");
  const abort = useRef(new AbortController());
  const queue = useRef(Promise.resolve());
  // Staged and not imported; discarded when the dialog goes.
  const pendingStaged = useRef(new Set<string>());
  const inputId = useId();

  useEffect(() => {
    const ctrl = abort.current;
    const staged = pendingStaged.current;
    return () => {
      ctrl.abort();
      if (staged.size) void client.discardStaged({ stagingIds: [...staged] }).catch(() => {});
    };
  }, [client]);

  const patch = (key: string, p: Partial<Item>) => setItems((cur) => cur.map((i) => (i.key === key ? { ...i, ...p } : i)));

  const readFailed = (key: string, err: unknown) => {
    if (abort.current.signal.aborted) return;
    const browser = err instanceof Error && !(err instanceof ConnectError);
    const d = browser ? null : describeError(err, { action: "Upload" });
    patch(key, {
      status: "error",
      error: browser ? "This browser couldn't read the photo. Try exporting it as JPEG." : [d?.title, d?.description].filter(Boolean).join(". "),
    });
  };

  // One batch at a time, in order: read and hash, ask vigo which it has, then send the rest.
  const process = async (batch: { key: string; file: File }[]) => {
    const signal = abort.current.signal;
    const ready: { key: string; file: File; hash: string }[] = [];
    for (const { key, file } of batch) {
      try {
        const prepared = await prepareForUpload(file);
        ready.push({ key, file: prepared, hash: await sha256Hex(prepared) });
        patch(key, { hash: ready[ready.length - 1].hash });
      } catch (err) {
        readFailed(key, err);
      }
    }
    if (signal.aborted || !ready.length) return;
    const existing = await client.checkImports({ sha256: ready.map((r) => r.hash) }, { signal }).then(
      (r) => r.existing,
      (err: unknown) => {
        for (const r of ready) readFailed(r.key, err);
        return null;
      },
    );
    if (!existing) return;
    for (const r of ready) {
      if (signal.aborted) return;
      const have = existing[r.hash];
      if (have) {
        patch(r.key, { status: "existing", existing: have });
        continue;
      }
      try {
        patch(r.key, { status: "uploading", progress: 0 });
        const staged = await art.stage(r.file, r.hash, { signal, onProgress: (p) => patch(r.key, { progress: p }) });
        if (staged.existing) {
          patch(r.key, { status: "existing", existing: staged.existing });
          continue;
        }
        pendingStaged.current.add(staged.stagingId);
        patch(r.key, { status: "staged", staged, progress: 1 });
      } catch (err) {
        readFailed(r.key, err);
      }
    }
  };

  const add = (files: FileList | File[] | null) => {
    if (!files?.length) return;
    const batch = [...files].map((file) => ({ key: `u${seq++}`, file }));
    setItems((cur) => [
      ...cur,
      ...batch.map(({ key, file }) => ({ key, fileName: file.name, status: "reading" as const, progress: 0, title: titleFromFileName(file.name) })),
    ]);
    queue.current = queue.current.then(() => process(batch));
  };

  const remove = (i: Item) => {
    setItems((cur) => cur.filter((x) => x.key !== i.key));
    if (i.staged?.stagingId && pendingStaged.current.delete(i.staged.stagingId)) {
      void client.discardStaged({ stagingIds: [i.staged.stagingId] }).catch(() => {});
    }
  };

  // The second copy of a photo in one batch is a duplicate too.
  const firstByHash = new Map<string, string>();
  const shown = items.map((i) => {
    if (!i.hash || i.status === "error") return i;
    const first = firstByHash.get(i.hash);
    if (!first) {
      firstByHash.set(i.hash, i.key);
      return i;
    }
    return { ...i, sameAs: first };
  });
  const toImport = shown.filter((i) => i.status === "staged" && !i.sameAs);
  const busy = shown.some((i) => i.status === "reading" || i.status === "uploading");
  const localErrors = titleErrors(toImport);
  const errorOf = (i: Item) => localErrors.get(i.key) ?? i.titleError;
  const cropping = shown.find((i) => i.key === cropKey && i.staged);

  const save = () => {
    setFormError("");
    if (localErrors.size || !toImport.length) return;
    importStaged.mutate(
      toImport.map((i) => ({ stagingId: i.staged!.stagingId, title: i.title.trim(), crop: i.crop })),
      {
        onSuccess: (results) => {
          const failed = new Map(results.filter((r) => r.errorCode).map((r) => [r.stagingId, r]));
          for (const r of results) if (!r.errorCode) pendingStaged.current.delete(r.stagingId);
          const ok = results.length - failed.size;
          if (!failed.size) {
            toast.success(ok === 1 ? "Photo added to vigo" : `${ok} photos added to vigo`, {
              description: "Turn on “Keep on the TV” and sync to show them on the TV.",
            });
            onDone();
            return;
          }
          // Keep the failures on screen, with their reason.
          setItems((cur) =>
            cur.flatMap((i) => {
              const r = i.staged && results.find((x) => x.stagingId === i.staged!.stagingId);
              if (!r) return [i];
              const f = failed.get(r.stagingId);
              return f ? [{ ...i, status: "error" as const, error: f.errorMessage || f.errorCode }] : [];
            }),
          );
          if (ok) toast.success(ok === 1 ? "1 photo added to vigo" : `${ok} photos added to vigo`);
        },
        onError: (err) => {
          const ce = ConnectError.from(err);
          const conflict = ce.code === Code.AlreadyExists ? ce.findDetails(ImportStagedConflictSchema)[0] : undefined;
          if (conflict) {
            const ids = new Set(conflict.stagingIds);
            setItems((cur) => cur.map((i) => (i.staged && ids.has(i.staged.stagingId) ? { ...i, titleError: "This title is already used in vigo." } : i)));
            setFormError("Some titles are already used. Change them and save again. Nothing was saved.");
            return;
          }
          const d = describeError(err, { action: "Save the photos" });
          setFormError([d?.title, d?.description].filter(Boolean).join(". ") || "Couldn't save the photos.");
        },
      },
    );
  };

  const onDrop = (e: DragEvent) => {
    e.preventDefault();
    setDragging(false);
    add(e.dataTransfer.files);
  };

  return (
    <>
      <DialogHeader>
        <DialogTitle>Add photos</DialogTitle>
        <DialogDescription>
          Give each photo a title if you like, then save them to vigo. Nothing goes to the TV until you choose “Keep on the TV” and sync.
        </DialogDescription>
      </DialogHeader>

      <label
        htmlFor={inputId}
        onDragOver={(e) => {
          e.preventDefault();
          setDragging(true);
        }}
        onDragLeave={() => setDragging(false)}
        onDrop={onDrop}
        className={cn(
          "flex cursor-pointer flex-col items-center justify-center gap-2 rounded-2xl border-2 border-dashed border-border bg-muted/40 px-6 text-center transition-colors hover:bg-muted",
          items.length ? "min-h-16 py-3" : "min-h-36 py-6",
          dragging && "border-brass bg-accent",
          importStaged.isPending && "pointer-events-none opacity-50",
        )}
      >
        <ImagePlus className="size-7 text-muted-foreground" strokeWidth={1.5} />
        <span className="font-medium">{items.length ? "Add more photos" : "Choose photos"}</span>
        {!items.length && <span className="text-sm text-muted-foreground">JPEG, PNG or HEIC. HEIC is converted to JPEG on this device.</span>}
        <input
          id={inputId}
          type="file"
          accept="image/*"
          multiple
          className="sr-only"
          aria-label="Photos to upload"
          disabled={importStaged.isPending}
          onChange={(e) => {
            add(e.target.files);
            e.target.value = "";
          }}
        />
      </label>

      {shown.length > 0 && (
        <ul className="grid max-h-[50dvh] grid-cols-1 gap-x-4 gap-y-5 overflow-y-auto p-1 sm:grid-cols-2" aria-label="Photos">
          {shown.map((i) => (
            <PhotoCard
              key={i.key}
              item={i}
              sameAsName={i.sameAs ? shown.find((x) => x.key === i.sameAs)?.fileName : undefined}
              titleError={errorOf(i)}
              disabled={importStaged.isPending}
              onTitle={(title) => patch(i.key, { title, titleError: undefined })}
              onCrop={() => setCropKey(i.key)}
              onRemove={() => remove(i)}
            />
          ))}
        </ul>
      )}

      {formError && (
        <p role="alert" className="flex gap-2 text-sm text-destructive">
          <CircleAlert className="mt-0.5 size-4 shrink-0" />
          {formError}
        </p>
      )}

      <DialogFooter>
        <Button variant="ghost" onClick={onDone}>
          Cancel
        </Button>
        <Button onClick={save} disabled={busy || !toImport.length || localErrors.size > 0 || importStaged.isPending}>
          {importStaged.isPending || busy ? <LoaderCircle className="animate-spin" /> : <Save />}
          {toImport.length > 1 ? `Save ${toImport.length} photos` : "Save"}
        </Button>
      </DialogFooter>

      <CropDialog
        image={cropping?.staged ? { url: art.stagedImageUrl(cropping.staged.stagingId), width: cropping.staged.width, height: cropping.staged.height, alt: cropping.fileName } : null}
        note="The crop is applied when you save."
        saveLabel="Use this crop"
        onOpenChange={(o) => !o && setCropKey(null)}
        onSave={(rect) => {
          if (cropping) patch(cropping.key, { crop: rect });
          setCropKey(null);
        }}
      />
    </>
  );
}

/** Where a crop sits on a preview shown with object-contain in a 16:9 box. */
function cropOutline(crop: Rect, w: number, h: number) {
  const r = w / h;
  const sx = Math.min(r / (16 / 9), 1);
  const sy = Math.min(16 / 9 / r, 1);
  const pct = (v: number) => `${v * 100}%`;
  return {
    left: pct((1 - sx) / 2 + (crop.x / w) * sx),
    top: pct((1 - sy) / 2 + (crop.y / h) * sy),
    width: pct((crop.width / w) * sx),
    height: pct((crop.height / h) * sy),
  };
}

function PhotoCard({
  item: i,
  sameAsName,
  titleError,
  disabled,
  onTitle,
  onCrop,
  onRemove,
}: {
  item: Item;
  sameAsName?: string;
  titleError?: string;
  disabled: boolean;
  onTitle: (title: string) => void;
  onCrop: () => void;
  onRemove: () => void;
}) {
  const art = useArtApi();
  const inputId = useId();
  const duplicate = i.status === "existing" || !!i.sameAs;
  const src = i.existing ? art.thumbnailUrl(i.existing.id) : i.staged ? art.stagedImageUrl(i.staged.stagingId) : undefined;
  const w = i.staged?.width ?? 16;
  const h = i.staged?.height ?? 9;
  const crop = i.crop;

  return (
    <li className={cn("grid content-start gap-2", duplicate && "opacity-50 grayscale")} data-status={duplicate ? "duplicate" : i.status} aria-label={i.fileName}>
      <div className="relative overflow-hidden rounded-xl bg-neutral-900">
        {src ? (
          <ArtImage src={src} alt="" className="aspect-video w-full" imgClassName="object-contain" />
        ) : (
          <div className="flex aspect-video items-center justify-center text-white/70">
            {i.status === "error" ? <CircleAlert className="size-6 text-destructive" /> : <LoaderCircle className="size-6 animate-spin" />}
          </div>
        )}
        {crop && i.staged && (
          // The kept part, outlined on the preview.
          <span
            aria-hidden="true"
            className="pointer-events-none absolute border-2 border-white shadow-[0_0_0_9999px_rgb(0_0_0/0.45)]"
            style={cropOutline(crop, w, h)}
          />
        )}
        <span className="absolute top-2 right-2 flex gap-1">
          {i.status === "staged" && !i.sameAs && (
            <button
              type="button"
              onClick={onCrop}
              disabled={disabled}
              aria-label={`Crop ${i.fileName}`}
              className="flex size-9 items-center justify-center rounded-full bg-black/55 text-white backdrop-blur-md hover:bg-black/70"
            >
              <Crop className="size-4" />
            </button>
          )}
          <button
            type="button"
            onClick={onRemove}
            disabled={disabled}
            aria-label={`Remove ${i.fileName}`}
            className="flex size-9 items-center justify-center rounded-full bg-black/55 text-white backdrop-blur-md hover:bg-black/70"
          >
            <X className="size-4" />
          </button>
        </span>
        {i.status === "uploading" && (
          <span className="absolute inset-x-3 bottom-3">
            <Progress value={Math.round(i.progress * 100)} aria-label={`Uploading ${i.fileName}`} className="bg-white/30" />
          </span>
        )}
        {i.status === "staged" && crop && (
          <span className="absolute bottom-2 left-2 inline-flex items-center gap-1 rounded-full bg-black/55 px-2 py-1 text-[0.6875rem] font-medium text-white">
            <Check className="size-3" /> Cropped
          </span>
        )}
      </div>

      {duplicate ? (
        <p className="flex items-start gap-1.5 text-sm text-muted-foreground">
          <Copy className="mt-0.5 size-3.5 shrink-0" />
          <span className="min-w-0">
            {i.existing ? (
              <>
                Already in vigo as <span className="font-medium text-foreground">{artworkName(i.existing)}</span>. It won't be added again.
              </>
            ) : (
              <>Same photo as {sameAsName ?? "another one here"}. It's added once.</>
            )}
          </span>
        </p>
      ) : i.status === "error" ? (
        <p className="text-sm text-destructive">
          <span className="block truncate font-medium">{i.fileName}</span>
          {i.error}
        </p>
      ) : (
        <div className="grid gap-1">
          <label htmlFor={inputId} className="sr-only">
            Title for {i.fileName}
          </label>
          <Input
            id={inputId}
            value={i.title}
            onChange={(e) => onTitle(e.target.value)}
            placeholder="No title"
            disabled={disabled}
            aria-invalid={!!titleError || undefined}
            aria-describedby={titleError ? `${inputId}-err` : undefined}
            enterKeyHint="next"
          />
          {titleError ? (
            <p id={`${inputId}-err`} className="text-xs text-destructive">
              {titleError}
            </p>
          ) : (
            <p className="truncate text-xs text-muted-foreground">
              {i.status === "reading" ? "Reading…" : i.status === "uploading" ? "Uploading…" : i.fileName}
            </p>
          )}
        </div>
      )}
    </li>
  );
}
