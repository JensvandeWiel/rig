# Instructions for coding agents

Read these before changing anything:

- [DESIGN.md](DESIGN.md): the source of truth for what to build. Where it differs
  from another document, it wins.
- [STYLEGUIDE.md](STYLEGUIDE.md): the Uber Go Style Guide with this project's
  overrides.

## How to work

- Build the milestones in DESIGN.md section 16 in order. A milestone is done only
  when its check passes. Do not build anything from a later one.
- Ask the author before disabling a linter, loosening a setting or a rule, or
  adding a `//nolint` directive.
- Run `make check` before you say you are done. Run `make setup` once per clone.
- Never commit secrets or local paths.

## Rules the linters cannot check

- Enums start at one.
- Handle each error once: log it or return it, not both. Wrap it with context.
- Channels are unbuffered or have size one.
- Every goroutine has an owner that can stop it and wait for it. No
  fire-and-forget.
- Prefix unexported package-level variables and constants with `_`, except error
  values, which start with `err`.
- Every package with tests calls `goleak.VerifyTestMain`.
- Tests live in `_test` packages and run in parallel where they can.
- `internal/core` imports no other `internal` package.
- Only `internal/execx` starts subprocesses, with `exec.CommandContext` and
  arguments as a slice.
- `context.Context` on everything that does I/O.
- No cgo in the binary.
