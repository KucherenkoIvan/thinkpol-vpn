# thinkpol-vpn

A self-hosted virtual network for people behind a censor. Your devices and a few VPS nodes form one private network, traffic between them is disguised so no VPN fingerprint reaches the wire, and internet traffic can leave through a chain of hops. Managed like Tailscale, without depending on anyone's servers.

A research project, work in progress: a prototype and a lab for studying censorship and how to get past it. The rewrite from scratch is the code on `master`.

- [PRD.md](PRD.md): what it must do
- [DESIGN.md](DESIGN.md): how it works (the entry point and index; the design files it indexes hold the model, and each package's `doc.go` its mechanism)
- [RESIDUAL-RISKS.md](RESIDUAL-RISKS.md): what the design accepts falling short of
- [docs/design/api-overview.md](docs/design/api-overview.md): the CLI, the local API, configuration and on-disk state, until a dedicated CLI reference exists
- [docs/runbook-pre-controller.md](docs/runbook-pre-controller.md): running a space by hand, before the controller
- [Names and the short command](docs/runbook-pre-controller.md#names-and-the-short-command): `laptop.home.tpol.internal`, and `tpol` for `thinkpol`
- [tickets/](tickets/README.md): the board (`python3 tickets/board.py`)

## Development

Needs Go 1.21 or newer (`make` runs the toolchain `go.mod` pins, whatever the local Go is, and downloads it on first use), `make`, and the network for `make lint` (govulncheck reads the Go vulnerability database) and the first `make test` (it builds the pinned `tpol-admin`). [go-kernel](https://github.com/KucherenkoIvan/go-kernel) is public, so no `GOPRIVATE` or SSH setup is needed.

```sh
make tools                     # pinned dev tools into bin/tools (lint does it on first use)
make lint test                 # before every commit
go run ./cmd/thinkpol version
```

Linux networking code is tested only inside the lab's containers, never on the host.

## License

[MIT](LICENSE)
