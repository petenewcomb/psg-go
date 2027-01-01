# Changelog

This project adheres to [Semantic Versioning]. This file documents its notable
changes and generally follows the [Keep a Changelog] format. Before v1.0.0 any
release can break code; such changes are marked **Breaking**.

## [Unreleased]

### Changed

- The notes of the README's comparison table have numbers on pkg.go.dev too

## [0.1.1] - 2026-12-31

Documentation only.

### Changed

- The first examples in the README and the reference are simpler
- The notes of the README's comparison table show on pkg.go.dev, and describe
  streampool as it is now

## [0.1.0] - 2026-12-31

The first release under the name `streampool`. The earlier module
`github.com/petenewcomb/psg-go` (package `psg`) had one release, v0.0.1. This is
a new design with another API, so code for `psg` has to be rewritten.

### Added

- `Run`, which runs a function in a scope and returns when all work in it is
  done, and `Wave`, a batch of work in a scope that can be awaited on its own
- `Launcher`, for tasks that run at the same time and can submit more work
- `Skimmer`, for results that are handled one at a time
- `Funnel`, for accumulators that combine values: one for each wave with
  `NewFunnel`, or as many as are in use at once with `NewMultiFunnel`
- `Resequencer` and `RangeResequencer`, which put values back in order, with
  `MaxDelay` and `MaxPending` to go on past a gap
- Limits on tasks: `NewSemaphore` and `NewWeightedSemaphore`, several for each
  op, and shared between ops
- Backpressure from each stage to the ones before it, and `Regulator` to choose
  which ops share it
- Flows, which carry values, tags and follow-ups along with work: `WithFlow`,
  `FlowKey`, `FlowTag`, `PinFlow` and `HoldFlow`
- `HandlerError`, which says which op an error came from

### Known limitations

- The modules `otpsg`, `streamgrpc` and `streamhttp` in this repository are not
  released
- On processors other than amd64, some queues use a lock in place of a 128-bit
  atomic instruction

[unreleased]: https://github.com/petenewcomb/streampool/compare/v0.1.1...HEAD
[0.1.1]: https://github.com/petenewcomb/streampool/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/petenewcomb/streampool/releases/tag/v0.1.0
[Keep a Changelog]: https://keepachangelog.com/en/1.1.0/
[Semantic Versioning]: https://semver.org/spec/v2.0.0.html
