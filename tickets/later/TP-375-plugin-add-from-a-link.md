---
id: TP-375
title: "`tpol plugin add` installs a plugin from its GitHub page"
milestone: later
area: agent
stream: transports
repo: thinkpol-vpn
size: S
depends_on: [TP-360, TP-370]
refs: [D8, docs/design/transports.md#plugins-after-the-mvp]
owner: ""
branch: ""
---

## Goal
Installing somebody's transport takes one command: `tpol plugin add github.com/someone/pigeon`. Today it takes a file, which the operator finds, picks for the machine and downloads first.

## Decisions
- It comes together with our own releases (owner, 2026-12-27) and uses their download and checksum code (TP-360).
- A link is a GitHub repository, with a version (`@v1.2.0`) or its latest release. The file for the machine is found by its name, `<anything>-linux-amd64` or `-arm64`, and checked against the release's checksum file.
- Before anything runs it shows the version, the file and its checksum, and asks. What is installed is the installer's own risk (owner, 2026-12-26): thinkpol keeps no list of good plugins.
- From there it is the same `plugin add` as with a file. A newer version goes in by running it again; nothing updates by itself.
- The guide for plugin authors says how to name the files.

## Won't handle
- Other sites, archives, private repositories: download the file and add it.
- A plugin's signature.

## Done when
A plugin whose repository follows the guide goes in with one command on an x64 and an ARM machine. A file that doesn't match its checksum, and a release without one for the machine, change nothing and say why.

## Log
- 2026-12-27 created in later, at the owner's request
