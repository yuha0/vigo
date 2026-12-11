# vigo

**Your Samsung The Frame, on your terms.**

vigo is a self-hosted home for your Frame TV. Curate your art, run your own slideshows and control the TV from any browser or from Apple Home. It all runs on your own network, with no cloud.

<p align="center">
  <img src="screenshots/tour.webp" width="720" alt="vigo: home, gallery, remote and Apple Home">
</p>

<p align="center">
  <a href="screenshots/home.webp"><img src="screenshots/home.webp" height="80" alt="Home"></a>
  <a href="screenshots/gallery.webp"><img src="screenshots/gallery.webp" height="80" alt="Gallery"></a>
  <a href="screenshots/remote.webp"><img src="screenshots/remote.webp" height="80" alt="Remote"></a>
  <a href="screenshots/homekit.webp"><img src="screenshots/homekit.webp" height="80" alt="Apple Home settings"></a>
  <a href="screenshots/remote-homekit.webp"><img src="screenshots/remote-homekit.webp" height="80" alt="Control Center remote"></a>
</p>

## Features

- **Art Mode, one tap away.** Turn it on, pick a piece and the TV wakes up showing it.
- **Your whole collection in one place.** Uploads, your own folders and the Art Store, with thumbnails, tags, filters and search.
- **Folder import and TV sync.** Point vigo at a folder and new images show up in your library on their own. Mark what you want on the TV and vigo keeps it there, oriented and fitted for the screen.
- **Slideshows your way.** Rotate any mix of artworks every minute or every week, in order or shuffled.
- **Crop and upload from the browser.** vigo flags images that won't look their best and lets you crop them to 16:9 on the spot.
- **Fine-tune the picture.** Brightness, colour temperature, motion sensor and more, always in step with the TV.
- **Apple Home.** The Frame gets its own TV tile and Control Center remote, plus switches for Art Mode, "keep art on", presence and brightness. Hook up an occupancy sensor and the art stays on while someone's in the room.
- **A full remote** in your browser, installable as an app on your phone.
- **Built to run highly available.** Multiple replicas with leader election, mutual TLS, encrypted secrets, Prometheus metrics and structured logs.

Tested on The Frame 2024 (`QN75LS03DAFXZA`, Tizen 9).

## Getting started

vigo ships as two images for `linux/amd64` and `linux/arm64`:

- `ghcr.io/yuha0/vigo-core`: the TV connection, API and web app
- `ghcr.io/yuha0/vigo-home`: the Apple Home bridge

You'll need PostgreSQL 18 and a CA for mutual TLS (cert-manager works well). [deploy/](deploy/) has a ready-to-adapt Kubernetes setup, and [deploy/README.md](deploy/README.md) walks through it.

On the TV, once:

- Sign in to a Samsung account from the TV's settings.
- Turn on **IP Remote**, and set Device Connection Manager › Access Notification to **First Time Only**.
- Make sure vigo-core reaches the TV from the TV's own subnet, either directly or through a masquerading router ([details](docs/tv-api.md)).
- Press **Allow** on the TV when vigo pairs.

For Apple Home, your Apple devices need to discover vigo-home over mDNS and reach its HomeKit ports. Any VLAN works as long as mDNS gets across.

## Learn more

- [Design](docs/design.md): architecture, API, storage, security and development
- [TV API notes](docs/tv-api.md): how The Frame's local API behaves

## License

[MIT](LICENSE). vigo is an independent project and is not affiliated with Samsung or Apple.
