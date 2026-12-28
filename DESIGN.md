# rig: design

`rig` (rotaros/rig) is an open-source Rotaros product in its own repository. This file is the source of truth for implementation. "Must" is a requirement.
"Verify" marks an assumption to prove with a spike before building on it.

## 1. What and why

A Go CLI that gives a Laravel project, and every git worktree of it, its own reproducible local environment:
locked toolchain, database, cache, processes and HTTPS address. Many run at once, so several coding agents can
work in parallel on one machine. It replaces Laravel Sail for the author, with no Docker.

### In scope (v1)

- Adopt an existing Laravel project with `rig init`.
- PHP, Composer and Node or Bun from Nix, pinned by `rig.lock`.
- Laravel served by `artisan serve` or by Octane with FrankenPHP.
- PostgreSQL, MySQL, Valkey and Mailpit as native processes.
- Prerequisites: git and Nix with flakes enabled. `doctor` checks both.
- Git worktrees, each with its own database, Valkey, ports, env and HTTPS address.
- Env injection (optional), `rig shell`, direnv, and use from a user's own flake.
- MCP server for worktrees, commands, logs and database access.
- Linux (including NixOS), macOS on Apple silicon, and Windows through WSL2.

### Out of scope

| Item | Status |
| --- | --- |
| Creating new projects | Never. The official Laravel installer does that. |
| GUI | Not planned |
| Docker or other containers | Not planned |
| Sail migration or import | Not now |
| Native Windows services | Not planned |
| `rig.exe` wrapper that forwards to WSL2 | Later |
| Shared secrets from Infisical (then Vault) | Later, see section 12 |
| Phoenix adapter | Later, but the core must not assume Laravel or PHP (section 4) |
| Production deployment | Never |

## 2. Invariants

Each must have an automated test.

1. **Reproducible:** the same `rig.toml` and `rig.lock` give the same tool versions on every supported machine.
   One exception: a shared database server runs the main checkout's patch release (section 8).
2. **Stable:** a worktree keeps its ports, database names, hostnames and env until it is removed.
3. **Idempotent:** every command is safe to repeat. An interrupted command resumes when run again.
4. **Isolated:** `rig`'s normal workflows in one worktree never change another's data, including `migrate:fresh`
   and `cache:clear`. This prevents accidents; it is not a security boundary.
5. **Tests never touch development data** in `process` and `file` mode, for the runners listed in section 9.
6. **No surprise writes:** `rig` changes project files or system settings only as listed in section 11.
7. **No unapproved configuration:** nothing defined by `rig.toml` or `rig.lock` is executed or exported before a
   human approved it. Composer and package manager scripts are repository code and are not covered.

## 3. Architecture

One binary with three roles: CLI, daemon (`rig daemon`) and MCP server (`rig mcp`, stdio).

```mermaid
flowchart TB
    cli[CLI] -->|HTTP over unix socket| daemon
    mcp[MCP server] -->|HTTP over unix socket| daemon
    direnv[direnv] --> export["rig env --export"]
    export -->|read only| registry[(registry.db SQLite)]
    daemon --> registry
    daemon --> worktree[worktree engine]
    daemon --> sup[process supervisor]
    daemon --> fw[framework and runtime adapters]
    daemon --> svc[service drivers]
    daemon --> prov[Nix provider]
    sup --> app[web, vite, queue]
    sup --> db[PostgreSQL, MySQL, Valkey, Mailpit]
    sup --> caddy[Caddy proxy]
```

- The daemon is the only writer of the registry (`approve` and `trust` go through it) and the only parent of
  long-running processes. CLI and daemon both write project files, only as listed in section 11. The daemon starts
  with a clean environment. For installs and project commands the client passes `SSH_AUTH_SOCK` and
  `COMPOSER_AUTH` with the request; they are never stored or logged.
- It is started on demand. Client and daemon compare a protocol version. A newer client upgrades the daemon after
  telling the user what will restart. An older client fails and asks to be upgraded. Never downgrade.
- `rig env`, `rig shell`, `rig exec` and `rig run` do not need the daemon. They read the registry and the cached
  Nix environment, so they stay fast. If the cache is missing they build it. If services are down they warn.
- Windows: everything above runs inside WSL2.

### Directories (same on Linux and macOS, XDG variables respected)

| Path | Content |
| --- | --- |
| `~/.config/rig/config.toml` | User settings: allowed project roots, extra Nix caches |
| `~/.local/state/rig/` | `registry.db`, `rig.sock`, service data, logs, snapshots, CA, generated flakes |
| `~/.cache/rig/` | Cached Nix environments |

All are mode 0700. Secret-bearing files are 0600. A unix socket path is limited to 107 bytes on Linux and 103 on
macOS, so keep the state directory's socket names short.

## 4. Go structure

```text
cmd/rig/main.go        wiring only, the only place that exits
cmd                    cobra commands (package cmd), the only place with cobra globals
internal/mcpserver     MCP tools
internal/api           client and server for the unix socket
internal/core          use cases, domain types, ports (interfaces)
internal/config        rig.toml and rig.lock
internal/registry      SQLite
internal/git           worktree operations through the git binary
internal/provider/nix  the only Provider in v1
internal/service       postgres, mysql, valkey, mailpit
internal/framework     laravel (phoenix later)
internal/lang          runtimes: php, js with node and bun (elixir later)
internal/supervisor    processes and logs
internal/proxy         Caddy configuration
internal/trust         local CA and trust stores, one file per OS
internal/envbuild      env resolution
internal/execx         the only package that starts subprocesses
```

