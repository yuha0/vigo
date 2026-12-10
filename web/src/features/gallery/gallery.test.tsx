import { Code, ConnectError } from "@connectrpc/connect";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { SyncState } from "@/gen/vigo/core/v1/library_pb";
import { seedName } from "@/lib/mock/library";
import { renderApp } from "@/test/render";

type Backend = ReturnType<typeof renderApp>["backend"];

const VIK = seedName("photos", "2024/iceland/vik-beach.jpg");
const SKOGAFOSS = seedName("photos", "2024/iceland/skogafoss.jpg");
const TRAM = seedName("photos", "2024/lisbon/tram-28.jpg");
const ALFAMA = seedName("photos", "2024/lisbon/alfama.jpg");
const FUSHIMI = seedName("photos", "2023/kyoto/fushimi-inari.jpg");
const ARASHIYAMA = seedName("photos", "2023/kyoto/arashiyama.jpg");
const GRANDMOTHER = seedName("photos", "scans/grandmother-1962.png");
const WEDDING = seedName("photos", "scans/wedding-1988.jpg");

function tile(name: string) {
  const btn = screen.getByRole("button", { name: new RegExp(`^${name.replace(/[.']/g, "\\$&")}`) });
  return btn.closest("li") as HTMLElement;
}

/** Opens the Gallery on a source, as if chosen there before. */
async function gallery(source: string, ...args: Parameters<typeof renderApp>) {
  localStorage.clear();
  localStorage.setItem("vigo.gallery.source", source);
  const r = renderApp(...args);
  await screen.findByRole("list", { name: "Artworks" });
  return r;
}

async function openDetails(user: ReturnType<typeof renderApp>["user"], name: string) {
  await user.click(screen.getByRole("button", { name: `Details for ${name}` }));
  return screen.findByRole("dialog", { name: name });
}

const lastRequest = (b: Backend) => b.library.requests.at(-1)!;
const byName = (b: Backend, name: string) => b.library.artworks.find((a) => a.displayName === name)!;
const tvIdOf = (b: Backend, name: string) => byName(b, name).tvContentId;

describe("Gallery grid", () => {
  it("lists one source at a time, with pagination", async () => {
    const { user, backend } = await gallery("art-store", "/gallery");
    expect(screen.getByRole("heading", { name: "Gallery", level: 1 })).toBeInTheDocument();
    const list = screen.getByRole("list", { name: "Artworks" });
    expect(within(list).getAllByRole("listitem")).toHaveLength(60);
    expect(lastRequest(backend)).toMatchObject({ sourceId: "art-store", includeDeleting: true, pageSize: 60, pageToken: "" });

    await user.click(screen.getByRole("button", { name: "Load more" }));
    await waitFor(() => expect(within(list).getAllByRole("listitem")).toHaveLength(120));
    expect(lastRequest(backend).pageToken).toBe("60");
  });

  it("greys out artworks deleted in vigo until they're off the TV, and ignores taps", async () => {
    const { backend } = await gallery("photos", "/gallery", {}, (b) => {
      b.tv.showArt(tvIdOf(b, VIK));
      b.library.deleteArtwork(byName(b, WEDDING).id);
    });
    const li = tile(WEDDING);
    expect(li).toHaveAttribute("aria-disabled", "true");
    expect(li).toHaveClass("pointer-events-none", "grayscale");
    expect(within(li).getByText("Waiting to delete")).toBeInTheDocument();
    const select = within(li).getByRole("button", { name: `${WEDDING}, being deleted` });
    expect(select).toBeDisabled();
    expect(within(li).getByRole("button", { name: `Details for ${WEDDING}` })).toBeDisabled();
    fireEvent.click(select);
    expect(screen.queryByText("Selecting…")).not.toBeInTheDocument();
    expect(backend.tv.status.selectedArt?.contentId).toBe(tvIdOf(backend, VIK));
  });

  it("shows sync and issue badges", async () => {
    await gallery("photos", "/gallery");
    expect(within(tile(ARASHIYAMA)).getByText("Waiting for sync")).toBeInTheDocument();
    expect(within(tile(WEDDING)).getByText("Leaving the TV")).toBeInTheDocument();
    const error = within(tile(GRANDMOTHER)).getByText("Sync error").closest("[title]");
    expect(error).toHaveAttribute("title", "the TV didn't answer the upload in time");

    const fushimi = tile(FUSHIMI);
    expect(within(fushimi).getByRole("img", { name: "Low resolution: the TV will upscale" })).toBeInTheDocument();
    expect(within(fushimi).getByRole("img", { name: "Not 16:9" })).toBeInTheDocument();
    expect(within(tile(TRAM)).queryByRole("img")).not.toBeInTheDocument();
  });

  it("shows titles, falling back to the generated name", async () => {
    await gallery("upload", "/gallery");
    const titled = tile("Harbour at dusk");
    expect(within(titled).getByText(/^UPLOAD-[0-9a-f]{8}$/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /^UPLOAD-[0-9a-f]{8}, not on the TV$/ })).toBeInTheDocument();
  });
});

