# vigo — design

`vigo` controls one Samsung The Frame (LS03D, 2024, Tizen 9) over the TV's local WebSocket API, serves a web UI for it, and exposes it to Apple Home.

The TV's behaviour is documented in [`tv-api.md`](tv-api.md), observations made on one specific TV. Everything in this document that depends on TV behaviour cites that research rather than restating it; read it before changing `internal/samsung` or `internal/tv`.

## Components

```
 browser / PWA ──Connect──▶ vigo-core (Go) ──wss / REST / D2D TCP──▶ TV
                    │          │   ▲  reverse-proxies /vigo.home.v1.* to vigo-home
                    │          ▼   │  Connect/gRPC, both directions
                    └───────▶ vigo-home (Node, HAP-NodeJS) ──HAP over mDNS──▶ Apple Home
```

| Component | Language | Directory | Owns |
|---|---|---|---|
| vigo-core | Go | `cmd/vigo-core`, `internal/` | TV connection, the database (the only component with access), the public API, integration trust and leadership, serving the web UI |
| vigo-web | TypeScript, React | `web/` | the UI; built into vigo-core with `embed` |
| vigo-home | TypeScript, Node | `home/` | Apple Home accessories. Stateless: its HAP state lives in vigo-core's database, reached only through vigo-core's API |

vigo-home is a client of vigo-core like the browser is. It never talks to the TV or the database.

**No component depends on the Kubernetes API.** Kubernetes provides scheduling, the mounted PKI directory, database credentials and the encryption keyring, nothing else.

### Why vigo-home is a separate Node process

vigo-home is built on HAP-NodeJS, the actively maintained HomeKit stack behind Homebridge. It brings a proven implementation of pairing, the Television service and the Control Center remote, and it keeps up with Apple's changes. It runs on Node's own networking and crypto, so it lives in its own process next to the Go binary.

The split also isolates failures: the TV token and the HomeKit pairing state break and recover independently, and a HomeKit crash never drops TV control.

### Network requirements

- **The TV must see vigo-core's traffic as coming from its own subnet** (it refuses WebSocket clients from anywhere else; `tv-api.md` §1). Either run vigo-core on that subnet or have the router masquerade traffic to the TV. With the latter, vigo-core is an ordinary pod; no `hostNetwork`.
- **Apple devices must discover vigo-home over mDNS and reach its HAP ports** (51830 for `tv`, 51831 for `bridge`; `--hap-port-tv`, `--hap-port-bridge`). mDNS is link-local, so vigo-home needs an interface where its announcements reach your home hubs and iPhones. That can be their own network, or another VLAN with mDNS reflected between the two. vigo-core must also reach vigo-home's `:8081` at the address it registers (`--advertise-address`, default `POD_IP`). In Kubernetes, either of these works:
  - **`hostNetwork`** on a node attached to such a network. Use `dnsPolicy: ClusterFirstWithHostNet` so it can resolve the vigo-core Service, and a pod anti-affinity on its own pods: replicas bind the same host ports, so two must never share a node. Other mDNS/HAP advertisers such as Homebridge can share a node with it, since each uses its own HAP port and mDNS sockets are shared.
  - **A secondary pod interface** on such a network, e.g. a Multus macvlan attachment, with `--hap-bind` (`VIGO_HAP_BIND`) naming it (e.g. `net1`) so HAP binds and advertises only there. The pod's primary interface stays on the cluster network, where vigo-core reaches it.

| Listener | Component | Clients | Authentication |
|---|---|---|---|
| `:8080` HTTP | vigo-core | browsers, through a private ingress or gateway | password session (see Authentication) |
| `:8443` HTTPS | vigo-core | vigo-home, other vigo-core replicas | mTLS |
| `:8081` HTTPS | vigo-home | vigo-core | mTLS |

## API contract

**`proto/` is the single source of truth.** Every cross-component call is defined there and code is generated with `buf`:

| Package | Served by | Called by |
|---|---|---|
| `vigo.core.v1` | vigo-core (`:8080` and `:8443`) | vigo-web, vigo-home |
| `vigo.home.v1` | vigo-home (`:8081`) | vigo-web, through vigo-core's reverse proxy |
| `vigo.integration.v1` | vigo-core (`:8443` only) | integrations such as vigo-home |

Generated code is committed: Go in `gen/go`, TypeScript in `web/src/gen` and `home/src/gen` (`web` and `home` are independent npm projects with their own lockfiles, so each gets its own copy). Both must pin the same `@bufbuild/protobuf` version as `protoc-gen-es`. Never edit generated code; change the `.proto` and run `make gen`.

