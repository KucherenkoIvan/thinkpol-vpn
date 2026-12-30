# Contributing

This is a personal project, kept up in spare time. Small fixes are welcome as they are. Before a big change, open an issue and say what you plan: it may not fit, and an answer may take a while.

## Build and test

You need Git, `make` and [Go](https://go.dev/dl/) 1.21 or later. `make` downloads the Go version that `go.mod` names, and the linters.

```sh
make build    # bin/thinkpol
make test     # unit tests, without root
make lint     # format, linters for every system, known vulnerabilities; needs the network
make help     # everything else; build-windows also needs Python 3
```

Code that changes routes, firewalls or network interfaces is tested only inside the [lab](lab/README.md), which needs Docker. Never try it on your own computer's network. `make lab-gotest PKG=./lab RUN='^TestM0$'` runs one lab test, `make lab-test` all of them, in minutes.

There is no CI. Run the tests and the linter yourself before you open a pull request.

## What a change needs

- A test that fails without it.
- The docs that it makes wrong, corrected in the same change.
- As little code as does the job. No setting or interface that nothing uses yet.
- No cryptography of our own, and nothing that lets traffic out around the tunnel, not even for a moment.

## Commits

[Conventional commits](https://www.conventionalcommits.org) in English: `fix: keep the kill switch on while a map changes`. Name a branch after what it does. One change for each pull request.

Nothing private goes into code, tests, docs or commit messages: no keys, no join links, no names or addresses of real people, servers and networks. Use `192.0.2.1`, `2001:db8::1` and `example.net`.

[AGENTS.md](AGENTS.md) has the rules and conventions in short, for people and for coding agents.

What you send is under the repository's [licence](LICENSE).
