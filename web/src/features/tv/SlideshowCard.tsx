import { useId } from "react";

import { Card, CardContent } from "@/components/ui/card";
import { Segmented } from "@/components/ui/segmented";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import type { Status } from "@/gen/vigo/core/v1/core_pb";
import { useUpdateSlideshow } from "@/lib/queries";
import type { TvState } from "@/lib/tv-state";

const OFF = "0";

/** "3 minutes", "12 hours", "1 day", "1 week". */
function intervalLabel(minutes: number): string {
  const unit = (n: number, u: string) => `${n} ${u}${n === 1 ? "" : "s"}`;
  if (minutes % 10080 === 0) return unit(minutes / 10080, "week");
  if (minutes % 1440 === 0) return unit(minutes / 1440, "day");
  if (minutes % 60 === 0) return unit(minutes / 60, "hour");
  return unit(minutes, "minute");
}

/**
 * The TV's own slideshow over My Photos: the uploads, which include
 * everything vigo syncs. The TV changes artwork by itself; vigo only sets the
 * interval and order.
 */
export function SlideshowCard({ status, state }: { status: Status | null; state: TvState }) {
  const update = useUpdateSlideshow();
  const labelId = useId();
  const slideshow = status?.slideshow;
  const minutes = slideshow?.intervalMinutes ?? 0;
  const on = minutes > 0;
  const disabled = !state.controllable || !slideshow || update.isPending;
  // An interval the TV reports but vigo doesn't offer is still shown.
  const options = [...new Set([...(slideshow?.intervalOptions ?? []), ...(on ? [minutes] : [])])].sort((a, b) => a - b);

  return (
    <Card>
      <CardContent className="grid gap-5">
        <div className="flex items-center justify-between gap-x-4 gap-y-3">
          <div className="min-w-0 flex-1">
            <p id={labelId} className="text-[0.9375rem] font-medium">
              Change artwork every
            </p>
          </div>
          <Select
            value={String(minutes)}
            disabled={disabled}
            onValueChange={(v) => update.mutate({ intervalMinutes: Number(v), shuffle: slideshow?.shuffle ?? false })}
          >
            <SelectTrigger className="w-auto gap-2 px-3.5 whitespace-nowrap" aria-labelledby={labelId}>
              <SelectValue>{on ? intervalLabel(minutes) : "Off"}</SelectValue>
            </SelectTrigger>
            <SelectContent align="end" className="w-auto min-w-44">
              <SelectItem value={OFF}>Off</SelectItem>
              {options.map((m) => (
                <SelectItem key={m} value={String(m)}>
                  {intervalLabel(m)}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>

        <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-3">
          <p className="min-w-0 flex-1 basis-48 text-[0.9375rem] font-medium">Order</p>
          <Segmented
            className="w-auto"
            aria-label="Order"
            value={slideshow?.shuffle ? "shuffle" : "in-order"}
            disabled={disabled || !on}
            onValueChange={(v) => update.mutate({ intervalMinutes: minutes, shuffle: v === "shuffle" })}
            options={[
              { value: "in-order", label: "In order" },
              { value: "shuffle", label: "Shuffle" },
            ]}
          />
        </div>

        <p className="border-t border-border/70 pt-5 text-sm text-muted-foreground">
          {!state.controllable
            ? "Available once the TV is connected."
            : "The TV rotates through My Photos, the artworks uploaded to it, including everything vigo syncs."}
        </p>
      </CardContent>
    </Card>
  );
}
