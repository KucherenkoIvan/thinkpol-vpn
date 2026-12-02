---
id: TP-286
title: "labctl tests fail on macOS"
milestone: later
area: lab
stream: verification
repo: thinkpol-vpn
size: S
depends_on: []
refs: []
owner: agent-tp-286
branch: tp-286-labctl-macos
---

## Goal
`go test ./lab/labctl/` passes on a Mac, as it does on Linux, so `make test` there is green without excuses.

## Scope
- `TestGotestSkipAndTimes` and `TestGotestRunsNodelessPackagesOnTheHost` (lab/labctl/main_test.go) fail on a Mac at b7beec15. The test module sits in a temp dir under `/var/folders/…`, a path through the `/var` → `/private/var` symlink; the package's directory reaches `go test` as a relative path climbing out of the resolved one (`./../../../../../../../private/var/folders/…/T/TestGotestSkipAndTimes…/001/tagged`), which go then resolves to `/private/private/var/…`:
  ```
  stat /private/private/var/folders/…/T/TestGotestSkipAndTimes…/001/tagged: directory not found
  FAIL	./../../../../../../../private/var/folders/…/001/tagged [setup failed]
  --- FAIL: TestGotestSkipAndTimes (0.07s)
      main_test.go:199: with -skip: gotest: failed: example.net/skip/tagged
  stat /private/private/var/folders/…/T/TestGotestRunsNodelessPackagesOnTheHost…/002/host: directory not found
  --- FAIL: TestGotestRunsNodelessPackagesOnTheHost (0.01s)
      main_test.go:373: on the host: lab: go test on the host ended (exit status 1) without a result for example.net/hostrun/host
  ```
- Find whether the test (root not symlink-resolved, as lab's `writeModule` resolves it) or labctl (how it makes a package's directory relative to the root) is wrong, and fix that one; a symlinked checkout path is a case the real code may meet too.

## Out of scope
- Other darwin-only test failures.

## Acceptance
- [x] `go test ./lab/labctl/` passes on a Mac and on Linux.
- [x] Every new or changed test mutation-checked, mutations in the Log.

## Notes
- Found by TP-285's implementer (2026-11-22), reproduced on a Mac with `go test ./lab/labctl/` at b7beec15 (rewrite); Linux runs pass.

## Log
- 2026-11-22 created in backlog (from TP-285)
- 2026-12-02 backlog → in-progress — owner: agent-tp-286, branch: tp-286-labctl-macos
- 2026-12-02 cause: labctl, not the test. go list reports package dirs with symlinks resolved, and lab made them relative to the unresolved root (ListGoPackages, listTestFiles), so a root reached through a symlink got a dir climbing out and back in, which go test resolved to a directory that isn't there; a checkout under a symlink meets it too
- 2026-12-02 fix: lab/gotest.go packageDir resolves the root before filepath.Rel, used by ListGoPackages and listTestFiles
- 2026-12-02 test: TestGotestFromASymlinkedRoot (lab/labctl/main_test.go) runs gotest with -tagged and nodeless-on-host from a symlink shallower than the module it points to, built in the test; fails before the fix on Linux too (pre-fix lab/gotest.go: setup failed for ./../../002/deep/er/mod/host), passes after
- 2026-12-02 mutations (run with TMPDIR resolved, so only the test's own symlink is in play), each failed the new test: root not resolved in packageDir; neither resolved (the pre-fix code); listTestFiles back to plain filepath.Rel (tagged package failed); ListGoPackages back to plain filepath.Rel (host package without a result). Also resolving go list's dir as well as the root survived (go list already resolves it), so that part was dropped
- 2026-12-02 checks at 6b0f91a5: Mac, default TMPDIR: go test ./lab/labctl/ exit 0, go test ./... exit 0, make lint exit 0; Linux: go test ./lab/labctl/ exit 0
- 2026-12-02 note: lab/gotest_test.go writeModule still resolves its temp root, a workaround for this bug; harmless, left as is
- 2026-12-02 in-progress → review
- 2026-12-02 review → done — reviewed, merged into master
