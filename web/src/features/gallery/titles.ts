/** vigo-core's limit (internal/library/store.go checkTitle). */
export const MAX_TITLE = 120;

/** The title a file suggests: its name without the extension. */
export function titleFromFileName(name: string): string {
  return name
    .replace(/\.[^.]+$/, "")
    .trim()
    .slice(0, MAX_TITLE);
}

/** Title problems the browser can see: too long, or the same as another photo's in the batch. */
export function titleErrors(items: { key: string; title: string }[]): Map<string, string> {
  const out = new Map<string, string>();
  const seen = new Map<string, string>();
  for (const i of items) {
    const t = i.title.trim();
    if (!t) continue;
    if (t.length > MAX_TITLE) {
      out.set(i.key, `Keep it to ${MAX_TITLE} characters.`);
      continue;
    }
    // eslint-disable-next-line no-control-regex
    if (/[\u0000-\u001f\u007f]/.test(t)) {
      out.set(i.key, "Titles can't contain control characters.");
      continue;
    }
    const k = t.toLocaleLowerCase();
    const first = seen.get(k);
    if (first) {
      out.set(i.key, "Another photo here has this title.");
      out.set(first, "Another photo here has this title.");
    } else seen.set(k, i.key);
  }
  return out;
}
