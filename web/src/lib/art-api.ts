import { fromJson } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";

import { StagedPhotoSchema, type StagedPhoto } from "@/gen/vigo/core/v1/library_pb";
import { notifySessionLost } from "@/lib/session";

export type UploadOptions = {
  onProgress?: (fraction: number) => void;
  signal?: AbortSignal;
};

/** The hex SHA-256 of a file's bytes, as vigo-core identifies content. */
export async function sha256Hex(file: Blob): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", await file.arrayBuffer());
  return [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

/** vigo-core's plain-HTTP image endpoints, kept apart from the RPC clients. */
export interface ArtApi {
  /** Thumbnail of a TV content id, e.g. the TV's current selection. */
  tvThumbnailUrl(contentId: string): string;
  /**
   * Thumbnail of a library artwork. `version` (e.g. from updated_at) changes the
   * URL after a refresh, so neither the browser nor the service worker serves the old image.
   */
  thumbnailUrl(artworkId: string, version?: string): string;
  /** Upright preview of a library artwork for the crop editor (long side at most 2048). */
  imageUrl(artworkId: string): string;
  /** Preview of a staged photo (long side at most 2048), for the title screen and its crop. */
  stagedImageUrl(stagingId: string): string;
  /**
   * Stages a photo for import. `sha256` is the hex hash of `file`. Content vigo
   * already has is not staged: the result then carries the existing artwork.
   */
  stage(file: Blob, sha256: string, options?: UploadOptions): Promise<StagedPhoto>;
}

const codeByName = new Map<string, Code>(
  Object.entries(Code)
    .filter(([, v]) => typeof v === "number")
    .map(([k, v]) => [k.replace(/[A-Z]/g, (c, i) => (i ? "_" : "") + c.toLowerCase()), v as Code]),
);

function errorFromBody(status: number, text: string): ConnectError {
  try {
    const body = JSON.parse(text) as { code?: string; message?: string };
    const code = body.code ? codeByName.get(body.code) : undefined;
    if (code !== undefined) return new ConnectError(body.message ?? "", code);
  } catch {
    // Not a JSON error body; fall through to the HTTP status.
  }
  const byStatus: Record<number, Code> = {
    400: Code.InvalidArgument,
    401: Code.Unauthenticated,
    404: Code.NotFound,
    409: Code.AlreadyExists,
    413: Code.ResourceExhausted,
    429: Code.ResourceExhausted,
  };
  if (byStatus[status] !== undefined) return new ConnectError(text || `HTTP ${status}`, byStatus[status]);
  if (status >= 500) return new ConnectError(text || `HTTP ${status}`, Code.Unavailable);
  return new ConnectError(text || `HTTP ${status}`, Code.Unknown);
}

const enc = encodeURIComponent;

export function createHttpArtApi(baseUrl = ""): ArtApi {
  return {
    tvThumbnailUrl: (id) => `${baseUrl}/art/${enc(id)}/thumbnail`,
    thumbnailUrl: (id, version) => `${baseUrl}/library/${enc(id)}/thumbnail${version ? `?v=${enc(version)}` : ""}`,
    imageUrl: (id) => `${baseUrl}/library/${enc(id)}/image`,
    stagedImageUrl: (id) => `${baseUrl}/library/staging/${enc(id)}/image`,
    stage(file, sha256, { onProgress, signal } = {}) {
      return new Promise<StagedPhoto>((resolve, reject) => {
        const form = new FormData();
        form.append("sha256", sha256);
        form.append("file", file);

        // XHR rather than fetch: fetch still has no upload progress events in Safari.
        const xhr = new XMLHttpRequest();
        xhr.open("POST", `${baseUrl}/library/staging`);
        xhr.responseType = "text";
        xhr.upload.onprogress = (e) => {
          if (e.lengthComputable) onProgress?.(e.loaded / e.total);
        };
        xhr.onload = () => {
          if (xhr.status === 201 || xhr.status === 200) {
            try {
              resolve(fromJson(StagedPhotoSchema, JSON.parse(xhr.responseText), { ignoreUnknownFields: true }));
            } catch (err) {
              reject(ConnectError.from(err, Code.Internal));
            }
          } else {
            const err = errorFromBody(xhr.status, xhr.responseText);
            if (xhr.status === 401 || err.code === Code.Unauthenticated) notifySessionLost();
            reject(err);
          }
        };
        xhr.onerror = () => reject(new ConnectError("Upload failed: vigo could not be reached.", Code.Unavailable));
        xhr.onabort = () => reject(new ConnectError("Upload cancelled.", Code.Canceled));
        signal?.addEventListener("abort", () => xhr.abort(), { once: true });
        xhr.send(form);
      });
    },
  };
}
