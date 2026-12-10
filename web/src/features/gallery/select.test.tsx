import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { ItemResultSchema } from "@/gen/vigo/core/v1/library_pb";
import { create } from "@bufbuild/protobuf";
import { seedName } from "@/lib/mock/library";
import { renderApp } from "@/test/render";

type Backend = ReturnType<typeof renderApp>["backend"];

const VIK = seedName("photos", "2024/iceland/vik-beach.jpg");
const SKOGAFOSS = seedName("photos", "2024/iceland/skogafoss.jpg");
const AURORA = "Aurora over Thingvellir";
const ALFAMA = seedName("photos", "2024/lisbon/alfama.jpg");
const WEDDING = seedName("photos", "scans/wedding-1988.jpg");

/** Opens the Gallery on a source, as if chosen there before. */
async function gallery(source: string, ...args: Parameters<typeof renderApp>) {
  localStorage.clear();
  localStorage.setItem("vigo.gallery.source", source);
  const r = renderApp(...args);
  await screen.findByRole("list", { name: "Artworks" });
  return r;
}

const bar = () => screen.getByRole("toolbar", { name: "Selection" });
const box = (name: string) => screen.getByRole("checkbox", { name });
const idOf = (b: Backend, name: string) => b.library.artworks.find((a) => a.displayName === name)!.id;

