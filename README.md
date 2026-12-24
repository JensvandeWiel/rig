# rig

`rig` is a Go CLI that gives a Laravel project, and every git worktree of it, its
own reproducible local environment: locked toolchain, database, cache, processes
and HTTPS address. Many run at once, so several coding agents can work in
parallel on one machine. It uses Nix and no containers. It is a
[Rotaros](https://github.com/JensvandeWiel/rig) product.

**Status: design stage.** There is nothing to install yet. See
[DESIGN.md](DESIGN.md).

## Development

You need git and Nix with flakes enabled.

```sh
make setup   # switch on the git hooks, once per clone
make check   # format check, lint, nilaway and tests
nix develop  # a shell with the toolchain and linters
```

## Inspiration

| Project | What it inspired |
| --- | --- |
| [Laravel Sail](https://github.com/laravel/sail) | One command for a full Laravel environment |
| [Laravel Valet](https://github.com/laravel/valet) and [Laravel Herd](https://herd.laravel.com) | Running natively, with local HTTPS and no containers |
| [Lerd](https://github.com/lerd-env/lerd) | A local Laravel environment for Linux and macOS |
| [devenv](https://github.com/cachix/devenv) and [Nix flakes](https://nix.dev/concepts/flakes.html) | Reproducible toolchains and services |
| [mozex/laravel-worktree](https://github.com/mozex/laravel-worktree) | An environment per git worktree |

[Laravel Boost](https://github.com/laravel/boost) is a companion MCP server that
`rig init` will register when it is installed.

## Licence

GPL-3.0-or-later, see [LICENSE](LICENSE). `.golangci.yml` is derived from
[maratori/golangci-lint-config](https://github.com/maratori/golangci-lint-config)
(MIT, [.golangci.LICENSE](.golangci.LICENSE)). `STYLEGUIDE.md` is the
[Uber Go Style Guide](https://github.com/uber-go/guide) (Apache 2.0,
[STYLEGUIDE.LICENSE](STYLEGUIDE.LICENSE)).
