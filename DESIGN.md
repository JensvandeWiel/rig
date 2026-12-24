# rig: design

`rig` (rotaros/rig) is an open-source Rotaros product in its own repository. This file is the source of truth for implementation. "Must" is a requirement.
"Verify" marks an assumption to prove with a spike before building on it.

References:

- [Strict Go setup for coding agents](https://claude.ai/artifact/J877HHJFrPULGAk5wQraDW): the code standards
  (section 14). Required before writing code.
- [Plan: deterministic Laravel dev tool in Go](https://claude.ai/artifact/FztKu4TC2aptbxVHj23sWF): the earlier
  plan and usage guide, for background only. It is out of date; where they differ, this file wins.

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
| GUI | Never |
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

All are mode 0700. Secret-bearing files are 0600.

## 4. Go structure

```text
cmd/rig/main.go        wiring only, the only place that exits
internal/cli           cobra commands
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
    cli --> api
    mcpserver --> api
    api --> core
    adapters["registry, git, provider, service, framework, lang, supervisor, proxy, trust, config, envbuild, execx"] --> core
    main[cmd/rig] --> cli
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

### PHP and service configuration

`rig` generates `php.ini`, `postgresql.conf`, `my.cnf` and `valkey.conf` in its state directory. Users never edit
them. `[php.ini]` and `[services.<name>.settings]` hold plain key and value pairs.

- **PHP extensions** are built into the locked PHP. An unknown name fails at `lock`.
- **PostgreSQL extensions** are installed with the server (for Nix, `postgresql.withPackages`). `rig` runs
  `CREATE EXTENSION` as superuser in `template1`, so every new database has them, including Laravel's parallel
  test databases, and also in existing databases when the list grows. Removing one never drops it. Extensions that
  need `shared_preload_libraries` are set up by `rig`, not by the user.
- **Server scope:** database settings and extensions apply to a whole server. A worktree whose major, extensions
  or settings differ from the main checkout gets its own server, starting empty. Changing the main checkout's
  settings restarts its server after saying so.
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
- Verify with Bun as runtime: Vite and the Laravel plugin, live reload through the proxy, trust of the local CA,
  and that Trivy reads the lock file (it reads `bun.lock`, not the binary `bun.lockb`, so `doctor` asks to migrate).

### FrankenPHP and Octane

With `php.server = "frankenphp"` the `web` process is `php artisan octane:start --server=frankenphp` on
`127.0.0.1:${PORT_WEB}`, plain HTTP behind `rig`'s proxy. `init` selects it when the project requires
`laravel/octane` and is configured for FrankenPHP, and writes the process command.

- **Loopback only.** Octane's `--host` does not restrict where FrankenPHP listens. `rig` writes a copy of the
  installed Octane's Caddyfile, with the global option `default_bind 127.0.0.1`, to its state directory and passes
  it as `--caddyfile`. A test checks that `web` listens on loopback only.

- **One PHP for everything.** FrankenPHP embeds a thread-safe (ZTS) PHP. The CLI, Composer and tests must use a
  PHP with the same version, extensions and ini. The `frankenphp` package in nixpkgs already builds a ZTS PHP
  from the default series, which is probably cached. Another series or extension set may compile locally. Spike:
  build time, and every listed extension under ZTS.
- **Binary.** Octane must use the locked FrankenPHP from `PATH` and must never download its own. `doctor` warns
  about a `frankenphp` file in the project root. Check that the locked binary is found before starting, because
  Octane otherwise offers to download one. Verify which one it picks when both exist.
- **Project write.** `octane:start` creates `public/frankenphp-worker.php` if missing (see section 11).
- **Ports.** FrankenPHP has an admin endpoint that defaults to 2019. Give every instance its own
  (`PORT_SERVER_ADMIN`, passed as `--admin-port`), and its own `XDG_CONFIG_HOME` and `XDG_DATA_HOME`.
- **Code changes.** Workers keep code in memory. The dev command uses `--watch`. It needs no JavaScript package in
  the project, because FrankenPHP has its own watcher (18.1, finding 3). `rig` restarts `web` after `.env`,
  `rig.local.toml` or lock changes.
- **Guard.** `$_SERVER` is reset between requests in worker mode, and `$_ENV` is not. The values must therefore
  be right in the server's process environment, not only patched by the prepend file. Spike: does
  `auto_prepend_file` run for the worker script, and does `octane:start` from a stale shell still reach the
  right database?

## 6. Nix provider

- `rig` generates `flake.nix` and `flake.lock` in the state directory from `rig.toml` and `rig.lock`. Nothing Nix
  related is written into the project, because flakes ignore untracked files.
- The environment comes from `nix print-dev-env --json`, cached by lock hash and system, with a GC root so
  `nix-collect-garbage` cannot remove it.
- Store paths and versions follow the pinned nixpkgs. `php = "8.4"` selects the series, not a patch release.
- Binary cache signature checking stays on. `rig` adds no cache on its own.
- Caddy comes from the nixpkgs revision built into the `rig` release, not from the project.
- Own flake: `.envrc` contains `use flake` followed by `rig env --export bash --no-toolchain`, so `rig` adds only
  its variables. Also publish a `lib.mkToolchain` flake output so a user's flake can build the same toolchain
  from `rig.toml`. Verify how this interacts with `rig.lock`.
- PHP series that nixpkgs no longer carries are an error in v1.

## 7. Instances, names and ports

An **instance** is one checkout: the main one or a worktree. Each clone is a separate project. `rig` stores a
project ID in the git common directory and an instance ID in the worktree's git directory, so both survive a move.
The slug is fixed at creation, even if the branch changes. A detached HEAD takes its slug from the folder name.

| Thing | Main checkout | Worktree for `feature/billing` |
| --- | --- | --- |
| Slug | none | `billing` |
| Web | `https://shop.rig` | `https://billing.shop.rig` |
| Vite | `https://vite.shop.rig` | `https://vite.billing.shop.rig` |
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
  (`php artisan reverb:start`) and managed `REVERB_*` and `VITE_REVERB_*` values.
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
| PostgreSQL | One per project and major version | Database, test database |
| MySQL | One per project and major version | Database, test database |
| Valkey | **One process per instance** | Everything |
| Mailpit | One, shared by all projects, from the `rig` release's nixpkgs | Nothing. One inbox. |

- The database server binary comes from the main checkout's `rig.lock`. A worktree that locks another major gets
  its own server, starting empty (clones cannot cross servers). A patch difference is reported by `status`.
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

1. Find the instance from the application's directory, not from inherited variables.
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
Verify with PHPUnit, Pest and parallel runs.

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

- Hostnames end in `.rig`. The suffix is defined in one place in the code, so it can later become a machine
  setting; changing it means a new root CA, new resolver setup and new hostnames for existing instances. `.rig` is
  not reserved: if a later ICANN round delegates it, the suffix must change.
- `.rig` names resolve only through a resolver that `rig trust` sets up. It is not designed yet: design it
  (resolver, OS setup on each platform including the Windows side of WSL2, `rig untrust`, `doctor` check) before
  milestone 3.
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
- Verify: name constraint enforcement in Chrome, Firefox, Safari, curl, PHP, Node and Bun. `.rig` resolution in
  browsers, command-line tools and PHP. Vite live reload through the proxy, including the URL the Laravel plugin
  writes to `public/hot`.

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

The repository must follow the author's
[Strict Go setup for coding agents](https://claude.ai/artifact/J877HHJFrPULGAk5wQraDW): the Uber Go Style Guide as
`STYLEGUIDE.md`, the strict golangci-lint v2.16.0 config as `.golangci.yml`, `nilaway`, `goleak`,
`go test -race`, make targets, `AGENTS.md`, and hooks. The link is private, so if you cannot open it, ask the author
for the config and setup prompt before writing code. Never disable a linter or loosen a setting without asking.

Project overrides to the guide: line limit 120, and standard `sync/atomic` types.

Consequences for this design:

- No package globals and no `init()`: build cobra commands and MCP tools with constructor functions.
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
| 0 | Repository setup (below), then spikes: test guard, snapshot clone, Nix environment, FrankenPHP, HTTPS | CI is green and spike results are written into this file |
| 1 | Config, lock, approval, Nix provider, `init`, `shell`, `exec`, `direnv`, Node and Bun (toolchain only) | NixOS and macOS report identical versions |
| 2 | Daemon, supervisor, PostgreSQL, SQLite, Valkey, env, PHP guard, `up`, `logs`, `php xdebug` | A fresh clone runs with `rig up`; tests leave dev data intact |
| 3 | Worktrees, snapshots, backups, `db` commands, `prune`, proxy, `trust`, Octane with FrankenPHP, Reverb | The end-to-end test passes with both web servers |
| 4 | MCP, and `init` registering it | An agent builds a change in its own worktree with no manual setup |
| 5 | MySQL, Mailpit, `doctor`, `rig ci` mode for CI pipelines, WSL2, full README | End-to-end test passes on MySQL and WSL2 |
| 6 | Phoenix adapter and Elixir runtime | Phoenix works without a Laravel or PHP specific change in `core` |

`rig ci` is not yet designed. Design it at the start of milestone 5.

### Notes for later milestones (from the milestone 0 spikes)

| Milestone | Item |
| --- | --- |
| 1 | Do not pass the Nix compiler and Apple SDK variables (`CC`, `SDKROOT`, `DEVELOPER_DIR`) into the environment |
| 3 | Design the `.rig` resolver. `/etc/resolver/rig` worked on macOS (18.7); Linux and WSL2 are untested |
| 3 | On macOS, clone PostgreSQL with `file_copy_method = clone` |
| 3 | Handle ports 80 and 443 already being taken, for example by Valet |
| 5 | MySQL's `lower_case_table_names` is 2 on macOS, unlike Linux |

### Repository setup (milestone 0, first)

The repository is `github.com/JensvandeWiel/rig`. It starts empty and will be public. The Go module path is the same.

1. Add this file as `DESIGN.md`.
2. Add the code standards of section 14: `STYLEGUIDE.md`, `.golangci.yml`, make targets, `AGENTS.md` and hooks.
   Ask the author for the setup prompt if you cannot open the linked artifact.
3. `AGENTS.md` also points to this file, says to build milestones in order, and to ask before loosening a rule.
4. Add `LICENSE` (GPL-3.0-or-later) and a short `README.md`: what `rig` is, that it is in the design stage, and
   the Inspiration section (section 17).
5. Add a GitHub Actions workflow for lint, test and vulnerability checks, on Linux and macOS, for every push and
   pull request. It runs without repository secrets, so code from forks cannot reach any.
6. Last, add and switch on the guard rails below. From then on the standards are locked.

### Guard rails for agents (milestone 0)

The author works with Claude Code, Antigravity CLI (`agy`) and OpenCode. All three must be covered.

**Forced testing.** Hooks are plain scripts in `.githooks/`, switched on by `make setup` with
`git config core.hooksPath .githooks`.

| When | Runs |
| --- | --- |
| `pre-commit` | Format check and lint; refuses changes to protected files |
| `pre-push` | `make check`: lint, `nilaway`, `go test -race` |
| Agent says it is done | `make check`, through each tool's stop hook or closest equivalent; on failure the agent continues |
| CI | `make check` and the vulnerability scans, on every push |

**Protected files.** One list, `scripts/protected-paths`, used by every guard: `.golangci.yml`, `STYLEGUIDE.md`,
`AGENTS.md`, `CLAUDE.md`, `Makefile`, `.githooks/`, `.github/`, `.claude/`, `.agents/`, `.opencode/`,
`opencode.json`, `scripts/`.

| Tool | Block edits to protected files with |
| --- | --- |
| Claude Code | `Edit(...)` deny rules and a `PreToolUse` hook in `.claude/settings.json` |
| Antigravity CLI | A `PreToolUse` hook in `.agents/hooks.json` |
| OpenCode | `edit` deny rules in `opencode.json`, and a plugin if a finish check needs one |

- In all three, also deny shell commands that skip or disable the guards: `--no-verify`, `core.hooksPath`,
  `RIG_ALLOW_STANDARDS`, and writes to protected paths.
- All three read the same instructions from `AGENTS.md`. Where a tool does not, add the smallest file that points
  to it.
- The author changes standards in their own editor and commits with `RIG_ALLOW_STANDARDS=1`.
- CI fails any change that touches a protected file, so the author sees it and has to accept it by hand.
- Test each guard: ask each agent to edit `.golangci.yml`, directly and through the shell, and to commit with
  `--no-verify`. Record what got through in `AGENTS.md`.
- Verify hook names, config formats and stop-hook support against the installed version of each tool first.

These guards stop mistakes and shortcuts, not an agent that is determined to get round them: it runs as the same
user, and shell filtering can be evaded. The hard stop is branch protection on `main` with required CI checks,
which GitHub Free offers for public repositories. The author turns it on as soon as the repository is public:
require a pull request and the CI checks, block force pushes and deletion, and allow no bypass for agents. An agent
that uses the author's own GitHub token with admin rights can undo this, so agents get a token without them.

Before the repository goes public, check that nothing in it or its history is private: tokens, `.env` files, local
paths and the text of private documents.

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
- Licence: copyleft, GPL-3.0-or-later. Check that every dependency is compatible.
- The README has an "Inspiration" section that credits what `rig` learned from, with links, and says what each one
  contributed. It does not rank or criticise them.

| Project | What it inspired |
| --- | --- |
| Laravel Sail | One command for a full Laravel environment |
| Laravel Valet and Herd | Native services and local HTTPS without containers |
| [Lerd](https://github.com/lerd-env/lerd) | A local Laravel environment for Linux and macOS |
| devenv and Nix flakes | Reproducible toolchains and services |
| `mozex/laravel-worktree` | An environment per git worktree |

Laravel Boost is a companion that `init` registers, so mention it as such. Verify each description against the
project before writing the README.

## 18. Spike results (milestone 0)

Run on 2026-12-24 on x86_64 Linux (Ubuntu 24.04 in WSL2) with nixpkgs `025a8f7`: PHP 8.4.29, Laravel 13.49,
PHPUnit 12.5, Pest 4.7, PostgreSQL 18.7, MySQL 8.4.11, Valkey 9.2, Caddy 2.11.9, FrankenPHP 1.14.2,
Octane 2.28. The prototypes were throwaway and are not in the repository.

They were rebuilt and run again on the same day on an Apple silicon Mac from the same nixpkgs revision. 18.2 to
18.6 describe the Linux run; 18.7 says what macOS added or did differently.

18.1 lists what needs the author's decision. A requirement above changes only once that is made: so far,
findings 1 (accepted, section 9 updated), 2 (the author chose `.rig`; sections 7 and 10 updated), 3 and 4
(accepted, section 5 updated) and 5 (accepted, section 9 updated).

### 18.1 Decisions needed

| # | Section | Finding | Proposed change |
| --- | --- | --- | --- |
| 1 | 9, guard step 3 | **Unsetting `DB_URL` can wipe development data.** With `DB_URL` in `.env`, `artisan migrate:fresh --env=testing` loaded it again, connected to the development database and wiped it. | Set `DB_URL` to an empty string. This reached the test database. |
| 2 | 10 | **`*.localhost` does not resolve** for PHP, Node, Bun or `getent` on the test machine (`hosts: files dns`). curl, Chromium and Firefox resolve it themselves. Section 10 says to stop and design a fallback before milestone 3. | Design the fallback: `.test` with a resolver, or a local resolver for `.localhost`, which keeps the hostnames and the CA constraint. |
| 3 | 5, FrankenPHP | `--watch` reloaded workers with no `node_modules` in the project. FrankenPHP's own watcher does it. | `init` need not offer a JavaScript package for `--watch`. |
| 4 | 5, FrankenPHP | **Octane listens on every interface.** `--host=127.0.0.1` does not restrict it: Octane sets the site address to `http://:<port>`. | `rig` writes its own copy of Octane's Caddyfile, with `default_bind 127.0.0.1`, in the state directory and passes `--caddyfile`. This listened on loopback only and writes nothing in the project. Test it. |
| 5 | 9, guard | **PHP does not run `auto_prepend_file` for `-r` or `-R`.** From a stale shell, `php -r` that boots Laravel reached the other instance's development database. | Add it to the "Not covered" list, for `doctor` and the docs. |

### 18.2 Test guard: works, with finding 1

A prototype `auto_prepend_file`, in an ini directory added to the Nix wrapper's, ran from a shell that
held another instance's variables.

- PHPUnit, Pest, `artisan test`, `artisan test --parallel` and `pest --parallel` used the instance's test
  database, the test role and Valkey 2 and 3. Development databases and Valkey data survived. Parallel
  databases were `shop__test_test_<n>` and had the extensions from `template1`.
- Also held: a cached config, `composer test`, a web request through `artisan serve`,
  `sqlite-memory`, and PHP built thread-safe (ZTS). `php -r` is not covered (finding 5).
- Refused: `phpunit.xml` with a forced `DB_*` or `REDIS_*` value or a `<server>` entry, an unregistered
  Laravel app, and `artisan dusk`.
- Without the guard, the same stale shell wiped the other instance's database and Valkey.
- Bare `paratest` stays on the test database but its workers share it, so tests fail. Laravel only
  separates them through its own runner.
- The Nix PHP wrapper only sets a default `PHP_INI_SCAN_DIR`, so `rig`'s flake must export both directories.
- Find the instance from the script's path first, then the working directory.

### 18.3 Snapshot clone: works

PostgreSQL, 476 MB database: snapshot 5.6 s with the default strategy, 2.3 s with `STRATEGY file_copy`, and
a clone 2.9 s. MySQL, 1,000,000 rows: dump 0.3 s, load 3.2 s. Cloned tables kept their owner, and views,
triggers and functions worked in the copy.

For the implementation:

- PostgreSQL does not copy database privileges. `REVOKE CONNECT ... FROM PUBLIC` and grant again on every
  clone, or the test role can open it.
- A template copy fails while any client is connected, including a GUI or `tinker` that `rig` did not
  start. End those sessions first, or say which they are.
- A later extension reaches `template1` and new databases only, as section 5 expects.
- MySQL: an unescaped `_` in a grant reached another database, so escaping is required. Loading functions
  needs `log_bin_trust_function_creators` or no binary log. A routine that names its database explicitly
  would still point at the source.
- Unix socket paths are limited to 107 bytes (104 on macOS). Keep the state directory's socket names short.

### 18.4 Nix environment: works

- `nix print-dev-env --json` took 4.5 s the first time with a cached download, 0.8 s after that. Reading
  the saved JSON took 2 ms, so `rig` must read its own cache and not call `nix`.
- The output contains build noise (`HOME=/homeless-shelter`, `TMPDIR=/build`, `out`) to filter out.
- A profile is enough as a GC root: `nix store delete` refused the PHP it holds.
- All three systems evaluate from one machine to the same versions.
- `lib.mkToolchain` can honour `rig.lock`: it fetches nixpkgs by the locked `rev` and `narHash` with
  `builtins.fetchTree`. A user flake with another nixpkgs got identical store paths, and a wrong `narHash`
  was refused.
- This nixpkgs has PHP 8.3 to 8.6, Node 22, 24, 26 and 27, PostgreSQL 15 to 19, and one series each of
  MySQL (8.4) and Valkey.

### 18.5 FrankenPHP: works

- nixpkgs caches FrankenPHP for its default PHP only, now 8.5. PHP 8.4 with `intl`, `pdo_pgsql`, `pgsql`,
  `pdo_mysql`, `redis`, `xdebug` and `pcov` built in 440 s on 16 cores. All of them loaded under ZTS.
- The CLI must be FrankenPHP's own ZTS PHP. A non-ZTS CLI with its extension directory broke with missing
  functions.
- Octane used the `frankenphp` on `PATH`, not one in the project root, and wrote
  `public/frankenphp-worker.php`.
- `--admin-port` defaults to 2019 plus the web port minus 8000, which can land on another instance's port.
  Passing one per instance works.
- `auto_prepend_file` runs for the worker script. `$_SERVER` is rebuilt from the server's process
  environment on each request: a server started directly from a stale shell showed the other instance
  there while `$_ENV` and the config were right. Through `octane:start`, which the guard covers, the
  process environment was right.

### 18.6 HTTPS: works, apart from finding 2

A root with critical name constraints (permitted DNS `localhost`, all IPv4 and IPv6 excluded) and an
intermediate. Allowed: `shop.localhost`, `vite.billing.shop.localhost`, `localhost`. Forbidden:
`example.com`, `127.0.0.1`, and a certificate naming both `shop.localhost` and `example.com`.

- OpenSSL, curl, PHP (curl and streams), Node, Bun, Go, Chromium 159 and Firefox 162 accepted the allowed
  and rejected the forbidden ones. A root without constraints had the forbidden ones accepted.
- The constraint must be `localhost`. `.localhost` also rejects `https://localhost`.
- Caddy: automatic HTTPS issues `.localhost` names from its CA named `local`, so `rig`'s root must be
  that CA. Set `install_trust: false`: otherwise Caddy tries `sudo` to install a root itself.
- The admin API worked on a unix socket with mode 0600.
- Vite through the proxy, with Node and with `bun --bun run`: `public/hot` held the proxy URL, CSS updated
  without a reload, a Blade change reloaded the page, and `trustProxies` gave the app the `https` URL.
  Plain `bun run` started Vite under Node.
- Trivy read `bun.lock`.

The certificate tests were repeated with permitted DNS `rig`, `shop.rig`, `vite.billing.shop.rig` and
`rig`, with the same results in every client listed above. The clients were pointed at loopback, so this does
not test `.rig` resolution. The Caddy and Vite tests used `.localhost` names.

### 18.7 macOS (aarch64-darwin)

macOS 27.3 on an M4 Pro (14 cores), Nix 2.33.0 with the sandbox off. The Mac also ran Valet, which was left
alone. All tool versions matched Linux. For the Safari test only, the author accepted a trusted root in the login
keychain and `/etc/resolver/rig`. Both were removed afterwards.

**Repository.** `make setup` and `make check` passed. `scripts/guard-test` was not run by hand, because the
Claude Code guard refuses a command that names a protected path. It passed in CI on `macos-latest` at
`705c431`.

**Test guard.** As 18.2, including the refusals, the ZTS PHP and the no-guard control. Findings 4 and 5 were
found here and are not specific to macOS.

**Snapshot clone.** PostgreSQL, 794 MB database:

| `CREATE DATABASE ... TEMPLATE` | Snapshot | Clone |
| --- | --- | --- |
| Default strategy | 2.4 s | 2.2 to 2.5 s |
| `STRATEGY file_copy` | 0.4 to 0.5 s | 0.5 to 0.6 s |
| `file_copy` with `SET file_copy_method = clone` | 0.06 s | 0.06 to 0.07 s |

The last row uses APFS clones and needs only the session setting, so `rig` should use it on macOS. MySQL,
1,000,000 rows: dump 0.3 to 0.6 s, load 2.7 s. A new MySQL data directory had `lower_case_table_names = 2`,
so table name case behaves differently from Linux. Consider this in milestone 5.

**Nix environment.** `nix print-dev-env --json` took 1.2 to 1.4 s, reading the saved JSON under 1 ms. A profile
held PHP against `nix store delete`. `lib.mkToolchain` gave the locked store paths in a flake with another
nixpkgs, and refused a wrong `narHash`. Besides `HOME`, `TMPDIR`, `TERM` and `SHELL`, the output of a
`mkShell` environment sets the Nix compiler and Apple SDK (`CC`, `SDKROOT`, `DEVELOPER_DIR`), which `rig`
should not pass on. Apple's `git`, `clang` and `xcrun` still ran with `DEVELOPER_DIR` set.

**FrankenPHP.** PHP 8.4 with the extensions of 18.5 built in 854 s, with other spike work running at times.
All loaded under ZTS, in the CLI and in `frankenphp`. Two instances, the guard in worker mode and `--watch`
behaved as on Linux. The macOS application firewall blocked a request to the LAN address, which hides
finding 4 on a Mac with the firewall on.

**HTTPS.** The `rig` constraints of 18.6 held in Apple's verifier (`security verify-cert`, with the root as
anchor for that evaluation only), system curl and LibreSSL, OpenSSL, PHP (curl and streams), Node, Bun and Go
given the root. A root without constraints had the forbidden names accepted.

- Go ignores `SSL_CERT_FILE` on macOS, so Go programs there trust the root only through the keychain.
- Caddy, its admin API on a unix socket, and Vite through the proxy worked with `.rig` names, with `npm`,
  `bun --bun run` and `bun run`: CSS updated without a reload and a Blade change reloaded the page. Caddy was
  told `tls internal` for each site. Vite accepted the `.rig` host without `allowedHosts`. Chrome ran headless
  with certificate errors ignored for the proxy tests; its trust was tested separately, below.
- An unprivileged process may bind a port below 1024 on `0.0.0.0` but not on `127.0.0.1`, so section 10's
  forwarder is needed. Ports 80 and 443 can already be taken (here by Valet), which `doctor` should report.
- A unix socket path may be 103 bytes.

**Trust and `.rig` resolution.** With the root trusted in the login keychain (one password dialog, no sudo) and
`/etc/resolver/rig` naming a DNS server on `127.0.0.1` port 25353 (administrator rights):

- Safari and headless Chrome loaded `https://shop.rig` and refused a certificate that also named `example.com`.
  System curl and Go, given no CA file, did the same.
- The system resolver, PHP, Node, Bun and Nix's curl resolved `.rig` names to loopback. `dig` does not read
  `/etc/resolver`, so `doctor` must not use it for this check.

### 18.8 Not verified

- Firefox on macOS. The one from nixpkgs did not start headless.
- Anything run on `aarch64-linux`. Only evaluation was done.
- A resolver for `.rig` on Linux and WSL2, and how browsers treat a `.rig` address typed without `https://`.
- Trust on the Windows side of WSL2, ports 80 and 443, and installing into the System keychain or a Linux trust
  store.