describe("Sources", () => {
  it("offers every enabled source in a dropdown, one at a time, and remembers it", async () => {
    const first = await gallery("upload", "/gallery");
    const picker = screen.getByRole("combobox", { name: "Source" });
    expect(picker).toHaveTextContent("Uploads4");
    await first.user.click(picker);
    const options = screen.getAllByRole("option").map((o) => o.textContent);
    expect(options).toEqual(["Uploads4", "/srv/photos11", "/mnt/nas/family3", "Art Store135", "Other TV uploads1"]);
    await first.user.click(screen.getByRole("option", { name: /^\/srv\/photos/ }));
    await waitFor(() => expect(lastRequest(first.backend).sourceId).toBe("photos"));
    await waitFor(() => expect(screen.getAllByRole("button", { name: /^Details for/ })).toHaveLength(11));
    expect(localStorage.getItem("vigo.gallery.source")).toBe("photos");
    first.unmount();

    renderApp("/gallery");
    await waitFor(() => expect(screen.getByRole("combobox", { name: "Source" })).toHaveTextContent("/srv/photos"));
  });

  it("leaves out a disabled Art Store", async () => {
    const { user } = await gallery("art-store", "/gallery", { sources: "no-art-store" });
    const picker = screen.getByRole("combobox", { name: "Source" });
    // A remembered source that's gone falls back to the first.
    expect(picker).toHaveTextContent("Uploads");
    await user.click(picker);
    expect(screen.queryByRole("option", { name: /Art Store/ })).not.toBeInTheDocument();
  });

  it("marks art vigo doesn't manage and frames art it does", async () => {
    const { user } = await gallery("art-store", "/gallery");
    const store = tile("SAM-F0101");
    expect(store).toHaveAttribute("data-provenance", "art-store");
    expect(within(store).getByText("Art Store")).toBeInTheDocument();
    expect(within(store).getByText(/^Not managed/)).toHaveTextContent("Not managed by vigo");
    expect(await openDetails(user, "SAM-F0101")).toHaveTextContent("Samsung Art Store, not managed by vigo");
    await user.keyboard("{Escape}");

    await user.click(screen.getByRole("combobox", { name: "Source" }));
    await user.click(screen.getByRole("option", { name: /^\/srv\/photos/ }));
    await waitFor(() => expect(tile(VIK)).toHaveAttribute("data-provenance", "managed"));
    expect(tile(VIK).querySelector("span[data-provenance]")).toBeNull();
    expect(await openDetails(user, VIK)).toHaveTextContent("Stored in vigo, from /srv/photos");
  });

  it("shows the folder panel only for a file source, and imports on demand", async () => {
    const first = await gallery("upload", "/gallery");
    expect(document.querySelector("[data-source]")).toBeNull();
    expect(screen.queryByRole("heading", { name: "Folder" })).not.toBeInTheDocument();
    first.unmount();

    const { user, backend } = await gallery("photos", "/gallery", { transitionMs: 200 });
    expect(screen.getByRole("heading", { name: "Folder" })).toBeInTheDocument();
    expect([...document.querySelectorAll("[data-source]")].map((e) => e.getAttribute("data-source"))).toEqual(["photos"]);
    const row = document.querySelector('[data-source="photos"]') as HTMLElement;
    expect(row).toHaveTextContent("/srv/photos");
    expect(row).toHaveTextContent("11 artworks");
    await user.click(within(row).getByRole("button", { name: "Import now" }));
    expect(await within(row).findByRole("button", { name: "Importing…" })).toBeDisabled();
    await waitFor(() => expect(within(row).getByRole("button", { name: "Import now" })).toBeEnabled(), { timeout: 2000 });
    expect(backend.library.sources[0].syncing).toBe(false);
  });

  it("offers Upload only on the Uploads source", async () => {
    const { user } = await gallery("upload", "/gallery");
    expect(screen.getByRole("button", { name: "Upload" })).toBeInTheDocument();
    for (const option of [/^\/srv\/photos/, /^Art Store/]) {
      await user.click(screen.getByRole("combobox", { name: "Source" }));
      await user.click(screen.getByRole("option", { name: option }));
      await waitFor(() => expect(screen.queryByRole("button", { name: "Upload" })).not.toBeInTheDocument());
    }
  });

  it("groups each control with what it acts on", async () => {
    await gallery("upload", "/gallery");
    // Slideshow beside the title, Sync beside the source, Select beside Filters.
    const heading = screen.getByRole("heading", { name: "Gallery", level: 1 });
    expect(heading.parentElement).toContainElement(screen.getByRole("link", { name: "vigo slideshow order" }));
    const picker = screen.getByRole("combobox", { name: "Source" });
    expect(picker.parentElement).toContainElement(screen.getByRole("button", { name: "Sync" }));
    expect(screen.getByRole("button", { name: "Filters" }).parentElement).toContainElement(screen.getByRole("button", { name: "Select" }));
  });

  it("refetches when the library changes", async () => {
    const { backend } = await gallery("photos", "/gallery");
    const before = backend.library.requests.length;
    backend.library.updateTags(byName(backend, VIK).id, ["new"], []);
    await waitFor(() => expect(backend.library.requests.length).toBeGreaterThan(before));
  });
});