```mermaid
flowchart LR
    cmd --> api
    mcpserver --> api
    api --> core
    adapters["registry, git, provider, service, framework, lang, supervisor, proxy, trust, config, envbuild, execx"] --> core
    main[cmd/rig] --> cmd
    main --> mcpserver
    main --> adapters
```

`core` imports no other `internal` package. Adapters implement its interfaces. `cmd/rig` connects them.
The read-only commands call `core` directly with a read-only registry, without `api`.

The interfaces below are a sketch, not complete. Add methods for test isolation, `doctor` checks, `init` edits,
restart triggers and the rest of the service lifecycle (stop, ready, backup, query, shell) as needed, never a
check on a name.

```go
type Runtime interface {
    Name() string
    Toolchain(cfg Config) ToolchainSpec
    Schema() ConfigSchema
    Env(inst Instance) []EnvVar
    Files(cfg Config, inst Instance) []GeneratedFile
    Commands() []Command
}

type Framework interface {
    Name() string
    Detect(ctx context.Context, dir string) (bool, error)
    Runtimes() []string
    Env(inst Instance, svcs []Binding) []EnvVar
    Processes(cfg Config) []ProcessSpec
    Routes(cfg Config) []Route
    Bootstrap(inst Instance) []Step
    Migrate(inst Instance) []Step
    LogSources(inst Instance) []LogSource
    Commands() []Command
}

type ServiceDriver interface {
    Kind() ServiceKind
    Start(ctx context.Context, s ServiceInstance) (ProcessSpec, error)
    Provision(ctx context.Context, s ServiceInstance, inst Instance) (Binding, error)
    Snapshot(ctx context.Context, b Binding, name string) error
    Clone(ctx context.Context, snapshot string, b Binding) error
    Drop(ctx context.Context, b Binding) error
}

type Provider interface {
    Name() string
    Lock(ctx context.Context, spec ToolchainSpec) (ProviderLock, error)
    Environment(ctx context.Context, lock ProviderLock) (Environment, error)
}
```

**Runtime and framework.** A runtime is a language toolchain (PHP, JavaScript, later Elixir). A framework (Laravel,
later Phoenix) names the runtimes it needs. A later Symfony adapter reuses the PHP runtime unchanged.

| Owned by | Examples |
| --- | --- |
| `core` | Instances, names, ports, services, proxy, supervisor, approval, logs, the generic commands |
| PHP runtime | Extensions, `php.ini`, Xdebug, the PHP guard, PHP protected keys, CA settings in the ini |
| Laravel framework | Composer setup, `APP_URL`/`DB_*`/`REDIS_*`/`MAIL_*`, Vite and queue processes, migrations, test detection, `APP_KEY` |

- `ConfigSchema` declares an adapter's config sections, protected keys, protected `env.vars` names and
  `rig.local.toml` allowlist. A section for a runtime the project does not use is an error.
- A `Command` is neutral data plus a handler, so CLI and MCP render the same one. Runtime commands live under the
  runtime's name (`rig php xdebug on`). They are registered only when the project uses that runtime. Elsewhere
  the CLI says, for example, "not a PHP project". Framework commands follow the same rule.
- `core` contains no `if` on a runtime or framework name. A feature that seems to need one means an interface is
  missing a method.
- v1 implements only the PHP and JavaScript runtimes and the Laravel framework. No plugin loading.

**Roles with alternatives.** Some tools do the same job. A framework asks for the role (`js`), and the project
picks the implementation. Adapters and `core` must not call `node` or `npm` by name outside `internal/lang`.

| Role | v1 | Possible later |
| --- | --- | --- |
| JavaScript runtime | Node, Bun | Deno |
| JavaScript package manager | npm, pnpm, yarn, Bun | |
| PHP web server | `artisan serve`, Octane with FrankenPHP | Octane with Swoole or RoadRunner |

Do not build the "later" column, and do not add this pattern to other roles until a second implementation is
wanted.

Wherever later sections name Composer, `artisan`, Vite or Laravel's variables, that behaviour belongs to the
Laravel or PHP adapter, not to `core`.

**Providers.** v1 ships only Nix, but other providers must be addable without changing `core`:

- `ToolchainSpec` is neutral: tools, versions, PHP extensions, database extensions. No Nix attribute names.
- `Environment` returns environment variables and the path of each binary by name. Service drivers, the
  supervisor and `envbuild` use only that, never a store path or a `nix` command.
- Everything Nix-specific (flake generation, GC roots, `narHash`, binary caches) stays in `internal/provider/nix`.
- A provider either locks every artifact by hash or says that it cannot. Do not build a selection setting, a
  plugin system or a second provider now.

Libraries: `cobra`, `github.com/modelcontextprotocol/go-sdk`, `modernc.org/sqlite`, `pgx`,
`go-sql-driver/mysql`, a TOML library. No cgo. Git and Nix are called as binaries.

## 5. Configuration

`rig.toml` is committed. `rig init` writes it from what it detects (`composer.json`, `package.json`, `.env`).

