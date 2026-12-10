import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { SyncState } from "@/gen/vigo/core/v1/library_pb";
import { renderApp } from "@/test/render";

type Backend = ReturnType<typeof renderApp>["backend"];

/** Three synced uploads in the slideshow, returned with their names. */
function seed(b: Backend) {
  const picked = b.library.artworks.filter((a) => a.syncState === SyncState.IN_SYNC && a.sources.length).slice(0, 3);
  b.library.setVigoSlideshowMembership(
    picked.map((a) => a.id),
    true,
  );
  return picked.map((a) => ({ id: a.id, name: a.sources[0].path.split("/").at(-1)! }));
}

const order = () =>
  within(screen.getByRole("list", { name: "Play order" }))
    .getAllByRole("listitem")
    .map((li) => li.getAttribute("data-artwork-id"));

async function open(b?: (b: Backend) => void) {
  const r = renderApp("/gallery/slideshow");
  b?.(r.backend);
  return r;
}

describe("vigo slideshow order", () => {
  it("shows an empty state with the way to add artworks", async () => {
    await open();
    expect(await screen.findByText("No artworks yet")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open the Gallery" })).toHaveAttribute("href", "/gallery");
  });

  it("reorders and removes in a draft, and saves it in one step", async () => {
    let arts: { id: string; name: string }[] = [];
    const { user, backend } = await open((b) => (arts = seed(b)));
    const [a, b, c] = arts;
    await waitFor(() => expect(order()).toEqual([a.id, b.id, c.id]));
    expect(screen.queryByRole("toolbar", { name: "Unsaved changes" })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: `Move ${c.name} up` }));
    await user.click(screen.getByRole("button", { name: `Remove ${a.name}` }));
    expect(order()).toEqual([c.id, b.id]);
    // Nothing is stored until Save.
    expect(backend.library.listVigoSlideshow().map((x) => x.id)).toEqual([a.id, b.id, c.id]);

    await user.click(within(screen.getByRole("toolbar", { name: "Unsaved changes" })).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(backend.library.listVigoSlideshow().map((x) => x.id)).toEqual([c.id, b.id]));
    expect(backend.library.artworks.find((x) => x.id === c.id)?.vigoSlideshowPosition).toBe(1);
    expect(backend.library.artworks.find((x) => x.id === a.id)?.vigoSlideshowPosition).toBe(0);
    await waitFor(() => expect(screen.queryByRole("toolbar", { name: "Unsaved changes" })).not.toBeInTheDocument());
    expect(await screen.findByText("Saved vigo slideshow")).toBeInTheDocument();
  });

  it("discards the draft", async () => {
    let arts: { id: string; name: string }[] = [];
    const { user } = await open((b) => (arts = seed(b)));
    await waitFor(() => expect(order()).toHaveLength(3));
    await user.click(screen.getByRole("button", { name: `Move ${arts[0].name} down` }));
    expect(order()[0]).toBe(arts[1].id);
    await user.click(screen.getByRole("button", { name: "Discard" }));
    expect(order()).toEqual(arts.map((x) => x.id));
  });

  it("refuses to save over a change made elsewhere, and shows the current order", async () => {
    let arts: { id: string; name: string }[] = [];
    const { user, backend } = await open((b) => (arts = seed(b)));
    await waitFor(() => expect(order()).toHaveLength(3));
    await user.click(screen.getByRole("button", { name: `Move ${arts[2].name} up` }));

    // Another tab deletes one meanwhile.
    backend.library.deleteArtwork(arts[0].id);
    await waitFor(() => expect(backend.library.listVigoSlideshow()).toHaveLength(2));

    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("vigo slideshow changed elsewhere")).toBeInTheDocument();
    await waitFor(() => expect(order()).toEqual([arts[1].id, arts[2].id]));
    expect(backend.library.listVigoSlideshow().map((x) => x.id)).toEqual([arts[1].id, arts[2].id]);
  });

  it("is linked from the Gallery", async () => {
    const { user } = renderApp("/gallery");
    await user.click(await screen.findByRole("link", { name: "vigo slideshow order" }));
    expect(await screen.findByRole("heading", { name: "vigo slideshow", level: 1 })).toBeInTheDocument();
  });
});