describe("Gallery filters", () => {
  it("maps tag chips and search to the request", async () => {
    const { user, backend } = await gallery("photos", "/gallery");

    await user.click(screen.getByRole("button", { name: "Filters" }));
    const sheet = await screen.findByRole("dialog", { name: "Filter" });
    expect(within(sheet).queryByRole("region", { name: "Source" })).not.toBeInTheDocument();

    await user.click(within(sheet).getByTitle("issue/aspect-ratio"));
    await user.click(within(sheet).getByTitle("folder/2024/iceland"));
    await user.click(within(sheet).getByRole("button", { name: "Show results" }));

    await waitFor(() => expect(lastRequest(backend)).toMatchObject({ sourceId: "photos", tags: ["folder/2024/iceland", "issue/aspect-ratio"] }));
    const list = await screen.findByRole("list", { name: "Artworks" });
    await waitFor(() => expect(within(list).getAllByRole("listitem")).toHaveLength(1));
    expect(within(list).getByRole("button", { name: new RegExp(`^${SKOGAFOSS}`) })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Remove filter Not 16:9" }));
    await waitFor(() => expect(lastRequest(backend).tags).toEqual(["folder/2024/iceland"]));

    await user.type(screen.getByRole("searchbox", { name: "Search" }), "aurora");
    await waitFor(() => expect(lastRequest(backend)).toMatchObject({ query: "aurora", tags: ["folder/2024/iceland"] }));
    await waitFor(() => expect(screen.getAllByRole("button", { name: /^Details for/ })).toHaveLength(1));
    expect(screen.getByRole("button", { name: "Details for Aurora over Thingvellir" })).toBeInTheDocument();
  });

  it("clears tag filters when the source changes", async () => {
    const { user, backend } = await gallery("photos", "/gallery");
    await user.click(screen.getByRole("button", { name: "Filters" }));
    await user.click(within(await screen.findByRole("dialog", { name: "Filter" })).getByTitle("folder/2024/iceland"));
    await user.click(screen.getByRole("button", { name: "Show results" }));
    await waitFor(() => expect(lastRequest(backend).tags).toEqual(["folder/2024/iceland"]));
    await user.click(screen.getByRole("combobox", { name: "Source" }));
    await user.click(screen.getByRole("option", { name: /^Uploads/ }));
    await waitFor(() => expect(lastRequest(backend)).toMatchObject({ sourceId: "upload", tags: [] }));
  });
});

describe("Gallery selection on the TV", () => {
  it("moves Selected only once the TV confirms, one at a time", async () => {
    const { user, backend } = await gallery("photos", "/gallery", { transitionMs: 300 }, (b) => void b.tv.showArt(tvIdOf(b, VIK)));
    expect(screen.getByRole("button", { name: `${VIK}, selected` })).toHaveAttribute("aria-pressed", "true");

    await user.click(screen.getByRole("button", { name: SKOGAFOSS }));
    const pending = await screen.findByRole("button", { name: `${SKOGAFOSS}, selecting` });
    expect(pending).toHaveAttribute("aria-pressed", "false");
    expect(within(pending).getByText("Selecting…")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: `${VIK}, selected` })).toHaveAttribute("aria-pressed", "true");

    await user.click(screen.getByRole("button", { name: TRAM }));
    expect(screen.getByRole("button", { name: TRAM })).toHaveAttribute("aria-pressed", "false");

    expect(await screen.findByRole("button", { name: `${SKOGAFOSS}, selected` })).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByRole("button", { name: VIK })).toHaveAttribute("aria-pressed", "false");
    expect(backend.tv.status.selectedArt?.contentId).toBe(tvIdOf(backend, SKOGAFOSS));
  });

  it("can't select artwork that isn't on the TV", async () => {
    const { user, backend } = await gallery("photos", "/gallery", {}, (b) => void b.tv.showArt(tvIdOf(b, VIK)));
    const btn = screen.getByRole("button", { name: `${ARASHIYAMA}, not on the TV` });
    expect(btn).toHaveAttribute("aria-disabled", "true");
    await user.click(btn);
    expect(screen.queryByText("Selecting…")).not.toBeInTheDocument();
    expect(backend.tv.status.selectedArt?.contentId).toBe(tvIdOf(backend, VIK));
  });

  it("keeps Selected on failure and offers Show art for the tapped artwork", async () => {
    const { user, backend } = await gallery("photos", "/gallery", { scenario: "powered-off" }, (b) => void b.tv.showArt(tvIdOf(b, VIK)));
    await waitFor(() => expect(screen.getByRole("button", { name: `${VIK}, selected` })).toBeInTheDocument());
    backend.tv.applyScenario("powered-off");

    await user.click(screen.getByRole("button", { name: TRAM }));
    expect(await screen.findByText("The TV isn't awake")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: `${VIK}, selected` })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: TRAM })).not.toHaveAttribute("aria-busy");

    await user.click(screen.getByRole("button", { name: "Show art" }));
    expect(await screen.findByRole("button", { name: `${TRAM}, selected` })).toBeInTheDocument();
    expect(backend.tv.status.showingArt).toBe(true);
  });
});