```toml
schema = 1
name = "shop"
framework = "laravel"

[toolchain]
php = "8.4"
node = "24"

[services.postgres]
version = "18"
extensions = ["pg_trgm", "vector"]
[services.postgres.settings]
log_min_duration_statement = 200
[services.valkey]
version = "9"
[services.valkey.settings]
maxmemory = "256mb"
maxmemory-policy = "allkeys-lru"
[services.mailpit]

[js]
runtime = "node"            # node | bun
package_manager = "npm"     # npm | pnpm | yarn | bun

[php]
server = "artisan"          # artisan | frankenphp (Octane)
extensions = ["intl", "pdo_pgsql", "redis"]
[php.ini]
memory_limit = "512M"
upload_max_filesize = "50M"

[env]
mode = "process"            # process | file | off
[env.vars]
FEATURE_X = "true"

[test]
database = "service"        # service | sqlite-memory

[worktree]
dir = "../{project}-{slug}"
copy = [".env"]

[processes]
web   = "php artisan serve --no-reload --host=127.0.0.1 --port=${PORT_WEB}"
vite  = "npm run dev -- --host 127.0.0.1 --port ${PORT_VITE} --strictPort"
queue = "php artisan queue:listen"  # picks up code changes

[commands]
test  = "php artisan test"
fresh = "php artisan migrate:fresh --seed"

[mcp]
allow_exec = false
```

Choose at most one of `postgres` and `mysql` in v1. Unknown keys are an error.

- With neither, `rig` sets `DB_CONNECTION=sqlite` and `DB_DATABASE` to the instance's own
  `database/database.sqlite`, and tests use `:memory:`. Snapshots and backups copy that file.
- `[php] extensions` adds to the nixpkgs defaults. `rig` also adds the driver for the chosen database.
- `name` must match `[a-z][a-z0-9-]*`. Extension names and versions are validated against a strict pattern before
  any flake is generated, so configuration can never inject Nix code.

- `env.vars` may not set `PATH`, `LD_*`, `DYLD_*`, `NODE_OPTIONS`, `PHP_INI_SCAN_DIR` or `PHPRC`.
- `worktree.copy` paths must stay inside the project. `worktree.dir` must resolve next to the main checkout or
  under an allowed root.
- A service or toolchain `version` states the series the locked nixpkgs must provide. nixpkgs often carries only
  one (likely for Valkey). Another value is an error.
- `init` sets `test.database` from `phpunit.xml`.

`rig.lock` (JSON, committed) records: lock format version, minimum `rig` version, a SHA-256 of the
build-affecting settings (`toolchain`, runtime and service extensions, service versions), and one section per provider under
`providers`. The `nix` section holds every input with commit and `narHash`, and per system (`x86_64-linux`,
`aarch64-linux`, `aarch64-darwin`) the resolved version and store path of each package. Only `rig lock` and
`rig update` write it (`init` runs the first `lock`). Any other command fails if it is stale.

Evaluating a locked input can run code, so `lock` evaluates the inputs of an existing `rig.lock` only when a lock
with those inputs was approved on this machine. Otherwise it leaves a lock that matches `rig.toml` as it is, and
refuses a stale one; `update` pins the latest. Import-from-derivation is off for every evaluation.

### PHP and service configuration

`rig` generates `php.ini`, `postgresql.conf`, `my.cnf` and `valkey.conf` in its state directory. Users never edit
them. `[php.ini]` and `[services.<name>.settings]` hold plain key and value pairs.

- **PHP extensions** are built into the locked PHP. An unknown name fails at `lock`.
- **PostgreSQL extensions** are installed with the server (for Nix, `postgresql.withPackages`). `rig` runs
  `CREATE EXTENSION` as superuser in `template1`, so every new database has them, including Laravel's parallel
  test databases, and also in existing databases when the list grows. Removing one never drops it. Extensions that
  need `shared_preload_libraries` are set up by `rig`, not by the user.
- **Server scope:** database settings and extensions apply to a whole server, and the main checkout decides those
  of the server the project shares (section 8). A worktree that differs gets a server of its own.
  Changing the main checkout's settings restarts its server after saying so.
- **Protected keys** are an error: ports, listen addresses, sockets, data and log paths, authentication, TLS and CA
  paths, the PHP guard, `open_basedir`, and anything that loads code or runs a command (`extension`,
  `zend_extension`, `auto_prepend_file`, `shared_preload_libraries`, `archive_command`, Valkey `loadmodule`).
  Check the full list per service during implementation.
- **`rig.local.toml`** (gitignored, per instance) holds personal preferences. It is outside the lock and approval,
  so it accepts only an allowlist: `[php.ini]` limits and error reporting, database query logging, Valkey memory
  settings, and `[php] xdebug = true`. Anything else is an error.
- **Xdebug** is off by default. `lock` always resolves it, so `rig php xdebug on|off` changes no lock: it writes
  `rig.local.toml` and restarts the instance's PHP processes.

### JavaScript: Node or Bun

- `[toolchain]` pins each JavaScript tool in use (`node`, `bun`, and `pnpm` or `yarn`). Using Bun only as package
  manager needs both `bun` and `node`. Using it as runtime needs only `bun`.
- `init` picks the package manager from the lock file (`bun.lock` or `bun.lockb` means Bun). More than one kind of
  lock file is an error until `package_manager` is set. The runtime defaults to `node`.
- `init` writes process commands for the choice, using each package manager's own syntax: npm needs `--` before
  script arguments and pnpm must not have it. `bun run` still honours a script's Node shebang, so the Bun
  runtime needs `bun --bun run`.
- Trivy reads `bun.lock`, not the binary `bun.lockb`, so `doctor` asks to migrate.

### FrankenPHP and Octane

With `php.server = "frankenphp"` the `web` process is `php artisan octane:start --server=frankenphp` on
`127.0.0.1:${PORT_WEB}`, plain HTTP behind `rig`'s proxy. `init` selects it when the project requires
`laravel/octane` and is configured for FrankenPHP, and writes the process command.

