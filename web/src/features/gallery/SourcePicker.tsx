import { Folder, ImageUp, Smartphone, Store } from "lucide-react";

import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import type { Source } from "@/gen/vigo/core/v1/library_pb";
import { ART_STORE, OTHER_TV, UPLOAD } from "@/features/gallery/tags";

function SourceIcon({ id, className }: { id: string; className?: string }) {
  const Icon = id === UPLOAD ? ImageUp : id === ART_STORE ? Store : id === OTHER_TV ? Smartphone : Folder;
  return <Icon className={className} strokeWidth={1.75} aria-hidden="true" />;
}

export function SourcePicker({ sources, value, onChange }: { sources: readonly Source[]; value: string; onChange: (id: string) => void }) {
  const current = sources.find((s) => s.id === value);
  return (
    <Select value={value} onValueChange={onChange} disabled={!sources.length}>
      <SelectTrigger className="h-12 w-full gap-2.5 sm:w-auto sm:min-w-72" aria-label="Source">
        <SelectValue placeholder="Loading sources…">
          {current && (
            <span className="flex min-w-0 items-center gap-2.5">
              <SourceIcon id={current.id} className="size-[1.125rem] shrink-0 text-brass" />
              <span className="truncate font-medium">{current.display}</span>
              <span className="text-muted-foreground tabular-nums">{current.artworkCount}</span>
            </span>
          )}
        </SelectValue>
      </SelectTrigger>
      <SelectContent align="start" className="min-w-72">
        {sources.map((s) => (
          <SelectItem key={s.id} value={s.id}>
            <span className="flex min-w-0 items-center gap-2.5">
              <SourceIcon id={s.id} className="size-4 shrink-0 text-muted-foreground" />
              <span className={s.kind === "file" ? "truncate font-mono text-[0.8125rem]" : "truncate"}>{s.display}</span>
              <span className="ml-auto pl-3 text-muted-foreground tabular-nums">{s.artworkCount}</span>
            </span>
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}
