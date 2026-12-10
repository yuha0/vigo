import { useId } from "react";
import { Link } from "react-router";

import { Card, CardContent } from "@/components/ui/card";
import { Segmented } from "@/components/ui/segmented";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { NativeSlideshowSource, SlideshowKind, type Slideshow, type Status } from "@/gen/vigo/core/v1/core_pb";
import { useUpdateSlideshow, type SlideshowRequest } from "@/lib/queries";
import { intervalLabel, slideshowSummary, sourceLabel } from "@/lib/slideshow";
import type { TvState } from "@/lib/tv-state";

// On phones the card is too narrow for the full names; "slideshow" is then
// left to screen readers, under the section's "Slideshow" heading.
const named = (name: string) => (
  <span>
    {name} <span className="max-sm:sr-only">slideshow</span>
  </span>
);

const kinds = [
  { value: String(SlideshowKind.OFF), label: "Off" },
  { value: String(SlideshowKind.NATIVE), label: named("Native") },
  { value: String(SlideshowKind.VIGO), label: named("vigo") },
];

/** The interval to start a slideshow with: its last one, else an hour, else the first offered. */
function startInterval(current: number, options: number[]): number {
  if (current > 0) return current;
  return options.includes(60) ? 60 : (options[0] ?? 60);
}

/** The request that starts the slideshow of a kind, keeping its last settings. */
function requestFor(kind: SlideshowKind, s: Slideshow): SlideshowRequest {
  if (kind === SlideshowKind.NATIVE) {
    const n = s.native;
    return {
      kind,
      intervalMinutes: startInterval(n?.intervalMinutes ?? 0, n?.intervalOptions ?? []),
      shuffle: n?.shuffle ?? false,
      source: n?.source || NativeSlideshowSource.MY_PHOTOS,
    };
  }
  if (kind === SlideshowKind.VIGO) {
    const v = s.vigo;
    return { kind, intervalMinutes: startInterval(v?.intervalMinutes ?? 0, v?.intervalOptions ?? []), shuffle: v?.shuffle ?? false };
  }
  return { kind: SlideshowKind.OFF };
}

function Row({ label, labelId, children }: { label: string; labelId?: string; children: React.ReactNode }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-3">
      <p id={labelId} className="min-w-0 flex-1 basis-40 text-[0.9375rem] font-medium">
        {label}
      </p>
      {children}
    </div>
  );
}