- **Loopback only.** Octane's `--host` does not restrict where FrankenPHP listens. `rig` writes a copy of the
  installed Octane's Caddyfile, with the global option `default_bind 127.0.0.1`, to its state directory and passes
  it as `--caddyfile`, which the command names as `${RIG_CADDYFILE}`. `rig` refuses an Octane command that does not pass it, and a Caddyfile that says where to listen, imports or writes files. A test checks the listening address of `web`; a request from the LAN is not enough, because a
  firewall can hide the problem.
- **One PHP for everything.** FrankenPHP embeds a thread-safe (ZTS) PHP. The CLI, Composer and tests must use that
  same PHP, extensions and ini: a non-ZTS CLI with the ZTS extension directory breaks. nixpkgs caches FrankenPHP
  for its default PHP series only. Another series or extension set compiles locally, which takes minutes (7 to 14
  for PHP 8.4 in the spikes).
- **Binary.** Octane must use the locked FrankenPHP from `PATH`, which it prefers to one in the project root, and
  must never download its own. `doctor` warns about a `frankenphp` file in the project root. Check that the locked
  binary is found before starting, because Octane otherwise offers to download one.
- **Project write.** `octane:start` creates `public/frankenphp-worker.php` if missing (see section 11).
- **Ports.** FrankenPHP has an admin endpoint. Its default depends on the web port (2019 plus the web port minus
  8000) and can land on another instance's port. Give every instance its own (`PORT_SERVER_ADMIN`, passed as
  `--admin-port`), and its own `XDG_CONFIG_HOME` and `XDG_DATA_HOME`.
- **Code changes.** Workers keep code in memory. The dev command uses `--watch`, which needs no JavaScript package
  in the project because FrankenPHP has its own watcher. `rig` restarts `web` after `.env`, `rig.local.toml` or
  lock changes.
- **Guard.** `auto_prepend_file` runs for the worker script. In worker mode `$_SERVER` is rebuilt from the server's
  process environment on each request, so the values must be right there, not only patched by the prepend file.
  They are when the server starts through `octane:start`, which the guard covers.

## 6. Nix provider

- `rig` generates `flake.nix` and `flake.lock` in the state directory from `rig.toml` and `rig.lock`. Nothing Nix
  related is written into the project, because flakes ignore untracked files.
- The environment comes from `nix print-dev-env --json`, cached by lock hash and system, with a GC root so
  `nix-collect-garbage` cannot remove it. A profile is enough as a GC root. Read the cache without calling `nix`,
  which takes seconds.
- Do not pass on what the build environment sets for itself: `HOME`, `TMPDIR`, `TERM`, `SHELL`, `out`, and the Nix
  compiler and Apple SDK variables (`CC`, `SDKROOT`, `DEVELOPER_DIR`).
- Store paths and versions follow the pinned nixpkgs. `php = "8.4"` selects the series, not a patch release.
- Binary cache signature checking stays on. `rig` adds no cache on its own.
- Caddy comes from the nixpkgs revision built into the `rig` release, not from the project.
- Own flake: `.envrc` contains `use flake` followed by `rig env --export bash --no-toolchain`, so `rig` adds only
  its variables. Also publish a `lib.mkToolchain` flake output so a user's flake can build the same toolchain
  from `rig.toml`. It honours `rig.lock` by fetching nixpkgs at the locked `rev` and `narHash`
  (`builtins.fetchTree`), whatever nixpkgs the user's flake has.
- PHP series that nixpkgs no longer carries are an error in v1.

## 7. Instances, names and ports

An **instance** is one checkout: the main one or a worktree. Each clone is a separate project. `rig` stores a
project ID in the git common directory and an instance ID in the worktree's git directory, so both survive a move.
The slug is fixed at creation, even if the branch changes. A detached HEAD takes its slug from the folder name.

| Thing | Main checkout | Worktree for `feature/billing` |
| --- | --- | --- |
| Slug | none | `billing` |
| Web | `https://shop.rig.localhost` | `https://billing.shop.rig.localhost` |
| Vite | `https://vite.shop.rig.localhost` | `https://vite.billing.shop.rig.localhost` |
| Database | `shop` | `shop__billing` |
| Test database | `shop__test` | `shop__billing__test` |

- Slug: last branch segment, lowercased, `[a-z0-9-]` with no repeated hyphens. Reserved: `test`, `vite`, `ws`,
  `mail`, `www`. On collision or a reserved word use the whole branch name, then add a short hash.
- Database names turn `-` into `_`, so `__` only ever separates parts. The name before `__test` is at most 48
  characters, which leaves room for Laravel's `_test_<n>` parallel suffix within 63. Longer names are truncated
  and get a short hash.
- Hostnames and database names are checked for uniqueness across all projects. A second project with the same
  `name` gets a suffix, and `init` says so.
- A detected Reverb server gets `PORT_REVERB`, a `ws.` hostname, a `reverb` process
  (`php artisan reverb:start`) and managed `REVERB_*` and `VITE_REVERB_*` values for where the server is. The
  app ID, key and secret stay the project's own.
- Ports come from 20000 to 29999, are checked for being free, and are stored. A taken port later is an error
  with a fix command, never a silent change.
- Worktrees made by plain `git worktree add` or an agent tool are registered on their first `rig up`.

