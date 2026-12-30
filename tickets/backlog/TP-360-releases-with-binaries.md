---
id: TP-360
title: "A version comes as files you can download and install"
milestone: M5
area: repo
stream: verification
repo: thinkpol-vpn
size: M
depends_on: [TP-461]
refs: [D1, D8, A9]
owner: ""
branch: ""
---

## Goal
Installing thinkpol takes a download and no build tools. Today a version is a git tag: whoever wants the program builds it.

## Decisions
- **Each repository's release page has the files of its version**, with a checksum file, and one command, `make release`, builds them all.

| From | For | File |
|---|---|---|
| thinkpol-tray | Windows 11, x64 | one setup file with the app and the service |
| thinkpol-tray | macOS 14 or later, Apple Silicon | the app, which installs the service |
| thinkpol-tray | Ubuntu 24.04 or later, x64 | a `.deb` with the app and the service |
| thinkpol-vpn | servers: Linux on x64 and on ARM | the program |
| thinkpol-admin | macOS, Windows, Linux | the program |
| thinkpol-android | Android 13 or later, arm64 | the APK |

- **The front pages lead to them.** Each says what the system asks at an unsigned file, and how to compare the checksum.
- **The licences of what is inside come along:** each dependency's own text, Wintun's included.
- **Nothing is signed by a paid certificate** for now.
- The versions of the repositories that belong together are named in each release.

## Won't handle
- Intel Macs and Windows on ARM: they build, nobody has run them. Add a file when somebody needs one.
- Homebrew, app stores, Linux package repositories, `.pkg` and `.msi`.
- Updates that a machine fetches by itself. A newer file installs over the older one.

## Done when
On a clean Mac, Windows PC, Ubuntu PC, server and phone the file from the release page installs that version, by the steps on the page and nothing else.

## Notes
- Two dependencies ask for more than a copyright line: `juju/ratelimit` (LGPL-3.0; read its exception for static linking) and `xtls/reality` (MPL-2.0). Wintun's licence allows shipping the DLL beside a program that uses only its public API.
- macOS and Windows check a file mainly when a browser downloaded it. Smart App Control on Windows 11 can block an unsigned program all the same.
- A version in Go's module mirror can't be taken back: tag only what has passed everything.

## Log
- 2026-12-24 created in later
- 2026-12-30 later → backlog, part of the first public version; the files are listed anew, since there are apps with installers now
