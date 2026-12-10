import { Code } from "@connectrpc/connect";
import { describe, expect, it } from "vitest";

import { createHttpArtApi, sha256Hex } from "@/lib/art-api";

describe("createHttpArtApi", () => {
  it("builds image URLs", () => {
    const api = createHttpArtApi();
    expect(api.tvThumbnailUrl("MY_F0001")).toBe("/art/MY_F0001/thumbnail");
    expect(api.thumbnailUrl("sha256:ab")).toBe("/library/sha256%3Aab/thumbnail");
    expect(api.thumbnailUrl("tv:SAM-F0101", "1793577956")).toBe("/library/tv%3ASAM-F0101/thumbnail?v=1793577956");
    expect(api.imageUrl("tv:SAM-F0101")).toBe("/library/tv%3ASAM-F0101/image");
    expect(api.stagedImageUrl("0123abcd")).toBe("/library/staging/0123abcd/image");
  });

  it("hashes files as vigo-core does", async () => {
    expect(await sha256Hex(new Blob(["abc"]))).toBe("ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad");
  });

  it("posts to staging and maps error bodies to Connect codes", async () => {
    const OriginalXHR = globalThis.XMLHttpRequest;
    const opened: string[] = [];
    const sent: FormData[] = [];
    class FakeXHR {
      status = 400;
      responseText = JSON.stringify({ code: "invalid_argument", message: "The file's hash does not match." });
      responseType = "";
      upload = { onprogress: null };
      onload: (() => void) | null = null;
      open(_m: string, url: string) {
        opened.push(url);
      }
      send(body: FormData) {
        sent.push(body);
        queueMicrotask(() => this.onload?.());
      }
      abort() {}
    }
    globalThis.XMLHttpRequest = FakeXHR as unknown as typeof XMLHttpRequest;
    try {
      const err = await createHttpArtApi()
        .stage(new File(["x"], "a.jpg", { type: "image/jpeg" }), "00ff")
        .catch((e: unknown) => e);
      expect(err).toMatchObject({ code: Code.InvalidArgument, rawMessage: "The file's hash does not match." });
      expect(opened).toEqual(["/library/staging"]);
      expect(sent[0].get("sha256")).toBe("00ff");
    } finally {
      globalThis.XMLHttpRequest = OriginalXHR;
    }
  });
});