```mermaid
stateDiagram-v2
    [*] --> Creating
    Creating --> Ready : all steps done
    Creating --> Failed : a step fails
    Failed --> Creating : run again
    Ready --> Running : up
    Running --> Ready : down
    Running --> Removing : remove
    Ready --> Removing : remove
    Failed --> Removing : remove
    Removing --> [*]
```

### `rig wt add <branch>`

```mermaid
sequenceDiagram
    participant U as CLI or MCP
    participant D as daemon
    participant G as git
    participant S as services
    U->>D: add branch
    D->>G: git worktree add
    D->>D: check approval, reserve slug and ports
    D->>D: copy listed files
    D->>S: create role, databases, valkey
    D->>S: clone snapshot if one exists
    D->>D: install dependencies
    D->>D: php artisan migrate
    D->>D: start processes, add proxy routes
    D-->>U: URL and paths
```

`rig up` runs the same steps (without `git worktree add`) on any checkout that is not provisioned, so a fresh
clone works with one command. Each step is recorded and can be repeated safely. Without a snapshot, run
`migrate --seed` on the empty database. An existing branch is checked out. A new one starts from the current `HEAD`.

- No `.env` and none to copy: create it from `.env.example` and run `php artisan key:generate`.
- Install dependencies with `js.package_manager`, always in frozen-lockfile mode.

`rm` stops processes, then removes the worktree, test and parallel-test databases, the database, Valkey data and
ports. It refuses when there are uncommitted or untracked files (ignoring the copied and ignored ones) unless
`--force`. It always backs up the database first, also through MCP. It never deletes the branch. Backups of
removed instances stay under the project in the state directory, and `rig db restore <name>` can load them. `prune` cleans up instances whose directory no longer exists, after
backing up their databases.

## 8. Services

| Service | Server | Per instance |
| --- | --- | --- |
| PostgreSQL | One per project; a worktree that differs has its own | Database, test database |
| MySQL | One per project; a worktree that differs has its own | Database, test database |
| Valkey | **One process per instance** | Everything |
| Mailpit | One, shared by all projects, from the `rig` release's nixpkgs | Nothing. One inbox. |

- The database server binary comes from the main checkout's `rig.lock`. A patch difference is reported by `status`.
- A worktree whose database major version, extensions or settings differ from the main checkout's `rig.toml` gets
  **its own server**, and `up` says so. It keeps it until the worktree is removed, also when it matches again, so
  that data never moves back and forth unseen.
  - Its data moves there once, by dump and restore, after a backup. A new worktree gets the `default` snapshot the
    same way. Data does not cross major versions: with another major the database starts empty and is seeded.
  - `db restore <name>` also loads a snapshot of the shared server. A snapshot made in such a worktree stays there.
  - While data moves, only `rig` can connect to it.
  - `wt rm` and `prune` keep data of another major version, which they cannot back up, in the backup folder.
- A project server runs while any of its instances is up. `down` stops it only when the last one stops.
- Tests use their own Valkey database numbers (`REDIS_DB=2`, `REDIS_CACHE_DB=3`), so flushing or queueing in
  tests never touches development data.
- Valkey is not shared, because `cache:clear` flushes the whole Redis database and would wipe other worktrees.
- All servers listen on loopback only, with generated passwords.
- Each project has three roles: **dev** owns the development databases, **test** can access only the test
  databases and may create parallel ones, and **read** is read-only for MCP queries. Sharing the owner across
  worktrees means cloned tables keep a usable owner.
- MySQL grants must escape `_`, which is otherwise a wildcard.
- **Snapshots:** `rig db snapshot [name]` (name `default` if omitted) stops the instance's app processes, copies
  its database and restarts them. PostgreSQL uses a template database with connections disallowed. MySQL uses a
  dump file. New worktrees clone `default`, never a database in use. Snapshots belong to the project, and
  overwriting one needs `--force`.
- PostgreSQL snapshots and clones use `STRATEGY file_copy`, on macOS with `SET file_copy_method = clone`.
- PostgreSQL does not copy database privileges: on every clone `REVOKE CONNECT ... FROM PUBLIC` and grant again,
  or the test role can open it.
- A template copy fails while any client is connected, including a GUI or `tinker` that `rig` did not start. End
  those sessions first, or say which they are.
- MySQL: loading functions needs `log_bin_trust_function_creators` or no binary log. A routine that names its
  database explicitly still points at the source.
- **Backups** are separate. `reset` and `restore` stop the instance's app processes first. `reset` takes one, drops, creates and runs `migrate --seed`. `restore [name]` returns
  the latest backup, or a named backup or snapshot. Keep the last five backups per instance.

## 9. Environment

Sources, merged into one set, each variable remembering its source (`rig env` shows it):

```mermaid
flowchart LR
    nix[toolchain env] --> merge
    vars["env.vars in rig.toml"] --> merge
    secrets["secrets, later"] --> merge
    managed["managed by rig"] --> merge
    merge[merge] --> mode{mode}
    mode -->|process| p[process env, shell, direnv]
    mode -->|file| f[marked block in .env]
    mode -->|off| o[nothing injected]
```