function IntervalSelect({
  minutes,
  options,
  disabled,
  onChange,
}: {
  minutes: number;
  options: number[];
  disabled: boolean;
  onChange: (m: number) => void;
}) {
  const labelId = useId();
  // An interval the TV reports but vigo doesn't offer is still shown.
  const all = [...new Set([...options, ...(minutes > 0 ? [minutes] : [])])].sort((a, b) => a - b);
  return (
    <Row label="Change artwork every" labelId={labelId}>
      <Select value={String(minutes)} disabled={disabled} onValueChange={(v) => onChange(Number(v))}>
        <SelectTrigger className="w-auto gap-2 px-3.5" aria-labelledby={labelId}>
          <SelectValue>{intervalLabel(minutes)}</SelectValue>
        </SelectTrigger>
        <SelectContent align="end" className="w-auto min-w-44">
          {all.map((m) => (
            <SelectItem key={m} value={String(m)}>
              {intervalLabel(m)}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </Row>
  );
}

function OrderRow({ shuffle, disabled, onChange }: { shuffle: boolean; disabled: boolean; onChange: (shuffle: boolean) => void }) {
  return (
    <Row label="Order">
      <Segmented
        className="w-auto"
        aria-label="Order"
        value={shuffle ? "shuffle" : "in-order"}
        disabled={disabled}
        onValueChange={(v) => onChange(v === "shuffle")}
        options={[
          { value: "in-order", label: "In order" },
          { value: "shuffle", label: "Shuffle" },
        ]}
      />
    </Row>
  );
}

/**
 * At most one slideshow runs: the TV's own (native), over My Photos or
 * Favourites, or vigo's, over the artworks picked in the Gallery. What is
 * shown here is what Status reports, so it is never a second opinion.
 */
export function SlideshowCard({ status, state }: { status: Status | null; state: TvState }) {
  const update = useUpdateSlideshow();
  const slideshow = status?.slideshow;
  const kind = slideshow?.kind ?? SlideshowKind.UNSPECIFIED;
  const disabled = !state.controllable || !slideshow || update.isPending;
  const summary = slideshowSummary(slideshow);
  const native = slideshow?.native;
  const vigo = slideshow?.vigo;

  return (
    <Card>
      <CardContent className="grid gap-5">
        <Segmented
          className="w-full"
          aria-label="Slideshow"
          value={kind === SlideshowKind.UNSPECIFIED ? "" : String(kind)}
          disabled={disabled}
          onValueChange={(v) => slideshow && update.mutate(requestFor(Number(v) as SlideshowKind, slideshow))}
          options={kinds}
        />

        {kind === SlideshowKind.NATIVE && native && (
          <>
            <SourceRow
              source={native.source}
              disabled={disabled}
              onChange={(source) => update.mutate({ ...requestFor(SlideshowKind.NATIVE, slideshow!), source })}
            />
            <IntervalSelect
              minutes={native.intervalMinutes}
              options={native.intervalOptions}
              disabled={disabled}
              onChange={(intervalMinutes) => update.mutate({ ...requestFor(SlideshowKind.NATIVE, slideshow!), intervalMinutes })}
            />
            <OrderRow
              shuffle={native.shuffle}
              disabled={disabled}
              onChange={(shuffle) => update.mutate({ ...requestFor(SlideshowKind.NATIVE, slideshow!), shuffle })}
            />
          </>
        )}

        {kind === SlideshowKind.VIGO && vigo && (
          <>
            <IntervalSelect
              minutes={vigo.intervalMinutes}
              options={vigo.intervalOptions}
              disabled={disabled}
              onChange={(intervalMinutes) => update.mutate({ ...requestFor(SlideshowKind.VIGO, slideshow!), intervalMinutes })}
            />
            <OrderRow
              shuffle={vigo.shuffle}
              disabled={disabled}
              onChange={(shuffle) => update.mutate({ ...requestFor(SlideshowKind.VIGO, slideshow!), shuffle })}
            />
          </>
        )}

        <div className="grid gap-1.5 border-t border-border/70 pt-5 text-sm text-muted-foreground" aria-live="polite">
          {!state.controllable ? (
            <p>Available once the TV is connected.</p>
          ) : kind === SlideshowKind.NATIVE ? (
            <>
              {summary && <p className="font-medium text-foreground">{summary.detail}</p>}
              <p>
                The TV changes the artwork by itself.{" "}
                {native?.source === NativeSlideshowSource.FAVOURITES
                  ? "Favourites take only Art Store art; mark it with the heart in the "
                  : "My Photos holds every upload, including everything vigo syncs. To play a subset, use vigo slideshow, or Favourites for Art Store art in the "}
                <Link to="/gallery" className="underline underline-offset-2">
                  Gallery
                </Link>
                .
              </p>
            </>
          ) : kind === SlideshowKind.VIGO ? (
            <>
              {summary && <p className="font-medium text-foreground">{summary.detail}</p>}
              <p>
                vigo changes the artwork while the TV shows art, and waits while it is off or showing TV. Add artworks in the Gallery, and{" "}
                <Link to="/gallery/slideshow" className="underline underline-offset-2">
                  set their order
                </Link>
                .
              </p>
              {vigo?.artworkCount === 0 && <p className="text-warning-foreground">No artworks yet: nothing changes until you add some.</p>}
            </>
          ) : (
            <p>Native slideshow: the TV plays My Photos or Favourites. vigo slideshow: vigo plays the artworks you pick, uploads and Art Store alike.</p>
          )}
        </div>
      </CardContent>
    </Card>
  );
}

function SourceRow({ source, disabled, onChange }: { source: NativeSlideshowSource; disabled: boolean; onChange: (s: NativeSlideshowSource) => void }) {
  const labelId = useId();
  return (
    <Row label="Play" labelId={labelId}>
      <Select value={String(source || NativeSlideshowSource.MY_PHOTOS)} disabled={disabled} onValueChange={(v) => onChange(Number(v))}>
        <SelectTrigger className="w-auto gap-2 px-3.5" aria-labelledby={labelId}>
          <SelectValue>{sourceLabel(source)}</SelectValue>
        </SelectTrigger>
        <SelectContent align="end" className="w-auto min-w-44">
          {[NativeSlideshowSource.MY_PHOTOS, NativeSlideshowSource.FAVOURITES].map((s) => (
            <SelectItem key={s} value={String(s)}>
              {sourceLabel(s)}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </Row>
  );
}
