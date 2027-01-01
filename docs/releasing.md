# Making a release

A release is one version number for four repositories: thinkpol-vpn, thinkpol-admin, thinkpol-tray and thinkpol-android. go-kernel has numbers of its own. `make release` in each makes its files and `SHA256SUMS` in `dist/`.

It refuses a checkout with changes, one that isn't at a version tag, and a thinkpol-vpn that isn't at the same one. It fails if a file doesn't say its version, has no licences in it, or has the builder's home folder, user name or checkout path in it.

You need a Mac with what the four repositories' builds need, Python 3.12 or later, the checkouts beside each other, and the key that the Android app was signed with before. Without that key no phone can update.

## Try it first

A version in Go's module mirror can't be taken back, so tag nothing that hasn't passed.

1. Merge everything, and run each repository's lint and tests, and `make lab-test` here.
2. Point thinkpol-admin at the thinkpol-vpn checkout, for the try only: `go mod edit -replace github.com/KucherenkoIvan/thinkpol-vpn=../thinkpol-vpn`.
3. `make release VERSION=v0.4.9-try` in each, for v0.5.0: a number below the release's, since the Mac app takes v0.5.0-try and v0.5.0 for the same version and wouldn't offer the update. Such a version needs no tag and looks like no release. A second try is `v0.4.10-try`, a third `v0.4.11-try`: the Mac app doesn't take the same number for an update either.
4. Install the files on a clean Mac, Windows PC, Ubuntu PC, server and phone, by the steps of the front pages, and over the version before. Join a space with each. Download them there with a browser: the systems check such files more closely.
5. Take the `replace` out again.

## Release it

In this order, since each builds on the one before:

1. **thinkpol-vpn:** `git tag v0.5.0`, `make release`, and once that passed `git push origin v0.5.0`.
2. **thinkpol-admin:** `go get github.com/KucherenkoIvan/thinkpol-vpn@v0.5.0 && go mod tidy`, lint, test, commit. Then tag, `make release` and push.
3. **thinkpol-tray and thinkpol-android:** tag, `make release` and push, with thinkpol-vpn still at its tag. thinkpol-android prints the certificate that the app is signed with: compare it with the last release's.
4. In each: `gh release create v0.5.0 --draft --title v0.5.0 --notes-file <file> dist/*`. The text names the versions that belong together, which is this one for all four.
5. Publish the four drafts together: `gh release edit v0.5.0 --draft=false`.
6. Download each file from its release page and compare it: `shasum -a 256 -c SHA256SUMS`.

Something is wrong after a tag is pushed: leave the tag as it is and release the next number.

A fix for a released version is the next number too, v0.5.1 after v0.5.0. It is made from `master` by the same steps, in all four repositories.