- A key defined by both `env.vars` (or later secrets) and `rig` is a configuration error. `.env` is not a source.
- Managed keys: `APP_URL`, `DB_*`, `REDIS_*`, `MAIL_HOST`, `MAIL_PORT`, `MAIL_MAILER`, `PORT_*`,
  `VITE_DEV_SERVER_URL`, `SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`, `PHP_CLI_SERVER_WORKERS` (4, so that
  `artisan serve` can answer the app's requests to itself). `rig` never sets `APP_ENV` or `APP_KEY`.
- `off` also means `.env` is the user's job. `rig` still prints the values with `rig env`. Because a copied
  `.env` would point at the main database, `wt add` refuses in `off` mode, and `up` runs no migrations.
- `file` mode writes a block between `# rig:begin` and `# rig:end`. Managed keys already outside the block are
  commented out with a `# rig:was ` prefix, after confirmation the first time. A worktree's copied `.env` gets the
  same treatment. Switching the mode away restores those lines.
- `rig exec`, `run` and `shell` remove inherited managed keys before adding this instance's.
- Laravel reads real environment variables before `.env`. A cached config hides changes; `doctor` warns, and
  test runs ignore it (guard step 3).

### The PHP guard: right database, and tests kept apart

Exported variables can be stale (a shell that moved from the main checkout into a worktree), and they win over
`.env.testing` and non-forced `phpunit.xml` entries. Either can make `migrate:fresh` or `RefreshDatabase` wipe the
wrong data.

This mechanism belongs to the PHP runtime; Laravel tells it which keys are managed and which commands are tests.
Another runtime needs its own way to keep tests away from development data.

In `process` and `file` mode `rig` adds a PHP `auto_prepend_file` through an ini directory of its own.
`PHP_INI_SCAN_DIR` must list both the Nix wrapper's directory and `rig`'s, or every extension is lost:

1. Find the instance from the application's directory (the script's path first, then the working directory), not
   from inherited variables.
2. Overwrite all managed keys in `getenv`, `$_ENV` and `$_SERVER` from that instance's env file (mode 0600).
3. For PHPUnit, Pest, ParaTest and their workers, `artisan test`, and any run with `--env=testing`: set
   `DB_URL` to an empty string (unset, a `.env` file supplies it again) and switch to the test database **and the test role**. With `test.database = "sqlite-memory"`, set
   `DB_CONNECTION=sqlite` and `DB_DATABASE=:memory:` instead. Also switch to the test Valkey databases, set
   `MAIL_MAILER=array`, and point `APP_CONFIG_CACHE` at a nonexistent per-instance path, so a cached config
   cannot send tests to development data. Fail if `phpunit.xml` forces a `DB_*` or `REDIS_*` value (`force`, or
   a `<server>` entry), because it would apply after the guard.
4. Fail closed if the instance or test database is unknown. Refuse `artisan dusk`, which is not supported yet.

Not covered, and `doctor` and the docs must say so: a PHP that does not load this ini (IDE's own or a user
flake's), `php -r` and `php -R` (PHP runs no `auto_prepend_file` for them), Codeception, Behat, and `off` mode.
Parallel tests need Laravel's runner (`artisan test --parallel` or `pest --parallel`): bare `paratest` stays on the
test database, but its workers share it.

### direnv and shell

`rig direnv` writes `.envrc`, or appends its lines to an existing one, and records the file's hash as approved:

```sh
watch_file rig.toml rig.lock
eval "$(rig env --export bash)"
```

The export also emits `watch_file` for a per-instance stamp that `rig` touches after provisioning, so direnv
reloads when ports or credentials appear. Entering a folder loads variables only and starts nothing. Before
provisioning, export the toolchain and print one hint. Before approval, export nothing and say so. `rig wt add`
runs `direnv allow` only when the worktree's `.envrc` matches a recorded hash. `rig exec` is how non-interactive
shells get the environment.

## 10. HTTPS

- Hostnames end in `.rig.localhost`. The suffix is defined in one place in the code, so it can later become a
  machine setting; changing it means a new root CA and new hostnames for existing instances.
- `rig` sets up no name resolution. `.localhost` is reserved (RFC 6761), and browsers and curl, also PHP's curl
  extension, resolve every name below it to loopback by themselves.
- Other programs ask the system, which may not: on WSL2 with Ubuntu, glibc, Node and PHP's streams did not resolve
  `a.shop.localhost`. So whatever `rig` gives an application for calls to itself or to its services uses
  `127.0.0.1`, and `doctor` and the docs say that such a program cannot use the public address.
- `rig trust` creates a root CA with X.509 name constraints for `rig` (which covers its subdomains), gives it to Caddy, and adds the
  public certificate to the trust store. The constraints also exclude all IPv4 and IPv6 addresses. `rig untrust` reverses it. The key never leaves the state directory.
- The daemon runs one Caddy and configures it through its admin API on a unix socket. It listens on 80/443 where
  allowed, otherwise on high ports behind a forwarder.
- Caddy routes each hostname to the instance's web or Vite port, including websockets.

| Platform | Ports 80 and 443 | Trust |
| --- | --- | --- |
| macOS | A small `launchd` service forwards loopback 80 and 443 to Caddy | System Keychain |
| NixOS | `rig trust` prints the sysctl config | Snippet with `security.pki.certificates` inline, plus browser NSS stores |
| Other Linux | One-time sysctl, with sudo | Distro store and browser NSS |
| WSL2 | As Linux | Also import on Windows |

- PHP, Node and Bun get a CA bundle containing the system roots plus the local root. The PHP ini also sets
  `curl.cainfo` and `openssl.cafile`.
- `rig init` proposes, and applies only after confirmation: Laravel `trustProxies` for `127.0.0.1`, and Vite
  `server.origin`, `server.hmr` and `cors` settings read from the env.
- Caddy issues the sites' certificates with `tls internal`, so `rig`'s root must be its CA named `local`. Set
  `install_trust: false`, or Caddy tries `sudo` to install a root itself.
- Go ignores `SSL_CERT_FILE` on macOS, so Go programs there trust the root only through the keychain.
- On macOS an unprivileged process may bind a port below 1024 on `0.0.0.0` but not on `127.0.0.1`, hence the
  forwarder. Ports 80 and 443 can already be taken (by Valet, for one), which `doctor` reports.

Measured on WSL2 with NAT networking:

- Windows reaches a WSL server on `127.0.0.1` or `::1` through `localhost`, but no other `127.x` address. UDP is
  not forwarded, so Windows cannot query a DNS server on WSL's loopback.
- Windows NRPT rules and hosts entries also apply inside WSL.
- A port can be bound in WSL while a Windows process holds it. Windows clients then reach the Windows one, so
  `doctor` checks both sides. A taken privileged port reports "permission denied", not "address in use".
- With `net.ipv4.ip_unprivileged_port_start=80`, an unprivileged server on WSL's `127.0.0.1:80` and `:443` is
  reached from Windows through `localhost`. Windows then listens on loopback only.
- Windows enforces the name constraints. With the root in the current user's store (no elevation; adding and
  removing it each show a dialog), Chrome loaded `https://shop.rig` through a hosts entry (measured with the former `.rig` suffix) and refused a certificate
  that also named `example.com`.

