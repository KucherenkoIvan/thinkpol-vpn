---
id: TP-360
title: "A version comes as files you can download and install"
milestone: later
area: repo
stream: clients
repo: thinkpol-vpn
size: M
depends_on: []
refs: [D1, D8, A9]
owner: ""
branch: ""
---

## Goal
Installing thinkpol on a new machine takes one command and no build tools. Today a version is a git tag: whoever wants the program builds it.

## Decisions
- Kept for later (owner, 2026-12-24). The points below were proposed the same day and stand unless the owner says otherwise.
- **Four files per version:** macOS on Apple Silicon, Linux on x64 and on ARM, Windows on x64 with `wintun.dll` inside. Devices and servers use the same program.
- **They are on the version's GitHub release page,** with a checksum file. One command, `make release`, builds them all.
- **One install command per system** downloads the right file, checks it and runs `service install`.
- **The licences of what is inside come along:** each dependency's own text, Wintun's included.
- **Nothing is signed** until there is a tray app, which people download with a browser.
- The first version with files is one that has the Windows kill switch, so not v0.4.0.

## Won't handle
- Intel Macs and Windows on ARM: they build, nobody has run them. Add a file when somebody needs one.
- Homebrew, Linux package repositories, `.pkg` and `.msi`: this is for a few spaces, not for the public.
- Updates that a machine fetches by itself: A9. `service update` with a downloaded file works.
- Keys and the map, which an admin still makes and copies by hand: that is joining by a link (TP-039, TP-050).
- The admin app's and the tray app's releases: their own repositories.

## Done when
On a clean Mac, Linux machine and Windows PC the install command from the page installs that version as the service, and a file that doesn't match its checksum isn't installed.

## Notes
- **Open for the owner:** `go-kernel` has no licence file, and its code is in every binary. Proposed: MIT, as here.
- Sizes on 2026-12-24, stripped: 20 to 24 MB, 8 to 9 MB compressed.
- Two dependencies ask for more than a copyright line: `juju/ratelimit` (LGPL-3.0; read its exception for static linking) and `xtls/reality` (MPL-2.0). Wintun's licence allows shipping the DLL beside a program that uses only its public API.
- macOS and Windows check a file mainly when a browser downloaded it, and `curl` doesn't mark it as such. Smart App Control on Windows 11 can block an unsigned program all the same.

## Log
- 2026-12-24 created in later, at the owner's request
