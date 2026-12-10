import { useCallback, useState } from "react";

import type { Source } from "@/gen/vigo/core/v1/library_pb";

const KEY = "vigo.gallery.source";

function load(): string {
  try {
    return localStorage.getItem(KEY) ?? "";
  } catch {
    // Storage can be unavailable (private mode, blocked); the default is fine.
    return "";
  }
}

/**
 * The source the gallery shows, remembered per device. One at a time; a
 * remembered source that is no longer enabled falls back to the first.
 */
export function useSourceChoice(sources: readonly Source[]) {
  const [chosen, setChosen] = useState(load);
  const sourceId = sources.some((s) => s.id === chosen) ? chosen : (sources[0]?.id ?? "");
  const choose = useCallback((id: string) => {
    setChosen(id);
    try {
      localStorage.setItem(KEY, id);
    } catch {
      // Not remembering the choice is acceptable.
    }
  }, []);
  return { sourceId, choose };
}