describe("TV sync", () => {
  it("marks an artwork for the TV and sends it with Sync", async () => {
    const { user, backend } = await gallery("upload", "/gallery");
    const garden = byName(backend, "Grandmother's garden");
    const sheet = await openDetails(user, "Grandmother's garden");
    const keep = within(sheet).getByRole("switch", { name: "Keep on the TV" });
    expect(keep).toHaveAttribute("aria-checked", "false");
    expect(sheet).toHaveTextContent("Only in vigo.");
    await user.click(keep);
    await waitFor(() => expect(within(sheet).getByRole("switch", { name: "Keep on the TV" })).toHaveAttribute("aria-checked", "true"));
    expect(sheet).toHaveTextContent("Goes to the TV on the next sync.");
    expect(backend.library.getArtwork(garden.id).syncState).toBe(SyncState.PENDING_UPLOAD);
    await user.keyboard("{Escape}");

    await user.click(screen.getByRole("button", { name: "Sync" }));
    expect(await screen.findByText("Syncing with the TV")).toBeInTheDocument();
    await waitFor(() => expect(backend.library.getArtwork(garden.id).onTv).toBe(true));
    expect(backend.tv.artworks.some((a) => a.contentId === backend.library.getArtwork(garden.id).tvContentId)).toBe(true);
  });

  it("refuses to upload over the storage limit and offers the storage screen", async () => {
    const { user, backend } = await gallery("upload", "/gallery", {}, (b) => {
      // Just too small for everything wanted; taking the harbour off makes room.
      b.library.setWantOnTV([byName(b, "Grandmother's garden").id], true);
      b.library.limitBytes = b.library.storage().plannedBytes - 1n;
    });
    const leaving = tvIdOf(backend, WEDDING);
    expect(await screen.findByRole("button", { name: /over the limit/ })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Sync" }));
    expect(await screen.findByText("Over the TV storage limit")).toBeInTheDocument();
    // Deletions still happen; uploads don't.
    await waitFor(() => expect(backend.tv.artworks.some((a) => a.contentId === leaving)).toBe(false));
    await new Promise((r) => setTimeout(r, 50));
    expect(byName(backend, "Grandmother's garden").onTv).toBe(false);

    await user.click(screen.getByRole("button", { name: "Manage" }));
    const dialog = await screen.findByRole("dialog", { name: "TV storage" });
    expect(within(dialog).getByRole("alert")).toHaveTextContent(/Over the limit by/);
    await user.click(within(dialog).getByRole("checkbox", { name: "Harbour at dusk" }));
    await user.click(within(dialog).getByRole("button", { name: /^Take off the TV/ }));
    await waitFor(() => expect(byName(backend, "Harbour at dusk").wantOnTv).toBe(false));
    await waitFor(() => expect(within(dialog).queryByRole("alert")).not.toBeInTheDocument());
    expect(within(dialog).queryByRole("checkbox", { name: "Harbour at dusk" })).not.toBeInTheDocument();
  });

  it("sets the storage limit", async () => {
    localStorage.clear();
    const { user, backend } = renderApp("/gallery?storage=1");
    const dialog = await screen.findByRole("dialog", { name: "TV storage" });
    await user.click(await within(dialog).findByText("Storage limit", { selector: "summary" }));
    const input = within(dialog).getByRole("textbox", { name: "Storage limit" });
    expect(input).toHaveValue("5");
    await user.clear(input);
    await user.type(input, "0.05");
    expect(within(dialog).getByText("Enter at least 0.1 GB.")).toBeInTheDocument();
    await user.clear(input);
    await user.type(input, "8");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(backend.library.limitBytes).toBe(8_000_000_000n));
  });
});

