# rig

`rig` is a Go CLI that gives a Laravel project, and every git worktree of it, its
own reproducible local environment: locked toolchain, database, cache, processes
and HTTPS address. Many run at once, so several coding agents can work in
parallel on one machine. It uses Nix and no containers. It is a
[Rotaros](https://github.com/JensvandeWiel/rig) product.

**Status: early development.** `rig` can lock a toolchain, start a project's
services and processes, and keep its tests away from development data. Worktrees,
HTTPS, MySQL and Mailpit are not there yet. See [DESIGN.md](DESIGN.md).

## Usage

In an existing Laravel project that is a git repository:

```sh
rig init            # write rig.toml and rig.lock
rig approve         # read them, then allow them on this machine
rig up              # install, start services and processes, migrate
rig down            # stop them
rig exec -- php -v  # or: rig shell
rig direnv          # load the toolchain when you enter the folder
rig status          # this checkout's ports and processes; --all for every one
rig logs -f         # follow the logs of its processes
rig php xdebug on   # or off, for this checkout only
rig wt add feature/billing   # a worktree with its own database, set up
rig wt ls           # the worktrees and their ports
rig wt cd billing   # needs: eval "$(rig hook zsh)"
rig wt rm billing   # remove it and its data, after a backup
rig wt prune        # clean up after worktrees removed some other way
rig db snapshot     # keep the database; new worktrees start from this copy
rig db restore      # the last backup back, or a snapshot or backup by name
rig db reset        # back up, empty, migrate and seed
rig db shell        # psql or sqlite3 on the development database
```

`rig up` also installs dependencies from the lock files, creates `.env` and
`APP_KEY` when they are missing, and seeds an empty database. Composer, the
package manager and `artisan` get a clean environment from it, with only
`SSH_AUTH_SOCK` and `COMPOSER_AUTH` of your shell: put other tokens in their own
configuration files, or install with `rig exec`. It can be
run again at any time: it restarts everything with the current configuration and
repeats only the steps whose input changed.

`rig wt add` puts the worktree next to the main checkout, with the files of
`worktree.copy` from there. It has its own databases, Valkey and ports, and runs
beside the others.

Worktrees share the database server of the main checkout. A worktree whose
database version, extensions or settings differ from the main checkout's
`rig.toml` gets a server of its own, and keeps it until it is removed. `rig up`
moves its data there after backing it up; with another major version the database
starts empty and is seeded. Such a worktree can restore the project's snapshots,
but a snapshot made there stays there.

`rig wt rm` backs up the development database, drops the worktree's databases and
removes its folder; the branch stays. It refuses a worktree with changes that are
in no commit, unless you give `--force`. `rig wt prune` does the same for the
data of worktrees whose folder is already gone. The five newest backups of each
worktree are kept in `backups/` in the state directory of `rig`
(`~/.local/state/rig`).

`rig db snapshot [name]` keeps a copy of the development database, named
`default` without a name; `--force` replaces one. A new worktree starts from
`default` when there is one, and is not seeded then. `reset` and `restore` back
the database up first and refuse while another program is connected to it;
`restore <name>` also finds the backups of a removed
worktree by its name. These stop the application's processes while they work.

With `php.server = "frankenphp"`, Laravel Octane serves the application with
FrankenPHP; `rig init` picks it when the project requires `laravel/octane` and
`.env` has `OCTANE_SERVER=frankenphp`. The command line, Composer and the tests
then use the same thread-safe PHP as the server. Nix usually has to compile it,
which takes some minutes the first time. FrankenPHP listens on loopback only:
`rig` gives it a copy of Octane's Caddyfile that says so, so keep
`--caddyfile="${RIG_CADDYFILE}"` in the command.

A project that requires `laravel/reverb` also gets a `reverb` process, on a port
of each checkout's own, and `REVERB_HOST`, `REVERB_PORT`, `REVERB_SCHEME` and
their `REVERB_SERVER_*` and `VITE_REVERB_*` companions. The app ID, key and
secret stay yours, in `.env`.

Xdebug is in every toolchain and off. `rig php xdebug on` writes it to
`rig.local.toml`, which git ignores, and restarts the processes of the checkout.
It then connects on port 9003 for every request and command, also in shells that
were open already; let your IDE listen there. So far `[php] xdebug` is the only
setting `rig.local.toml` takes.

`rig approve`, `rig direnv` and `rig up` start a background daemon when none
runs. It runs the processes and is the only one that writes `rig`'s registry. Its own messages are in
`~/.local/state/rig/daemon.log`, and `status` and `logs` work without it.

In a `rig` shell, PHP loads a small guard before every program. It gives the
program its own checkout's variables, even when the shell still has another
checkout's, and gives test runs (PHPUnit, Pest, `artisan test`,
`--env=testing`) the test database and a role that can reach nothing else. Test
runs are refused while a checkout has no database of its own, and so is
`artisan dusk`.

With your own flake (`use flake` in `.envrc`), `rig` adds its variables and the
guard, not the toolchain. Build PHP there with this repository's
`lib.mkToolchain` from your `rig.lock`: the guard's ini directories are those of
the locked PHP.

The guard does not cover a PHP that does not load it (your IDE's own),
`php -r`, `php -n`, `php -d auto_prepend_file=...`, Codeception, Behat, a copy of
a test runner under another name, or `env.mode = "off"`.

There are no releases yet. Build it with
`nix develop --command go build -o bin/rig ./cmd/rig`.

## Development

You need git and Nix with flakes enabled.

```sh
make setup   # switch on the git hooks, once per clone
make check   # format check, lint, nilaway and tests
nix develop  # a shell with the toolchain and linters
RIG_NIXOS_VM=1 e2e/nixos/run.sh  # the platform tests in a NixOS VM (x86_64 Linux, KVM); off in CI for now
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