The spikes showed the name constraints enforced by OpenSSL, curl, PHP, Node, Bun, Go, Chrome, Safari and Firefox
(Linux). Not verified yet: Firefox on macOS; Safari, and browsers on Windows against a server in WSL2, with
`.localhost` names; Edge and Firefox on Windows; the port forwarder on macOS; installing into the System keychain or
a Linux trust store.

## 11. CLI, writes and approval

| Command | Purpose |
| --- | --- |
| `init` | Adopt an existing project, register MCP servers (`rig`, and Laravel Boost if installed) |
| `lock`, `update` | Pin or bump versions |
| `up`, `down`, `status` | This instance; `--all` for every instance |
| `wt add`, `ls`, `rm`, `cd`, `prune` | Worktrees. `cd` needs `eval "$(rig hook zsh)"` |
| `shell`, `exec -- cmd`, `run name`, `env`, `direnv` | Using the environment |
| `logs [-f] [process]` | Logs |
| `db shell`, `snapshot`, `reset`, `restore` | Database |
| `approve` | Approve the current `rig.toml`; interactive terminal only |
| `php xdebug on\|off` | PHP projects only: toggle Xdebug for this instance |
| `trust`, `untrust`, `doctor` | Machine setup and diagnosis |
| `hook <shell>`, `daemon`, `mcp` | Shell integration and the other two roles of the binary |

Every command supports `--json` except `shell`, `db shell` and `logs -f`, which stream. Exit codes: 0 success,
1 failure, 2 usage or configuration error, 3 approval needed.

**Files `rig` may write in a project:**

| File | Written by |
| --- | --- |
| `rig.toml` | `init` |
| `rig.local.toml` | `php xdebug` |
| `.gitignore` (adds `rig.local.toml`) | `init` |
| `rig.lock` | `lock`, `update`, `init` |
| `.envrc` | `direnv`, `wt add` (only if missing) |
| `.env` | `up`, `wt add`: created or copied, and the block in `file` mode |
| `public/frankenphp-worker.php` | Octane, on first start |
| `database/database.sqlite` | `up`, when there is no database service |
| Agent MCP config, Laravel and Vite edits | `init`, after confirmation |

Composer, package managers and project commands write their own files. System settings change only in `trust` and
`untrust`.

**Approval:** the hash covers the whole of `rig.toml` and the whole of `rig.lock`, including store paths. A
project keeps the approved contents and their hashes, so branches can differ and a diff can be shown. An unapproved hash makes `up`, `shell`, `exec`, `run`, `env`, direnv and
MCP fail with exit code 3 and show the diff. MCP can never approve. This protects against surprises, not against
an agent that has a shell as your user. The approval screen says that Composer and package scripts will also run.

## 12. MCP

| Tool | Actions | Guardrail |
| --- | --- | --- |
| `project` | status, init, up, down | Only under allowed roots. `init` writes `rig.toml` and `rig.lock` only; a human then approves |
| `worktree` | add, list, remove | No `--force` |
| `logs` | read since cursor, search, last error | Size-capped, secrets redacted |
| `command` | list, run, exec | `exec` only with `allow_exec = true` |
| `db` | schema, query, snapshot, reset | Query as a read-only role with timeout and row limit. Reset needs `confirm: true` and always backs up |
| `env` | list | Secret values hidden |
| `php` | xdebug on, off | Only listed in PHP projects |