describe("Artwork details", () => {
  it("edits the title, refusing one already in use", async () => {
    const { user, backend } = await gallery("upload", "/gallery");
    const sheet = await openDetails(user, "Grandmother's garden");
    const title = within(sheet).getByRole("textbox", { name: "Title" });
    await user.clear(title);
    await user.type(title, "harbour AT dusk");
    await user.click(within(sheet).getByRole("button", { name: "Save" }));
    expect(await within(sheet).findByText("Another artwork already has this title or name.")).toBeInTheDocument();

    await user.clear(title);
    await user.type(title, "Garden in June{Enter}");
    await waitFor(() => expect(byName(backend, "Garden in June")).toBeTruthy());
    expect(await screen.findByRole("dialog", { name: "Garden in June" })).toBeInTheDocument();
  });

  it("has no title or TV switch for TV-only art", async () => {
    const { user } = await gallery("art-store", "/gallery");
    const sheet = await openDetails(user, "SAM-F0101");
    expect(within(sheet).queryByRole("textbox", { name: "Title" })).not.toBeInTheDocument();
    expect(within(sheet).queryByRole("switch")).not.toBeInTheDocument();
    expect(within(sheet).queryByRole("button", { name: "Delete" })).not.toBeInTheDocument();
  });

  it("edits user tags and shows system tags read-only", async () => {
    const { user, backend } = await gallery("photos", "/gallery");
    const sheet = await openDetails(user, VIK);
    const id = byName(backend, VIK).id;

    const system = within(sheet).getByRole("list", { name: "System tags" });
    expect(within(system).getByText("On the TV")).toBeInTheDocument();
    expect(within(system).queryByRole("button")).not.toBeInTheDocument();

    await user.type(within(sheet).getByRole("textbox", { name: "New tag" }), "sunset{Enter}");
    await waitFor(() => expect(backend.library.getArtwork(id).tags.map((t) => t.name)).toContain("sunset"));
    await user.click(await within(sheet).findByRole("button", { name: "Remove tag favorites" }));
    await waitFor(() => expect(backend.library.getArtwork(id).tags.map((t) => t.name)).not.toContain("favorites"));

    await user.type(within(sheet).getByRole("textbox", { name: "New tag" }), "a/b");
    expect(within(sheet).getByRole("button", { name: "Add tag" })).toBeDisabled();
    expect(within(sheet).getByText(/reserved for vigo's own tags/)).toBeInTheDocument();
  });

  it("explains that deleting leaves the folder alone", async () => {
    const { user, backend } = await gallery("photos", "/gallery");
    const sheet = await openDetails(user, VIK);
    await user.click(within(sheet).getByRole("button", { name: "Delete" }));
    const confirm = await screen.findByRole("alertdialog", { name: `Delete ${VIK} from vigo?` });
    expect(confirm).toHaveTextContent("removes it from the TV on the next sync");
    expect(confirm).toHaveTextContent("The file in your folder isn't touched");
    const spy = vi.spyOn(backend.library, "deleteArtwork");
    await user.click(within(confirm).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(spy).toHaveBeenCalledOnce());
    await waitFor(() => expect(tile(VIK)).toHaveAttribute("aria-disabled", "true"));
  });

  it("words delete for TV-only uploads", async () => {
    const { user } = await gallery("tv", "/gallery");
    const sheet = await openDetails(user, "MY_F0001");
    expect(sheet).toHaveTextContent("Uploaded to the TV elsewhere, not managed by vigo");
    await user.click(within(sheet).getByRole("button", { name: "Delete" }));
    expect(await screen.findByRole("alertdialog")).toHaveTextContent("removes it from the TV");
  });

  it("crops to 16:9 in original pixels, keeping the title", async () => {
    const { user, backend } = await gallery("upload", "/gallery");
    const spy = vi.spyOn(backend.library, "cropArtwork");
    const sheet = await openDetails(user, "Grandmother's garden");
    await user.click(within(sheet).getByRole("button", { name: "Crop" }));

    const editor = await screen.findByRole("dialog", { name: "Crop to 16:9" });
    expect(within(editor).getByText(/files in your folders are never changed/)).toBeInTheDocument();
    expect(within(editor).getByTestId("crop-size")).toHaveTextContent("3024 × 1701 px of 3024 × 4032");

    within(editor).getByRole("group", { name: "Crop frame" }).focus();
    await user.keyboard("--");
    const [, w, h] = /(\d+) × (\d+) px/.exec(within(editor).getByTestId("crop-size").textContent!)!.map(Number);
    expect(w).toBeLessThan(3024);
    expect(w % 16).toBe(0);
    expect(h).toBe((w / 16) * 9);

    await user.click(within(editor).getByRole("button", { name: "Save crop" }));
    await waitFor(() => expect(spy).toHaveBeenCalledOnce());
    const rect = spy.mock.calls[0][1]!;
    expect(rect.width / rect.height).toBe(16 / 9);
    expect(rect.width).toBe(w);
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Crop to 16:9" })).not.toBeInTheDocument());
    const cropped = byName(backend, "Grandmother's garden");
    expect(cropped.width).toBe(w);
    expect(cropped.sourceId).toBe("upload");
  });

  it("offers crop only for wrong-ratio artworks", async () => {
    const { user } = await gallery("photos", "/gallery");
    const ok = await openDetails(user, TRAM);
    expect(within(ok).queryByRole("button", { name: "Crop" })).not.toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(within(await openDetails(user, ALFAMA)).getByRole("button", { name: "Crop" })).toBeInTheDocument();
  });
});

/** A distinct tiny PNG-typed file; the mock decodes nothing, so its size is the fallback 3840x2160. */
const photo = (name: string, body = name) => new File([body], name, { type: "image/png" });

async function openUpload(user: ReturnType<typeof renderApp>["user"]) {
  await user.click(screen.getByRole("button", { name: "Upload" }));
  return screen.findByRole("dialog", { name: "Add photos" });
}

describe("Upload", () => {
  it("stages photos, takes titles prefilled from file names, and saves them together", async () => {
    const { user, backend } = await gallery("upload", "/gallery");
    const dialog = await openUpload(user);
    await user.upload(within(dialog).getByLabelText("Photos to upload"), [photo("Lake Bled.png"), photo("IMG_0042.png")]);
    const list = await within(dialog).findByRole("list", { name: "Photos" });
    await waitFor(() => expect(within(list).getAllByRole("listitem").map((li) => li.getAttribute("data-status"))).toEqual(["staged", "staged"]));
    expect(backend.library.staged.size).toBe(2);
    // Nothing is stored before Save.
    expect(backend.library.artworks.filter((a) => a.sourceId === "upload")).toHaveLength(4);

    expect(within(list).getByRole("textbox", { name: "Title for Lake Bled.png" })).toHaveValue("Lake Bled");
    const second = within(list).getByRole("textbox", { name: "Title for IMG_0042.png" });
    await user.clear(second);

    await user.click(within(dialog).getByRole("button", { name: "Save 2 photos" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Add photos" })).not.toBeInTheDocument());
    expect(await screen.findByText("2 photos added to vigo")).toBeInTheDocument();
    const added = backend.library.artworks.filter((a) => a.sourceId === "upload").slice(0, 2);
    expect(added.map((a) => a.displayName).sort()).toEqual([expect.stringMatching(/^UPLOAD-[0-9a-f]{8}$/), "Lake Bled"].sort());
    expect(added.every((a) => !a.wantOnTv && a.syncState === SyncState.LIBRARY_ONLY)).toBe(true);
    expect(backend.library.staged.size).toBe(0);
  });

  it("greys out photos vigo already has, and the same photo twice", async () => {
    const { user, backend } = await gallery("upload", "/gallery");
    const dialog = await openUpload(user);
    await user.upload(within(dialog).getByLabelText("Photos to upload"), [photo("a.png", "one")]);
    await waitFor(() => expect(within(dialog).getByRole("listitem", { name: "a.png" })).toHaveAttribute("data-status", "staged"));
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Add photos" })).not.toBeInTheDocument());
    const stage = vi.spyOn(backend.art, "stage");

    const again = await openUpload(user);
    await user.upload(within(again).getByLabelText("Photos to upload"), [photo("copy of a.png", "one"), photo("b.png", "two"), photo("b again.png", "two")]);
    await waitFor(() => expect(within(again).getByRole("listitem", { name: "b.png" })).toHaveAttribute("data-status", "staged"));
    const dup = within(again).getByRole("listitem", { name: "copy of a.png" });
    expect(dup).toHaveAttribute("data-status", "duplicate");
    expect(dup).toHaveClass("grayscale");
    expect(dup).toHaveTextContent("Already in vigo as a. It won't be added again.");
    expect(within(again).getByRole("listitem", { name: "b again.png" })).toHaveTextContent("Same photo as b.png");
    // vigo's copy is found by its hash, without sending the bytes.
    expect(stage.mock.calls.map((c) => (c[0] as File).name)).toEqual(["b.png", "b again.png"]);
    expect(within(again).getByRole("button", { name: "Save" })).toBeEnabled();
  });

  it("flags titles used twice before sending, and titles in use after", async () => {
    const { user, backend } = await gallery("upload", "/gallery");
    const dialog = await openUpload(user);
    await user.upload(within(dialog).getByLabelText("Photos to upload"), [photo("Lake.png"), photo("lake .png", "x"), photo("c.png")]);
    await waitFor(() => expect(within(dialog).getAllByRole("listitem").every((li) => li.getAttribute("data-status") === "staged")).toBe(true));
    expect(within(dialog).getAllByText("Another photo here has this title.")).toHaveLength(2);
    expect(within(dialog).getByRole("button", { name: "Save 3 photos" })).toBeDisabled();

    await user.clear(within(dialog).getByRole("textbox", { name: "Title for lake .png" }));
    await user.clear(within(dialog).getByRole("textbox", { name: "Title for c.png" }));
    await user.type(within(dialog).getByRole("textbox", { name: "Title for c.png" }), "Harbour at Dusk");
    const save = within(dialog).getByRole("button", { name: "Save 3 photos" });
    expect(save).toBeEnabled();
    await user.click(save);
    expect(await within(dialog).findByText("This title is already used in vigo.")).toBeInTheDocument();
    expect(within(dialog).getByRole("alert")).toHaveTextContent("Nothing was saved.");
    expect(backend.library.artworks.filter((a) => a.sourceId === "upload")).toHaveLength(4);
  });

  it("crops a staged photo before saving", async () => {
    const { user, backend } = await gallery("upload", "/gallery");
    const spy = vi.spyOn(backend.library, "importStaged");
    const dialog = await openUpload(user);
    await user.upload(within(dialog).getByLabelText("Photos to upload"), [photo("tall.png")]);
    await waitFor(() => expect(within(dialog).getByRole("listitem", { name: "tall.png" })).toHaveAttribute("data-status", "staged"));
    await user.click(within(dialog).getByRole("button", { name: "Crop tall.png" }));
    const editor = await screen.findByRole("dialog", { name: "Crop to 16:9" });
    within(editor).getByRole("group", { name: "Crop frame" }).focus();
    await user.keyboard("-");
    await user.click(within(editor).getByRole("button", { name: "Use this crop" }));
    expect(within(dialog).getByText("Cropped")).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(spy).toHaveBeenCalledOnce());
    const crop = spy.mock.calls[0][0][0].crop!;
    expect(crop.width).toBeLessThan(3840);
    expect(crop.width / crop.height).toBe(16 / 9);
  });

  it("discards staged photos that weren't saved", async () => {
    const { user, backend } = await gallery("upload", "/gallery");
    const dialog = await openUpload(user);
    await user.upload(within(dialog).getByLabelText("Photos to upload"), [photo("a.png"), photo("b.png")]);
    await waitFor(() => expect(backend.library.staged.size).toBe(2));
    await user.click(within(dialog).getByRole("button", { name: "Remove a.png" }));
    await waitFor(() => expect(backend.library.staged.size).toBe(1));
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(backend.library.staged.size).toBe(0));
  });

  it.each([
    [Code.ResourceExhausted, "upload is larger than 268435456 bytes", /larger than 268435456 bytes/],
    [Code.InvalidArgument, "Only JPEG and PNG files are accepted.", /Only JPEG and PNG/],
    [Code.Unavailable, "", /couldn't be reached/],
  ])("explains %s on the photo", async (code, message, detail) => {
    const { user, backend } = await gallery("upload", "/gallery");
    vi.spyOn(backend.art, "stage").mockRejectedValue(new ConnectError(message, code));
    const dialog = await openUpload(user);
    await user.upload(within(dialog).getByLabelText("Photos to upload"), [photo("a.png")]);
    await waitFor(() => expect(within(dialog).getByRole("listitem", { name: "a.png" })).toHaveAttribute("data-status", "error"));
    expect(within(dialog).getByRole("list", { name: "Photos" })).toHaveTextContent(detail);
    expect(within(dialog).getByRole("button", { name: "Save" })).toBeDisabled();
  });
});

describe("Slideshow membership", () => {
  it("adds an artwork to vigo's slideshow and marks it", async () => {
    const { user, backend } = await gallery("photos", "/gallery");
    const sheet = await openDetails(user, VIK);
    // Favourites take only Art Store art, so uploads offer no heart.
    expect(within(sheet).queryByRole("button", { name: /Favourites/ })).not.toBeInTheDocument();
    await user.click(within(sheet).getByRole("button", { name: "Add to vigo slideshow" }));
    await waitFor(() => expect(within(sheet).getByRole("button", { name: "In vigo slideshow" })).toHaveAttribute("aria-pressed", "true"));
    expect(backend.tv.status.slideshow?.vigo?.artworkCount).toBe(1);
    await user.keyboard("{Escape}");
    await waitFor(() => expect(within(tile(VIK)).getByRole("img", { name: "In vigo slideshow, number 1" })).toBeInTheDocument());

    const again = await openDetails(user, VIK);
    await user.click(within(again).getByRole("button", { name: "In vigo slideshow" }));
    await waitFor(() => expect(within(again).getByRole("button", { name: "Add to vigo slideshow" })).toBeInTheDocument());
    expect(backend.tv.status.slideshow?.vigo?.artworkCount).toBe(0);
  });

  it("marks Favourites and toggles them on Art Store art", async () => {
    const { user, backend } = await gallery("art-store", "/gallery");
    expect(within(tile("SAM-S00001")).getByRole("img", { name: "In Favourites" })).toBeInTheDocument();
    expect(within(tile("SAM-F0101")).queryByRole("img", { name: "In Favourites" })).not.toBeInTheDocument();

    const sheet = await openDetails(user, "SAM-F0101");
    await user.click(within(sheet).getByRole("button", { name: "Add to Favourites" }));
    await waitFor(() => expect(within(sheet).getByRole("button", { name: "In Favourites" })).toHaveAttribute("aria-pressed", "true"));
    expect(backend.tv.artworks.find((a) => a.contentId === "SAM-F0101")?.categoryIds).toContain("MY-C0004");
  });

  it("opens filtered by a tag from the URL", async () => {
    localStorage.clear();
    const { backend } = renderApp("/gallery?tag=slideshow%2Fvigo");
    await waitFor(() => expect(lastRequest(backend).tags).toEqual(["slideshow/vigo"]));
    expect(await screen.findByRole("button", { name: "Remove filter vigo slideshow" })).toBeInTheDocument();
  });
});