describe("Gallery select mode", () => {
  it("turns on and off, with Escape and Cancel", async () => {
    const { user } = await gallery("photos", "/gallery");
    await user.click(screen.getByRole("button", { name: "Select" }));
    expect(box(VIK)).toHaveAttribute("aria-checked", "false");
    expect(screen.queryByRole("button", { name: /^Details for/ })).not.toBeInTheDocument();

    await user.click(box(VIK));
    expect(box(VIK)).toHaveAttribute("aria-checked", "true");
    expect(bar()).toHaveTextContent("1 selected");

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("toolbar", { name: "Selection" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: VIK })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Select" }));
    expect(box(VIK)).toHaveAttribute("aria-checked", "false");
    await user.click(within(bar()).getByRole("button", { name: "Cancel selecting" }));
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
  });

  it("enters select mode with a long press on touch", async () => {
    await gallery("photos", "/gallery");
    const tile = screen.getByRole("button", { name: VIK });
    fireEvent.pointerDown(tile, { pointerType: "touch", clientX: 5, clientY: 5 });
    await act(() => new Promise((r) => setTimeout(r, 600)));
    fireEvent.pointerUp(tile, { pointerType: "touch" });
    fireEvent.click(tile);
    expect(box(VIK)).toHaveAttribute("aria-checked", "true");
    expect(bar()).toHaveTextContent("1 selected");
  });

  it("selects all loaded results except greyed ones, and clears", async () => {
    const { user } = await gallery("photos", "/gallery", {}, (b) => void b.library.deleteArtwork(idOf(b, WEDDING)));
    await user.click(screen.getByRole("button", { name: "Select" }));
    await user.click(within(bar()).getByRole("button", { name: "Select all" }));
    const boxes = screen.getAllByRole("checkbox");
    expect(boxes.filter((b) => b.getAttribute("aria-checked") === "true")).toHaveLength(10);
    expect(bar()).toHaveTextContent("10 selected");
    expect(screen.getByRole("checkbox", { name: WEDDING })).toBeDisabled();

    await user.click(within(bar()).getByRole("button", { name: "Clear" }));
    expect(bar()).toHaveTextContent("0 selected");
  });

  it("selects a range with shift-click", async () => {
    const { user } = await gallery("photos", "/gallery");
    await user.click(screen.getByRole("button", { name: "Select" }));
    await user.click(box(VIK));
    await user.keyboard("{Shift>}");
    await user.click(box(ALFAMA));
    await user.keyboard("{/Shift}");
    expect(bar()).toHaveTextContent("4 selected");
  });

  it("starts over when the source changes", async () => {
    const { user } = await gallery("photos", "/gallery");
    await user.click(screen.getByRole("button", { name: "Select" }));
    await user.click(box(VIK));
    await user.click(screen.getByRole("combobox", { name: "Source" }));
    await user.click(screen.getByRole("option", { name: /^Uploads/ }));
    await waitFor(() => expect(bar()).toHaveTextContent("0 selected"));
  });

  it("marks the selection for the TV, then takes it off", async () => {
    const { user, backend } = await gallery("upload", "/gallery");
    await user.click(screen.getByRole("button", { name: "Select" }));
    await user.click(box("Grandmother's garden"));
    await user.click(box("Harbour at dusk"));
    // One is on the TV already: the button marks the other.
    const keep = within(bar()).getByRole("button", { name: /^Keep on the TV/ });
    expect(keep).toHaveTextContent("1");
    await user.click(keep);
    expect(await screen.findByText("Marked for the TV: 1 artwork")).toBeInTheDocument();
    await waitFor(() => expect(within(bar()).getByRole("button", { name: /^Take off the TV/ })).toHaveTextContent("2"));
    await user.click(within(bar()).getByRole("button", { name: /^Take off the TV/ }));
    await waitFor(() => expect(backend.library.artworks.filter((a) => a.sourceId === "upload" && a.wantOnTv)).toHaveLength(1));
  });

  it("can't delete Art Store art", async () => {
    const { user } = await gallery("art-store", "/gallery");
    await user.click(screen.getByRole("button", { name: "Select" }));
    await user.click(box("SAM-F0101"));
    expect(bar()).toHaveTextContent("1 can't be deleted");
    expect(within(bar()).getByRole("button", { name: /^Delete/ })).toBeDisabled();
    expect(within(bar()).getByRole("button", { name: /^Keep on the TV/ })).toBeDisabled();
  });

  it("deletes from vigo, leaving folders alone", async () => {
    const { user, backend } = await gallery("photos", "/gallery");
    const spy = vi.spyOn(backend.library, "deleteArtworks");
    await user.click(screen.getByRole("button", { name: "Select" }));
    await user.click(box(VIK));
    await user.click(within(bar()).getByRole("button", { name: /^Delete/ }));
    const confirm = await screen.findByRole("alertdialog", { name: "Delete 1 artwork?" });
    expect(confirm).toHaveTextContent("vigo deletes its copies, and removes them from the TV on the next sync");
    expect(confirm).toHaveTextContent("Files in your folders aren't touched");
    await user.click(within(confirm).getByRole("button", { name: "Delete 1" }));
    await waitFor(() => expect(spy).toHaveBeenCalledWith([idOf(backend, VIK)]));
    expect(await screen.findByText("Deleted 1 artwork")).toBeInTheDocument();
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
  });

  it("summarises a partial failure", async () => {
    const { user, backend } = await gallery("photos", "/gallery");
    vi.spyOn(backend.library, "deleteArtworks").mockImplementation((ids) =>
      ids.map((id, i) =>
        create(ItemResultSchema, i === 1 ? { id, errorCode: "failed_precondition", errorMessage: "The TV is unreachable." } : { id }),
      ),
    );
    await user.click(screen.getByRole("button", { name: "Select" }));
    for (const n of [VIK, SKOGAFOSS, AURORA]) await user.click(box(n));
    await user.click(within(bar()).getByRole("button", { name: /^Delete/ }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete 3" }));
    const toast = (await screen.findByText("Deleted 2, 1 failed")).closest("[data-sonner-toast]")!;
    expect(toast).toHaveTextContent(`${SKOGAFOSS}: The TV is unreachable.`);
  });

  it("refreshes TV-only thumbnails from the bar", async () => {
    const { user, backend } = await gallery("art-store", "/gallery");
    const spy = vi.spyOn(backend.library, "refreshThumbnails");
    await user.click(screen.getByRole("button", { name: "Select" }));
    await user.click(box("SAM-F0101"));
    const refresh = within(bar()).getByRole("button", { name: /^Refresh thumbnail/ });
    expect(refresh).toHaveTextContent("1");
    await user.click(refresh);
    await waitFor(() => expect(spy).toHaveBeenCalledWith(["tv:SAM-F0101"]));
    expect(await screen.findByText("Refreshed 1 thumbnail")).toBeInTheDocument();
    expect(spy).toHaveBeenCalledOnce();
    expect(screen.getAllByText("Refreshed 1 thumbnail")).toHaveLength(1);
  });

  it("refreshes one thumbnail from the details and reloads the image", async () => {
    const { user, backend } = await gallery("art-store", "/gallery");
    const tile = screen.getByRole("button", { name: "SAM-F0101" }).closest("li")!;
    const before = tile.querySelector("img")!.getAttribute("src");

    await user.click(screen.getByRole("button", { name: "Details for SAM-F0101" }));
    const sheet = await screen.findByRole("dialog", { name: "SAM-F0101" });
    const button = within(sheet).getByRole("button", { name: "Refresh thumbnail" });
    expect(button).toHaveAttribute("title", expect.stringMatching(/doesn't download it again unless you ask/));
    await user.click(button);
    expect(await screen.findByText("Refreshed 1 thumbnail")).toBeInTheDocument();
    await waitFor(() => expect(tile.querySelector("img")!.getAttribute("src")).not.toBe(before));
    await new Promise((r) => setTimeout(r, 100));
    expect(backend.calls.filter((c) => c === "LibraryService/RefreshThumbnails")).toHaveLength(1);
    expect(screen.getAllByText("Refreshed 1 thumbnail")).toHaveLength(1);
    expect(tile.querySelector("img")!.getAttribute("src")).toMatch(/#v=\d+$/);
  });

  it("has no thumbnail refresh for artworks stored in vigo", async () => {
    const { user } = await gallery("photos", "/gallery");
    await user.click(screen.getByRole("button", { name: `Details for ${VIK}` }));
    expect(within(await screen.findByRole("dialog", { name: VIK })).queryByRole("button", { name: "Refresh thumbnail" })).not.toBeInTheDocument();
  });
});

describe("Gallery select mode: slideshows", () => {
  it("adds the selection to vigo's slideshow, then removes it", async () => {
    const { user, backend } = await gallery("photos", "/gallery");
    await user.click(screen.getByRole("button", { name: "Select" }));
    await user.click(box(VIK));
    await user.click(box(AURORA));
    // Uploads can't be Favourites.
    expect(within(bar()).getByRole("button", { name: "Add to Favourites" })).toBeDisabled();

    await user.click(within(bar()).getByRole("button", { name: /^Add to vigo slideshow/ }));
    await waitFor(() => expect(backend.tv.status.slideshow?.vigo?.artworkCount).toBe(2));
    expect(await screen.findByText("Added to vigo slideshow: 2 artworks")).toBeInTheDocument();
    await waitFor(() => expect(within(bar()).getByRole("button", { name: /^Remove from vigo slideshow/ })).toBeEnabled());

    await user.click(within(bar()).getByRole("button", { name: /^Remove from vigo slideshow/ }));
    await waitFor(() => expect(backend.tv.status.slideshow?.vigo?.artworkCount).toBe(0));
    expect(idOf(backend, VIK)).toBeTruthy();
  });
});
