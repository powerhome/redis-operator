# CIR-017: Generate mocks with mockery v3

## Intent

Move mock generation from mockery v2 to v3. Keep every mock the tests use at
the same path, with the same name and the same behavior.

[CIR-015](CIR-015-generate-mocks-against-the-pinned-toolchain.md) chose
v2.53.8 and left the move to v3 for a later change. This is that change. v2 is
on its way out and warns about it on every run. Its copy of `golang.org/x/tools`
has to keep pace with the toolchain (CIR-015 says why), so a later toolchain can
outgrow the last v2 release. v3 is the line that will follow the toolchain.

## Behavior

- GIVEN a checkout on this change
- WHEN `make generate-mocks` runs
- THEN it writes the same seven mocks, at the same paths under `mocks/`, with
  the same type names and `package mocks`

- GIVEN the tests that import the mocks
- WHEN they compile and run against the v3 mocks
- THEN they pass with no change to any test file

- GIVEN a mock method with a variadic parameter, such as
  `CheckSentinelMonitor(sentinel, sentinelPort string, monitor ...string)`
- WHEN a test sets an expectation with one argument for each value
- THEN the mock matches it, as the v2 mock did

- GIVEN a Renovate update to a new mockery major release
- WHEN the development image builds
- THEN the image installs from the module path of that major release, with no
  change to the Dockerfile

- GIVEN `make generate` runs twice on the same tree
- WHEN `Generated code drift` compares the result with the commit
- THEN there is no difference

- GIVEN the Renovate group that moves mockery with the Go toolchain
- WHEN this change merges
- THEN the group is the same as before

## Constraints

- **v3 removes the command-line flags.** The seven
  `//go:generate mockery --output ... --dir ... --name ...` lines in
  `mocks/doc.go` stop the generator with `unknown flag: --output`. v3 reads a
  `.mockery.yml` that lists packages and interfaces.
- **`mockery migrate` has nothing to convert.** It reads a v2 configuration
  file, and this repository had none. This change writes the configuration by hand.
- **Go module paths carry the major version.** v2 installs from
  `github.com/vektra/mockery/v2`, and v3 from `github.com/vektra/mockery/v3`.
  The Makefile pin holds only the version number, and Renovate changes only the
  pin.
- **`go generate` runs in `mocks/`.** Paths in the configuration are relative
  to that directory.
- **105 test imports and their struct literals name the mocks.** For example,
  `mRedisService.Client{}` and `mRFService.RedisFailoverCheck{}`.

## Decisions

- **Take v3 now, not pin v2 with `allowedVersions: "<3"`.** The pin would close
  Renovate's pull request but leave the question open. A later toolchain could
  then force the move in a pull request with another purpose.
  `Generated code drift` ([CIR-016](CIR-016-generate-kubernetes-code-against-the-pinned-toolchain.md))
  regenerates the mocks on every pull request. It checks the v3 output, a guard
  CIR-015 did not have.
- **The Dockerfile gets the major version from the pin.**
  `go install github.com/vektra/mockery/v${MOCKERY_VERSION%%.*}@v${MOCKERY_VERSION}`
  removes everything from the first dot, so `3.9.2` gives `/v3`. A fixed `/v3`
  in the Dockerfile breaks the image build again at v4, and Renovate cannot make
  that edit. The expression works for v2 and later. A v0 or v1 module path has
  no suffix, and mockery is past both.
- **`.mockery.yml` sits in `mocks/`, beside the directive that reads it.**
  The directive names it: `//go:generate mockery --config .mockery.yml`. A
  file at the repository root needs `--config ../.mockery.yml` and paths that
  start with `mocks/`, and puts the mock configuration far from the mocks.
  Since v3.9.2, `--config` takes precedence over a `MOCKERY_CONFIG` value in
  the environment of the person who runs it.
- **Keep the v2 layout, not the v3 defaults.** The configuration sets
  `structname: "{{.InterfaceName}}"`, `filename: "{{.InterfaceName}}.go"`,
  `pkgname: mocks`, and one `dir` for each package. The v3 defaults name and
  place the mocks differently, which changes the 105 imports and the struct
  literals. The layout kept the diff to the mocks, `mocks/doc.go`, and the new
  configuration.
- **`unroll-variadic: true`, under `template-data`.** v3 passes the variadic
  values to testify as one slice. The tests expect one argument for each value,
  and `TestAStaleSentinelIsReplacedWhenTheRestCanAgreeAFailover` panics without
  this setting. Rewriting the expectations to pass a slice changes test files
  for a tooling change. v3 refuses the key at the top level of the
  configuration.
- **Keep the typed `EXPECT()` helpers.** The v3 testify template writes them,
  and they are most of the growth in the regenerated files: about 8,100 lines
  added and 1,500 removed. No test uses them.

## Date

2026-11-30

Supersedes: CIR-015, in part (the choice of v2 and the command-line flags)