Transport is [Connect](https://connectrpc.com): vigo-core serves Connect, gRPC and gRPC-Web on one port. The browser uses the Connect protocol; vigo-home uses gRPC.

### Rules for changing the contract

- Additive changes only within `v1`: new fields, new RPCs, new enum values. Never renumber or reuse a field number; mark removed fields `reserved`.
- Every enum's zero value is `*_UNSPECIFIED` and means "unknown". Clients must handle enum values they do not recognise.
- A change to `proto/` lands together with the regenerated code in the same change.

### Non-RPC HTTP endpoints on vigo-core

Binary payloads don't suit RPC, so these are plain HTTP:

| Method | Path | Notes |
|---|---|---|
| `GET` | `/art/{content_id}/thumbnail` | `image/jpeg`, `ETag`: the stored thumbnail of the content's artwork (a vigo upload maps to the artwork it was uploaded from) |
| `GET` | `/library/{artwork_id}/thumbnail` | `image/jpeg`, `ETag`: stored in PostgreSQL and served by any replica (see Thumbnails) |
| `GET` | `/library/{artwork_id}/image` | `image/jpeg` crop-editor preview of the stored image, long side at most 2048 |
| `POST` | `/library/staging` | `multipart/form-data`: `file`, `sha256` (hex of `file`, checked). Stages a photo for the title screen; nothing is stored in the library yet (see Import). Responds `201` with `vigo.core.v1.StagedPhoto` as protojson, or `200` with a `StagedPhoto` naming the existing artwork if vigo already has the content. Errors are `{"code": "...", "message": "..."}` using Connect error code names |
| `GET` | `/library/staging/{staging_id}/image` | `image/jpeg` preview of a staged photo, long side at most 2048, for the title screen and its crop editor. It is made when the photo is staged and served from the staging area |
| `GET` | `/healthz` | process is alive |
| `GET` | `/readyz` | ready to serve |
| `GET` | `/metrics` | Prometheus |
| `*` | `/vigo.home.v1.HomeService/*` | reverse proxy over mTLS to the endpoint the `homekit` integration leader registered; `503` (Connect `unavailable`) when none is registered or it is down |
| `GET` | `/*` | the embedded web UI, SPA fallback to `index.html` |

vigo-home serves Connect on `:8081` (mTLS). `/healthz`, `/readyz` and `/metrics` are on a separate plain-HTTP port on both components (`:9090`) so probes and Prometheus need no client certificate.

### Live updates

`TVService.WatchEvents` is a server stream. Its first message is always a full `Status`; after that it carries deltas and fresh `Status` snapshots whenever any status field changes. Clients reconnect with backoff on stream end and treat the first message after reconnect as authoritative. A stream that has carried nothing for a minute gets the current `Status` again, so proxies with an idle timeout (Envoy's default is 5 minutes) keep it open. Proxies must not put a request timeout on it.

### Trust

- **Browsers:** a single password and a session cookie; see Authentication below. `:8080` is still meant for a private network; the password is a second line, not a reason to expose it.
- **Between components: mutual TLS.** Every component gets `--pki-dir`, a directory holding `tls.crt`, `tls.key` and `ca.crt` (the layout of a cert-manager Certificate Secret; any PKI can produce it). Peers must chain to `ca.crt`, and are **authorized by URI SAN**, never by hostname:

  | Identity (URI SAN) | Allowed to |
  |---|---|
  | `spiffe://vigo/core` | call vigo-core's `:8443` (non-leader proxy hop), call integrations |
  | `spiffe://vigo/integration/<kind>` | call `vigo.core.v1` and `vigo.integration.v1` on `:8443` as integration `<kind>` |

  An integration needs no other configuration: a certificate from the system CA with its identity is its registration.
- **Hot reload.** Both components watch `--pki-dir` and swap certificates and the CA pool without restarting (Go: `tls.Config` `GetCertificate`/`GetClientCertificate`/`VerifyPeerCertificate` reading the current material; Node: `setSecureContext` and a fresh client agent). Renewal must never require a restart.
- **One CA per system.** In Kubernetes the CA is namespaced: a self-signed `Issuer` bootstraps a CA `Certificate`, which backs a CA `Issuer` that signs the leaves, all in the `vigo` namespace. A namespaced Issuer can only be referenced by Certificates in its own namespace, so a compromise of another namespace cannot mint vigo identities, and nothing cluster-wide is involved beyond cert-manager itself.

#### Authentication

The browser listener (`:8080`) is protected by one password, with no username (`vigo.core.v1.AuthService`). `:8443` is mTLS and `:9090` (probes, metrics) stays open.

- **First visitor sets it.** While no password is stored, the web UI offers `SetupPassword`. It succeeds once: the password row is a single-row insert-if-absent, so concurrent first visitors on any replicas cannot both win. Afterwards it is `failed_precondition`. `vigo-core reset-password` deletes the password and every session, and the next visitor sets a new one.
- **Storage.** argon2id (64 MiB, 3 passes, 4 lanes, 16-byte salt, 32-byte key) as a PHC string carrying its own parameters, in `web_password`. Passwords are 12 characters to 1024 bytes (`GetAuthState.min_password_length`).
- **Sessions.** A random 32-byte token in cookie `vigo_session` (`HttpOnly`, `Secure`, `SameSite=Strict`, `Path=/`); `web_sessions` stores only its SHA-256. Expiry slides to 30 days after the last use, written at most once an hour. Logout deletes the session; `ChangePassword` needs the current password and ends every other session.
- **Enforcement.** Without a valid session every RPC and HTTP endpoint on `:8080` answers `unauthenticated` (HTTP 401, `{"code","message"}`), including `/art/*`, `/library/*`, `/sources/*` and the HomeService proxy. Open: `AuthService.GetAuthState`, `SetupPassword` and `Login`, and the web UI's static files with the `index.html` fallback, so the sign-in page can load. Any replica checks sessions (a database lookup) and serves `AuthService` itself; other API calls are then forwarded to the leader as usual, cookies intact.
- **Guessing.** `Login`, `SetupPassword` and `ChangePassword` share a token bucket per client address (5 attempts, then one per 10 seconds) and a global one, per replica; over the limit is `resource_exhausted`. The client address is the connection's, or `X-Forwarded-For` only from a `--trusted-proxy` network. A wrong password always gets the same answer, and comparisons are constant-time.
- **Cross-site requests.** `SameSite=Strict` is the defence; in addition, state-changing requests (every RPC is a POST, as is upload) need an `Origin`, or else `Referer`, naming the request's host or a `--public-origin`, otherwise 403.
- Passwords and tokens are never logged. Metrics: `vigo_auth_logins_total{outcome}` and `vigo_auth_sessions`.

## TV semantics the API commits to

These come from verified research and are deliberately reflected in the API shape:

- **"Selected", never "displaying".** Nothing the TV reports says whether the panel is lit. `Status.selected_art` is what the TV has selected, and the TV is its only record: vigo reads `get_current_artwork` whenever it refreshes the art state (on connect, on `Refresh`, and after deleting the selected artwork) and follows `select_image` replies and `image_selected` events in between (docs/tv-api.md §5 "Selecting artwork"). vigo stores no selection of its own. `Status.showing_art` means only `power == ON && art_mode == ON`.
- **Show Art never changes the selection while the TV is awake.** Awake in TV mode it only turns Art Mode on; awake in Art Mode it does nothing. It sends `select_image` only for a `content_id` the caller passed, or to wake or light the panel (from motion-sleep, and after a `KEY_POWER` wake), and then selects what `get_current_artwork` reports.
- **vigo does not predict whether the TV can show an artwork.** Every artwork the TV lists can be selected. Whether the TV can show it (an Art Store item may need downloading or a subscription) is the TV's call: it shows its own error on screen, and vigo reports whatever the request returned, an error code or no reply (docs/tv-api.md §5 "Art Store artwork").
- **At most one slideshow runs: native or vigo's** (see Slideshows). `Status.slideshow` reports both, and its `kind` says which runs.
- **Setters are verified by re-reading.** `UpdateSetting` sends `set_<key>`, then re-reads `get_artmode_settings`. `confirmed = false` means the TV acknowledged but the value didn't change.
- **`KEY_POWER` is never sent raw.** Its effect depends on state, and from motion-sleep it powers the TV fully off. `SendKey` rejects it. Waking is `ShowArt`, which implements the state-dependent wake algorithm.
- **No remote power-off.** Long-press `KEY_POWER` over the websocket (3s and 6s holds) was tested and left the TV on. There is no `PowerOff` RPC until a working method is verified.
- **`select_image` omits `category_id`**, and **uploads use one uuid for `id`, `request_id` and `conn_info.id`**.
- **Unknown art requests get no reply.** Every art request has a timeout; a timeout is reported as `deadline_exceeded`, never retried blindly.
- **Some Art Store items have no thumbnail.** The TV opens the D2D socket for them and closes it without data (22 of 106 items on 2026-11-01, consistently per item). That is `404`, recorded as `missing` in the thumbnails table and rechecked weekly, and the UI shows a placeholder.
- **D2D sockets are dialed 500ms after the TV announces them.** Connecting immediately fails most of the time (verified 2026-11-01; see `internal/samsung/client.go`).
- **No art host** (Art Mode not entered since boot) is a distinct, surfaced state (`CONNECTION_STATE_NO_ART_HOST`), not a hang.
- **Model string changes are surfaced loudly** as a `Warning`, since the REST `model` encodes the Tizen generation and firmware changes are the main operational risk.

## Slideshows

Two slideshows, and at most one runs. Starting one stops the other; turning the slideshow off stops both.

- **Native slideshow** is the TV's own, over My Photos (`MY-C0002`, every upload) or Favourites (`MY-C0004`). The TV is its only record: `UpdateSlideshow` sends `set_slideshow_status` and re-reads `get_slideshow_status`, since the TV announces no change made over the API; changes made on the TV arrive as `slideshow_changed`. Its intervals are the ones the TV accepts (3 minutes to a week). Favourites can be changed with `LibraryService.SetFavourite`, which sends `change_favorite`; the TV takes only Art Store items and refuses uploads with `error_code: -7`, so the native slideshow cannot play a chosen subset of uploads (docs/tv-api.md §5 "Slideshow"). The UI offers the heart only on Art Store art. Favourites are read back from the mirror as the `tv-category/MY-C0004` tag, refreshed on `favorite_changed`.
- **vigo slideshow** is a timer on the leader. Its settings and progress (the `vigo_slideshow` section of `config`) and its artworks (`artworks.vigo_slideshow_position`) live only in the database. Any artwork can be in it. Positions are 1..n in play order, 0 is not in it, and they stay gapless: `SetVigoSlideshowMembership` appends or removes and closes the gap, a deleted artwork's gap is closed in the same transaction, and a cropped artwork, which is a new artwork since identity is the content hash, takes its original's position. The Gallery's slideshow view (`/gallery/slideshow`) edits the order and membership as a draft; Save sends the whole list with `SaveVigoSlideshow`, which renumbers in one transaction and fails with `aborted`, saving nothing, if the slideshow is no longer the list the draft started from (e.g. an artwork was deleted in another tab). `Status.slideshow.vigo` is published from what was stored. When the interval has passed it selects the next artwork on the TV with `select_image`, the same as a tap in the Gallery, so `Status.selected_art` stays the TV's own record of what is selected. It changes artwork only while `Status.showing_art`, so it never wakes the panel; a change that falls due while the TV is off or in TV mode happens when art is back. Starting it makes the first change due at once. An artwork the TV fails to show is passed over and raises the `vigo_slideshow` warning until a change succeeds. 
- **The TV starting its own slideshow stops vigo's**: when the TV reports a native slideshow running (from its menu, or found on a refresh), vigo slideshow is stopped and stored as stopped.

## State and storage

**All state lives in PostgreSQL, owned by vigo-core.** The only files vigo writes are scratch copies in the staging area (see Import). vigo-home persists through `vigo.integration.v1` `ListState`/`PutState`/`DeleteState`.

- Driver `pgx`, schema migrations embedded and applied at startup under the leader lock.
- Connection via `--database-url-file` (a libpq URI; in Kubernetes CloudNativePG's `<cluster>-app` Secret, key `uri`) with `sslmode=verify-full` against the cluster CA.
- The application role owns only its database.

| Table | Contents |
|---|---|
| `tv_credentials` | TV token (encrypted), client name, `created_at`, `last_verified_at`, `invalidated_at` |
| `config` | one JSON document (`settings`) of sections, each written on its own: `tv` (runtime overrides of TV host, port and client name), `vigo_slideshow` (running, interval, order, the last artwork shown and when), `tv_sync` (the TV storage limit). New settings need no schema change |
| `uploads` | own upload tally, content id → bytes; counts against the TV storage limit |
| `tv_items` | mirror of the TV library from `get_content_list` |
| `thumbnails` | one gallery thumbnail per artwork, with status and retry state (see Thumbnails) |
| `sources`, `source_items` | configured file sources; files seen with path, hash, size, mtime (what import has already read) |
| `artworks`, `artwork_tags` | the library: source, name, title, `want_on_tv`, TV copy, sync state (see Art library and sources) |
| `artwork_images` | the image of every artwork in vigo, stored out of line and uncompressed |
| `model_history` | REST model strings seen, for the model-change warning |
| `leader` | the current vigo-core leader's identity and `:8443` address |
| `integrations` | per kind: leader instance, registered endpoint, certificate identity, last seen |
| `integration_state` | per kind, key → value (encrypted) and version |

### Encryption of secrets

Values that grant access are encrypted by vigo-core before they reach the database: the TV token and every `integration_state` value (HAP state holds long-term private keys and paired controllers).

- AES-256-GCM, a random 96-bit nonce per write, and additional authenticated data binding the ciphertext to its table, column and row key, so a value cannot be moved to another row.
- Each value records the id of the key that encrypted it. The keyring comes from `--keyring-file` (JSON: a primary key id and base64 32-byte keys), never from the database, so dumps and backups are useless without it. Rotation: add a key and make it primary; new writes use it, old ones still decrypt, and vigo-core re-encrypts old rows in the background.
- In Kubernetes the keyring is a Secret that must be backed up outside the cluster (for example as a SealedSecret in git): it must outlive the cluster, because restoring a database backup needs it.

The TV token and the HAP pairing state need a human to recover. Never delete either automatically.

## Leader election

**PostgreSQL advisory locks.** Off by default (`--leader-elect`); with it off the process is always active, which is how a single replica runs. No Kubernetes objects are involved.

- **vigo-core:** every replica tries `pg_try_advisory_lock` on a dedicated session. The holder is leader: it holds the TV connection and writes its `:8443` address to `leader`. If its session dies, Postgres releases the lock.
- **Every vigo-core replica serves the API.** A non-leader reverse-proxies each request to the leader over mTLS. All replicas stay Ready, so rolling updates never wait on leadership.
- **Integrations:** `IntegrationService.AcquireLeadership` is a stream; vigo-core backs each stream with an advisory lock (keyed by integration kind) on its own database session. A replica acts as leader only while its stream reports `LEADER`.
- **On losing leadership, exit.** A process that stops being leader terminates and restarts as a standby. No in-process demotion paths.

`replicas: 1` must work, but no code may assume it: no unguarded writes, no "only one of me" shortcuts.

## Art library and sources

vigo keeps its own library of artworks (`vigo.core.v1.LibraryService`). **vigo is the primary store; the TV is a small cache of it.** Every artwork vigo holds has its image bytes in PostgreSQL. Getting an artwork into vigo ("import") and getting it onto the TV ("TV sync") are separate steps: importing never touches the TV, and the TV only ever receives what the user asked for.

### Sources

Every artwork comes from exactly one source: the one that first brought its content into vigo. A source shows up in the Gallery's source menu.

| Source | Id | `--source` | Image bytes in vigo | Contents |
|---|---|---|---|---|
| Art Store | `art-store` | `art-store`, `art-store=true` or `art-store=false`; on when not given | no (the TV's thumbnail only) | Samsung content on the TV (`preinstall`, `server`) |
| a file source | the URL's `id` | `file:///path?id=<id>`, optionally `=true` or `=false` after the URL; repeatable | yes | image files under a directory, imported |
| Uploads | `upload` | none: always on | yes | photos added in the web UI |
| Other TV uploads | `tv` | none: always on, listed only when it has artworks | no (the TV's thumbnail only) | uploads on the TV that vigo did not make |

- **`--source <spec>[=true|false]`** is the one way to configure a source, for every kind now and later: the spec names the source (`art-store`, or a URL whose scheme names its kind), and a trailing `=true` or `=false` enables or disables it (enabled when omitted). Ids `true` and `false` are reserved so the suffix is never ambiguous. Naming one source twice is an error.
- **A disabled source** is not imported or mirrored into the library, and it and its artworks are not listed. Its artworks already in vigo stay stored (deletion is only ever a user action) and appear again when it is enabled; TV sync goes on treating them by `want_on_tv`. Disabling the Art Store stops listing Art Store items and downloading their thumbnails; they stay on the TV and the TV can still select them. The mirror (`tv_items`) still records them, since the TV's content list is one listing.
- **Uploads and file sources are vigo's own.** Their artworks are stored in vigo and can be titled, cropped, deleted and sent to the TV. Art Store and Other TV uploads exist only on the TV: they can be selected, and an Other TV upload can be deleted from the TV, but vigo has no image to send or edit, and they keep their content id as their name.

### Identity and names

| Artwork | Id | Generated name |
|---|---|---|
| imported into vigo (upload or file source) | `sha256:<hex of the bytes as received>` | `UPLOAD-<first 8 hex of the hash>` |
| on the TV only (Art Store, Other TV uploads) | `tv:<content_id>` | the content id, e.g. `SAM-F0222` |

- **The bytes as received decide identity.** The browser hashes what it is about to send, so it can find duplicates before uploading anything; a file source hashes the file. Identical content is one artwork, wherever and however often it arrives.
- **The TV reports no names** (docs/tv-api.md §5 "What an item carries — no names"), and vigo never derives a name from a file name: they are unreliable and a path is untrusted input. Every artwork gets a generated name (`artworks.name`), and an artwork stored in vigo (Uploads, file sources) may have a **title** (`artworks.title`, nullable), which the user sets: new uploads start with the title the user entered on the title screen, file-source imports with none. An artwork is shown as its title, else its name.
- **Names and titles are unique.** Names are unique by construction: content ids are, and if two different contents share the first 8 hex digits the later one's name takes 16 (`UPLOAD-<16 hex>`), so no artwork is ever renamed. Titles are unique among titles, compared case-insensitively (a unique index on `lower(title)`), and a title may not equal another artwork's name. A title in use is `already_exists`.
- Titles are 1 to 120 characters with no control characters, trimmed; an empty title clears it. `SetArtworkTitle` sets it; Art Store and Other TV uploads cannot have one (`failed_precondition`).

### Import

**Browser uploads** (the upload source) go through a **staging area** first, so the user can check, title and crop photos before anything is stored:

1. The user picks one or more photos. HEIC is converted to JPEG in the browser (see Browser uploads), and the browser computes the SHA-256 of each file it would send.
2. `CheckImports` reports which hashes vigo already has, with the existing artwork. The browser also finds repeats within the batch. Duplicates are not sent.
3. Every other photo is sent to the staging area: `POST /library/staging` (multipart `file`, `sha256`). vigo checks the hash and that the file is a JPEG or PNG of at most 64 MiB, and stores it as received under `--staging-dir` with its hash, upright dimensions and a preview (upright JPEG, long side at most 2048). Previews are made one at a time across all requests, since decoding a photo takes tens of MB, so a batch never decodes photos side by side; the response is sent once the preview is written. A photo that turns out to be a duplicate after all is answered with the existing artwork and not staged.
4. The title screen shows every photo with its staged preview (`GET /library/staging/{id}/image`) and a title field prefilled with its file name without the extension. Each staged photo can be cropped there, with the crop editor at 16:9. Duplicates, of the library or of an earlier photo in the batch, are greyed out, say what they duplicate, cannot be titled and will not be saved.
5. **Save** checks titles unique within the batch in the browser, then sends `ImportStaged` with every staged photo's id, title and crop. vigo checks every title against the library before importing anything: a clash fails the whole request with `already_exists` and the clashing items marked, so the user edits them and saves again. Otherwise each photo is imported (cropped first, if a crop was given) and removed from staging; one failing does not stop the others, and the results report each. Closing the dialog without saving discards the staged photos (`DiscardStaged`).
6. Importing stores the photo in vigo only. It reaches the TV once it is marked for the TV and a TV sync runs (see TV sync).

**The staging area** is a directory (`--staging-dir`) that every vigo-core replica can reach, because the leader that receives a photo may not be the one that imports it: in Kubernetes a ReadWriteMany volume. Staging is only scratch space, but it outlives a change of leader, so photos on someone's title screen survive a failover. The leader's reconciliation deletes staged photos older than 7 days. When the filesystem is full (`ENOSPC` or `EDQUOT`) while staging a photo, vigo deletes the oldest staged photos, and leftovers of interrupted writes, until the new one fits, sparing anything staged in the last hour; if that is not enough the upload fails with `resource_exhausted`. The database never refers to it.

**File sources** are imported by a loop on the leader, every `--source-sync-interval` (default 10 minutes) and on `SyncSource`:

- The source is scanned. A file whose path, size and modification time are unchanged since the last scan is not read again (`source_items` keeps path, size, mtime and hash).
- A file with new content is read and hashed. If vigo already has that hash, it is a duplicate and is skipped. Otherwise it is imported like an upload, with no title.
- **A file is imported once.** Removing, renaming or changing a file never deletes or changes an artwork in vigo, and deleting an imported artwork in vigo does not bring it back while the file is unchanged: `source_items` remembers the path's hash. Only a file with content the source has not seen before is imported.
- A source whose root is missing or unreadable is an error, never an empty source. A file being written (empty or undecodable) is skipped until a later scan.
- File sources are read-only to vigo: it never writes, renames or deletes files.

**What importing stores.** JPEG and PNG only. A crop chosen while staging is applied first. The image is decoded with its EXIF orientation applied, scaled down (never up) to fit 7680x4320 so a 16:9 crop still has 4K pixels, and re-encoded in its own format (JPEG quality 92, PNG), which drops all metadata such as GPS position. The result goes in `artwork_images` (out of line, uncompressed: JPEG and PNG do not compress). The id stays the hash of the bytes as received. The thumbnail is rendered at the same time, and the size of the TV upload is computed once (`artworks.tv_size_bytes`: the image as `internal/imageprep` would send it, padded to 3840x2160) for the storage limit. At most 256 MiB per file.

### TV sync

Each artwork vigo holds has two flags:

- **`want_on_tv`**: what the user wants. Set and cleared in the Gallery, one artwork at a time or for a selection, and cleared in the TV storage screen. New imports start without it.
- **on the TV**: what the TV has, `artworks.tv_content_id` set while the mirror lists that content. Never set by hand.

A **TV sync** brings the TV in line with `want_on_tv`. The Gallery's Sync button runs one now (`SyncTV`); the leader also runs one every `--tv-sync-interval` (default 10 minutes). Both are the same operation, one at a time:

1. **Mirror**: re-read the TV's content list, so the rest works from what the TV has now.
2. **Delete first**: TV copies of vigo artworks no longer wanted, and Other TV uploads the user deleted, in one `delete_image_list` (one by one if the TV refuses the batch). This frees space before anything is added.
3. **Check the limit**: the bytes vigo has uploaded that are still on the TV (`uploads`), plus `tv_size_bytes` of every wanted artwork not on the TV yet, against the TV storage limit (`tv_sync` config section, `limit_bytes`, default 5 GB, set on the TV page). Over the limit, **no upload happens**: `SyncTV` returns the numbers with `over_limit`, the Gallery opens the TV storage screen, and a background sync raises the `tv_storage` warning instead. Art Store items and Other TV uploads do not count: the TV does not report their size (docs/tv-api.md §5 "Storage limits").
4. **Upload** the wanted artworks that are not on the TV, oldest first, one at a time, each padded to 3840x2160 (`internal/imageprep`). Each upload's bytes are recorded in `uploads`.

An unavailable TV stops the sync and leaves the rest for the next one. A failure on one artwork is recorded on it (`sync_state` `ERROR`, with the reason) and retried by the next sync.

**The TV storage screen** lists the vigo artworks on the TV or wanted on it, largest first, with the total against the limit. The user unmarks some and runs Sync again.

**Deletion is only ever a user action in vigo.** A vigo artwork deleted on the TV (from the TV's menu) stays in vigo: it is no longer on the TV and its `want_on_tv` is cleared, so the next sync does not put it back. Deleting an artwork in vigo (`DeleteArtwork`, `DeleteArtworks`) removes it from vigo, and the next sync deletes its TV copy. Proof of a deletion on the TV is unchanged: an `image_deleted` event, or absence from two consecutive complete content listings; vigo's own deletions are recorded before they are sent so they are never mistaken for deletions on the TV.

Sync states, derived from the two flags: `IN_SYNC` (wanted and on the TV), `PENDING_UPLOAD`, `UPLOADING`, `PENDING_DELETE` (on the TV, not wanted, or deleted in vigo), `DELETING`, `LIBRARY_ONLY` (neither), `ERROR` with the reason, and `TV_ONLY` (Art Store and Other TV uploads).

### Tags

Stored in `artwork_tags (artwork_id, tag, origin)`, primary key on the first two, indexed on `tag`, rather than jsonb: exact and prefix filters, counts with `GROUP BY` and set semantics come for free.

| Tag | Origin | Meaning |
|---|---|---|
| `folder/<dir>` | system | for file-source artworks: the directory of the file it was imported from, relative to the root |
| `tv-category/<id>` | system | the TV's `category_id` (opaque; the TV reports no names). `MY-C0004` is Favourites, `MY-C0002` My Photos |
| `slideshow/vigo` | system | in vigo slideshow (`artworks.vigo_slideshow_position` > 0) |
| `status/on-tv` | system | currently on the TV |
| `issue/low-resolution` | system | upright width < 3840 or height < 2160; the TV will upscale |
| `issue/aspect-ratio` | system | more than 1% from 16:9 |
| anything without `/` | user | edited in the UI |

The source is `artworks.source_id`, not a tag: `ListArtworks` filters by `source_id`.

### Thumbnails

Every artwork's gallery thumbnail is stored in PostgreSQL (`thumbnails`, keyed by artwork id, `data` stored uncompressed out of line since JPEGs do not compress), so any replica serves it with an `ETag` and nothing is lost on restart. A request for a thumbnail not stored yet is forwarded to the leader, which renders or downloads it on the spot and stores it.

- **Artworks in vigo** are rendered from `artwork_images` (480 px box, JPEG quality 80) when imported. Content addressing makes them immutable: never rendered again.
- **TV-only artworks** are downloaded from the TV in the background by the leader, after each mirror pass and when items appear, one D2D transfer at a time and only while no interactive TV call is in flight, so a user's request waits at most for the one transfer already running.
- **A stored thumbnail is never downloaded again automatically**: TV artwork does not change. `RefreshThumbnails` queues TV-only artworks for a new download ahead of background work and returns at once; a `LibraryChanged` follows when the new thumbnail is stored, and its new `ETag` busts client caches.
- **Statuses:** `ok`; `missing`, when the TV has no thumbnail for the item (served as `404`, rechecked weekly); `error`, retried with exponential backoff from 1 minute to 6 hours, at most five failures per run. A row is deleted with its artwork.

### Editing

`CropArtwork` takes a rectangle in upright pixels of the stored image, crops and re-encodes it in its own format (JPEG quality 92, or PNG), and imports the result as a new artwork that **replaces** the original in one transaction: the new artwork stays in the original's source and takes its title, `want_on_tv`, user tags and vigo slideshow position, and the original is deleted (so the next sync replaces the TV copy). Offered for any artwork in vigo with the `issue/aspect-ratio` tag; the editor fixes the rectangle at 16:9.

### Browser uploads

`<input type="file" accept="image/*" multiple>`, which on iOS opens the system photo picker. An installed iOS PWA can receive HEIC, which vigo-core cannot decode; the browser converts HEIC to JPEG with `createImageBitmap` and a canvas before hashing and uploading, capping the long side at 4096 pixels (iOS canvas limit; still above 3840).

## Observability

No in-app diagnostics page; vigo emits what standard tooling collects:

- **Logs:** structured JSON to stdout (`log/slog` in Go, `pino` in Node). Every TV request logs request name, duration and outcome. Never log the token.
- **Metrics:** Prometheus at `/metrics`, scraped through a ServiceMonitor. All names start with `vigo_`.

Required vigo-core metrics:

| Metric | Type | Labels |
|---|---|---|
| `vigo_tv_power_state` | gauge (1 for the current state) | `state` |
| `vigo_tv_art_mode` | gauge | `state` |
| `vigo_tv_connection_state` | gauge | `state` |
| `vigo_tv_requests_total` | counter | `request`, `outcome` (`ok`, `error`, `timeout`) |
| `vigo_tv_request_duration_seconds` | histogram | `request` |
| `vigo_tv_setting_unconfirmed_total` | counter | `key` |
| `vigo_tv_protocol_errors_total` | counter | `kind` (unexpected message shapes; firmware-change signal) |
| `vigo_tv_reconnects_total` | counter | `channel` |
| `vigo_tv_d2d_bytes_total` | counter | `direction` |
| `vigo_tv_d2d_duration_seconds` | histogram | `direction` |
| `vigo_leader` | gauge | |

Also on vigo-core: `vigo_db_up`, `vigo_integration_leader` (gauge, label `kind`, 1 while a leader stream is held), `vigo_tls_cert_expiry_seconds` (gauge, label `listener`), `vigo_thumbnails` (gauge, labels `origin` `source`|`tv` and `status` `ok`|`missing`|`error`|`pending`), `vigo_thumbnail_jobs_total` (counter, labels `origin` and `outcome`), `vigo_library_bytes` (gauge, the image bytes vigo stores), `vigo_library_artworks` (gauge, label `sync_state`), `vigo_source_sync_duration_seconds` (histogram, label `source`), `vigo_source_sync_errors_total` (counter, label `source`) and `vigo_tv_storage_bytes` (gauge, label `kind`: `used`, `planned`, `limit`; see "TV sync").

Required vigo-home metrics: `vigo_home_leader`, `vigo_home_paired` (gauge, label `group`), `vigo_home_core_connected`, `vigo_home_characteristic_writes_total` (labels `accessory`, `outcome`), `vigo_tls_cert_expiry_seconds`.

## Apple Home

vigo-home publishes through a `Provider` interface (`home/src/provider.ts`) so the protocol can be swapped. `homekit` is implemented with HAP-NodeJS; `matter` is a stub that reports `implemented: false` (no TV device type is surfaced by Apple Home over Matter).

vigo-home is stateless. HAP-NodeJS reaches storage only through `getItem`, `setItemSync` and `removeItemSync` on `HAPStorage.storage()`; vigo-home replaces that store with one preloaded from `ListState` before HAP starts and written through to `PutState`/`DeleteState`. Characteristic reads come from vigo-core's event stream, and writes are vigo-core RPCs.

### Pairing groups

A HomeKit Television accessory must be published **unbridged** to get a TV tile and appear in the iOS Control Center remote. So there are two independent pairings:

| Group | Contents | Advertised |
|---|---|---|
| `tv` | the Television accessory | always (when vigo-home is active) |
| `bridge` | optional virtual accessories | only while at least one is enabled |

Each group has its own setup code and `X-HM://` setup URI; the web UI renders the QR code from it.

### Accessories

| id | Group | HomeKit service | Behaviour |
|---|---|---|---|
| `television` | `tv` | Television + TelevisionSpeaker + InputSources | Active (the power button), RemoteKey and the speaker go through the remote mapping below. Active reads `power == ON`. Inputs: `art` (Art Mode) → `SetArtMode(true)`; `tv` → `SetArtMode(false)`. |
| `keep_art_on` | `bridge` | Switch | On → `motion_timer = off`. Off → restore the last non-off value (default `5`). Reads on iff `motion_timer == off`. Either write ends presence's hold on the timer |
| `presence` | `bridge` | Switch | For Home automations on occupancy sensors (see below). On → `motion_timer = off` and light the panel. Off → restore the timer, if presence still holds it. Reads its stored state |
| `art_mode` | `bridge` | Switch | `SetArtMode` |
| `art_brightness` | `bridge` | Lightbulb (brightness only) | 0–100% ↔ setting `brightness` range, rounded |

### Presence

The TV's motion sensor can miss people who sit still. `presence` lets other HomeKit sensors (e.g. an mmWave occupancy sensor) keep art on. An accessory cannot read other accessories, so Home automations drive it: "Detects Occupancy" → on, "Stops Detecting Occupancy" → off. No request is known that renews the TV's motion countdown, so presence holds the timer off instead of pulsing.

- **On** sets `motion_timer = off` unless it already is, and then holds the timer: off restores it. It then lights the panel where the TV's own sensor would. Awake in Art Mode (the panel may be dark) it calls `SelectArt` with the selected artwork, which lights the panel and keeps the selection. In motion-sleep it calls `ShowArt`. In TV mode and power-off standby it leaves the panel alone, so a presence signal never interrupts what is being watched or turns on a TV that was turned off. A failure to light the panel is logged; the switch stays on, because the held timer is what keeps art on.
- **Off** restores the last non-off timer (as `keep_art_on` does) if presence holds it. Once the timer is back, the TV's motion sensor decides again.
- **Presence never undoes someone else's timer.** It does not hold a timer that was already off, and it lets go of its hold when the timer is set to anything but `off` from elsewhere, or when `keep_art_on` is written.
- **State** (`on`, `holdsTimer`) is stored in vigo-home's state, so it survives restarts and failover. Disabling the accessory restores a held timer first.
- Writes run one at a time, so a flapping sensor's on/off pairs apply in order.

The iOS remote's buttons are drawn by Apple and cannot be added or removed, so each one is remappable (`HomeService.GetRemoteMapping` / `UpdateRemoteMapping`, stored in vigo-home's state). The mappable controls are the RemoteKeys iOS draws (arrows, select, back, play/pause, information), the speaker's volume (the phone's hardware buttons while the remote is open) and mute, and the power button, which HomeKit delivers as the Television's `Active`: a press while the tile shows off is "power on", while it shows on is "power off". HomeKit has no press, release or hold events, so each control has one action. A control can do nothing, toggle Art Mode, show art, or send a Samsung key from the allow-list in `home/src/homekit/mapping.ts`: the keys [samsungtvws documents](https://github.com/xchwarze/samsung-tv-ws-api/blob/1b7302b1509d62f6c375d8ca401b100ee55670dc/samsungtvws/shortcuts.py), except `KEY_POWER`, which from motion-sleep powers the TV fully off. There is no verified remote power-off, so "power off" can at most switch to TV mode. After a power press the tile reports the TV's real state, not the requested one.

Default mapping:

| Control | Default |
|---|---|
| power on | show art |
| power off | nothing |
| arrows | `KEY_UP` / `KEY_DOWN` / `KEY_LEFT` / `KEY_RIGHT` |
| select | `KEY_ENTER` |
| back | `KEY_RETURN` |
| volume up / down, mute | `KEY_VOLUP` / `KEY_VOLDOWN`, `KEY_MUTE` |
| information, play/pause | nothing |

Only `KEY_UP`, `KEY_ENTER`, `KEY_HOME` and `KEY_VOLUP` have been observed reaching the tested TV. Verify every other key against the TV before relying on it.

## Web UI

React 19 + Vite + TypeScript + Tailwind + shadcn/ui, TanStack Query over the generated Connect client, installable as a PWA.

- **Home:** one layout in every TV state: the navigation rail and a TV card with a fixed-size preview (the selected artwork's thumbnail in Art Mode, labelled "Selected" with the artwork's title or name; a placeholder otherwise), the state, the running slideshow from `Status.slideshow`, and the actions that help. Calls `TVService.Refresh` on load and whenever the page becomes visible.
- **TV:** art-mode settings generated from `ListSettings` (range → slider, enum → segmented control or select, toggle → switch); art mode on/off; Show Art; the slideshow: Off, Native slideshow (source, interval, order) or vigo slideshow (interval, order, artwork count, next change); the TV storage limit with the space vigo's uploads use; TV host/port/client name; pairing flow with "press Allow on the TV" guidance. Unconfirmed setter results are shown, not hidden.
- **Gallery:** the library from `LibraryService`, one source at a time, chosen from a menu of the enabled sources (remembered per device): grid of artworks shown by title or name, with sync-state badges (deleting artworks greyed out until confirmed), tag filter (grouped by namespace) and search, select on the TV (the badge moves when the TV reports the new selection), issue badges, title editing, a crop editor for `issue/aspect-ratio` artworks in vigo, user tag editing, "Keep on the TV" (`want_on_tv`), vigo slideshow membership and Favourites (Art Store only), one at a time or for a selection, marked on the tiles (the slideshow mark shows the position), the slideshow view to reorder (drag, or up/down) and remove with Save, Add photos (on the Uploads source only: pick, title screen, Save; see Import), delete, **Sync** with the TV beside the source menu (see TV sync) and the TV storage screen it opens when over the limit, and, for a file source, its folder status with Import now. Slideshow order is linked beside the title; Select sits with search and Filters.
- **Integrations › Apple Home:** per pairing group, a QR code and setup code when unpaired; accessory enable toggles; reset pairing behind an explicit confirmation.
- **Remote:** on iOS, an "Open iPhone Remote" button (`tvremote://`, unverified, iOS 16+) above the virtual remote; elsewhere just the virtual remote. The virtual remote has no power key.

## Repository layout

```
proto/vigo/{core,home,integration}/v1/  API contract (buf)
gen/go/                      generated Go code, committed (TS goes to web/src/gen, home/src/gen)
cmd/vigo-core/               vigo-core entrypoint (cobra)
internal/
  auth/                      web password, sessions, rate limiting
  errs/                      error kinds mapped to API error codes
  samsung/                   TV wire protocol: wss + Tizen 9 handshake, pairing, art and remote
                             channels, D2D transfers, REST, port probe. No policy.
  tv/                        domain service: state model, wake algorithm, setter verification,
                             selection tracking, polling, event fan-out, KEY_POWER guard
  imageprep/                 EXIF orientation, pad/crop to 3840x2160, JPEG encode
  library/                   artwork index, tags, TV mirror, reconciler
  source/                    Source interface; file/ implementation
  db/                        pgx pool, embedded migrations, queries
  secretbox/                 keyring and AES-GCM envelope encryption
  leader/                    advisory-lock election and leader address
  pki/                       --pki-dir loading, hot reload, SAN authorization
  integration/               IntegrationService: leadership streams, registry, state
  coreapi/                   Connect handlers, HTTP endpoints, leader and home proxies, web embed
  metrics/                   Prometheus collectors
web/                         vigo-web
home/                        vigo-home (provider, homekit, matter, rpc, storage, pki, metrics)
deploy/kustomize/            manifests for the vigo namespace (CNPG, issuers, apps)
```

## Development

Requirements: Go 1.27, Node 26, `buf`, `protoc-gen-go`, `protoc-gen-connect-go` and `protoc-gen-es` on `PATH`, `openssl`, and a PostgreSQL 18 for the database-backed tests and local runs (its URL in `.dev/database-url`). `make help` lists targets: `make dev-pki` creates a throwaway CA and certificates under `.dev/`, `make dev-art` seeds sample images, and `make dev-core ARGS=--fake-tv` runs vigo-core without a TV.

Live TV tests must run from a host the TV accepts WebSocket clients from (its own subnet, or behind the masquerade); from anywhere else only the TV's REST API answers.