Each tool takes an optional `instance` (default: the instance containing the server's working directory) and only
reaches instances of that project. Errors carry a stable code and a suggested next step.

Redaction is a convenience. Code run by an agent can read its own environment.

**Later, shared secrets:** a `SecretProvider` fetches only keys mapped in `rig.toml` from Infisical, injects them
into listed processes, never writes them to disk, and never into tests or agent instances unless enabled with a
separate narrow identity. v1 only needs env resolution to support multiple sources.

## 13. Logs, processes, errors

- The supervisor starts each process in its own process group, stops with SIGTERM then SIGKILL after 10 seconds,
  and restarts crashes with backoff, giving up after five in a minute. If the daemon dies, processes may keep
  running; on startup it reaps recorded process groups after checking their identity.
- Logs are JSON lines with a sequence number, per instance and process, rotated by size. Laravel's log file is
  tailed as its own source.
- `core` defines errors with codes. CLI and MCP render the code, message and next step. Errors are wrapped with
  context and handled once.
- Registry schema changes use numbered migrations.

## 14. Code standards

The standards are in the repository: the style guide, the linter settings and `AGENTS.md`. Never disable a linter
or loosen a setting without asking. Project overrides to the guide: line limit 120, and standard `sync/atomic`
types.

Consequences for this design:

- No package globals and no `init()`, and MCP tools are built with constructor functions. One exception, for idiomatic
  cobra: package `cmd` may declare globals, without the `_` prefix, and use `init()`.
- Exit only in `main`. No `panic`.
- `log/slog` with an injected logger, context-aware calls.
- `context.Context` on everything that does I/O; subprocesses use `exec.CommandContext`, only in `execx`.
- Subprocess arguments are slices. Config strings for processes run through `sh -c` only in `execx`, after approval.
- Exhaustive switches over state and service enums. Enums start at one.
- Tests live in `_test` packages and run in parallel where they can.

CI runs on GitHub Actions, with `govulncheck` and Trivy scanning `go.mod`. In user projects, scheduled
scans cover `composer.lock` and the JavaScript lock file.

## 15. Testing

- Unit tests for `core` with fake adapters: naming (including collisions and reserved words), ports, env merge,
  state machine, approval.
- Every protected key is rejected, and so is any key outside the `rig.local.toml` allowlist.
- `core` tests use a fake provider, runtime and framework, which proves it depends on neither Nix nor PHP.
- A project without the PHP runtime has no `php` command or MCP tool, and rejects `[php]` sections.
- Golden files for generated service configs, `flake.nix`, Caddy config, `.envrc` and `.env` block.
- Integration tests (build tag) for each service driver against real servers from Nix.
- One end-to-end test with a fixture Laravel app: two worktrees with conflicting migrations, both reachable over
  HTTPS, `cache:clear` and tests in one leave the other and the development data unchanged.
- Guard tests: cached config, `phpunit.xml` with forced entries, a test that flushes Redis.
- Run that test with both PHP web servers. With FrankenPHP, two instances run at once without a port clash.

## 16. Milestones

Build in order. Each is done only when its check passes.

| # | Content | Done when |
| --- | --- | --- |
| 0 | Repository setup, guard rails and spikes (done; the full spike report is in this file at `cc51189`) | Done |
| 1 | Config, lock, approval, Nix provider, `init`, `shell`, `exec`, `direnv`, Node and Bun (toolchain only) | NixOS and macOS report identical versions |
| 2 | Daemon, supervisor, PostgreSQL, SQLite, Valkey, env, PHP guard, `up`, `logs`, `php xdebug` | A fresh clone runs with `rig up`; tests leave dev data intact |
| 3 | Worktrees, snapshots, backups, `db` commands, `prune`, proxy, `trust`, Octane with FrankenPHP, Reverb | The end-to-end test passes with both web servers |
| 4 | MCP, and `init` registering it | An agent builds a change in its own worktree with no manual setup |
| 5 | MySQL, Mailpit, `doctor`, `rig ci` mode for CI pipelines, WSL2, full README | End-to-end test passes on MySQL and WSL2 |
| 6 | Phoenix adapter and Elixir runtime | Phoenix works without a Laravel or PHP specific change in `core` |

`rig ci` is not yet designed. Design it at the start of milestone 5.

### Notes for later milestones

| Milestone | Item |
| --- | --- |
| 1 | Do not pass the Nix compiler and Apple SDK variables (`CC`, `SDKROOT`, `DEVELOPER_DIR`) into the environment |
| 3 | Verify `.localhost` names in Safari, and from Windows browsers with the server in WSL2 (section 10) |
| 3 | On macOS, clone PostgreSQL with `file_copy_method = clone` |
| 3 | Handle ports 80 and 443 already being taken, for example by Valet |
| 5 | MySQL's `lower_case_table_names` is 2 on macOS, unlike Linux |
| Any | Nothing has been run on `aarch64-linux`; only evaluation was done |

### Before the repository goes public

- Check that nothing in it or its history is private: tokens, `.env` files, local paths and the text of private
  documents.
- Turn on branch protection for `main`: require a pull request and the CI checks, block force pushes and deletion,
  and allow no bypass for agents. An agent that uses the author's own GitHub token with admin rights can undo this,
  so agents get a token without them.

## Phoenix notes (milestone 6, not to be built now)

Verify all of these against the current Phoenix release first.

| Part | Phoenix |
| --- | --- |
| Toolchain | Erlang and Elixir, a file watcher on Linux, Node only if the project needs it |
| Processes | `mix phx.server`, which also runs the asset watchers |
| Setup | `mix deps.get`, `mix ecto.setup` |
| Debugging | An IEx shell attached to the running node |

- Generated `config/dev.exs` and `config/test.exs` hardcode database settings. `init` must edit them to read
  from the environment, after confirmation. The test config must never fall back to the development database.
- Each worktree has its own `deps` and `_build`. Consider copying them to avoid a full first compile.
- Each running instance needs a unique node name, or a shell can attach to the wrong worktree.

## 17. Project, licence and README

- Name: `rig`, published as the Rotaros product rotaros/rig, in its own repository, `github.com/JensvandeWiel/rig`.
  The Go module path is the same.
- Licence: copyleft, GPL-3.0-or-later. Check that every dependency is compatible.
- The README has an "Inspiration" section that credits what `rig` learned from, with links, and says what each one
  contributed. It does not rank or criticise them.
- Laravel Boost is a companion that `init` registers.
