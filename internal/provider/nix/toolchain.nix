# Turns rig's neutral tool list into nixpkgs packages. The list is data, never
# code: names and versions only select attributes.
{ pkgs, tools }:
let
  inherit (pkgs) lib;

  # The series of a version as nixpkgs spells it: the first n parts, joined.
  series = n: version: lib.concatStrings (lib.take n (lib.splitString "." version));

  attr =
    set: name: what:
    set.${name} or (throw "rig: the locked nixpkgs has no ${what}");

  plain = package: {
    inherit package;
    inherit (package) version;
  };

  byName = lib.listToAttrs (map (tool: lib.nameValuePair tool.name tool) tools);

  # FrankenPHP embeds a thread-safe PHP of its own build, which the CLI and
  # Composer then use too, with the same extensions.
  frankenphp = pkgs.frankenphp.override { php = configured; };
  php = if byName ? frankenphp then frankenphp.php else configured;

  configured =
    let
      tool = byName.php;
      base = attr pkgs "php${series 2 tool.version}" "PHP ${tool.version}";
      wanted = tool.extensions or [ ];
    in
    base.withExtensions (
      { enabled, all }:
      lib.unique (enabled ++ map (name: attr all name "PHP extension ${name}") wanted)
    );

  # phpdbg runs no auto_prepend_file, so rig's guard could not keep a test run
  # in it away from development data. It is left out, without compiling PHP.
  #
  # Xdebug comes along but is not loaded: `rig php xdebug on` loads it from
  # here for one checkout, without another lock.
  adjusted = package: {
    inherit (package) version;
    package = pkgs.symlinkJoin {
      inherit (package) name;
      paths = [ package ];
      postBuild = ''
        rm $out/bin/phpdbg
        ln -s ${package.extensions.xdebug}/lib/php/extensions/xdebug.so $out/lib/rig-xdebug.so
      '';
    };
  };

  # These come with the server and need no package.
  contrib = [
    "bloom"
    "btree_gin"
    "btree_gist"
    "citext"
    "cube"
    "earthdistance"
    "fuzzystrmatch"
    "hstore"
    "intarray"
    "isn"
    "ltree"
    "pg_stat_statements"
    "pg_trgm"
    "pgcrypto"
    "tablefunc"
    "unaccent"
    "uuid-ossp"
  ];

  # Extensions whose package has another name.
  aliases = {
    vector = "pgvector";
  };

  postgres =
    tool:
    let
      base = attr pkgs "postgresql_${series 1 tool.version}" "PostgreSQL ${tool.version}";
      added = lib.filter (name: !lib.elem name contrib) (tool.extensions or [ ]);
      find = set: name: attr set (aliases.${name} or name) "PostgreSQL extension ${name}";
    in
    {
      inherit (base) version;
      package = if added == [ ] then base else base.withPackages (set: map (find set) added);
    };

  build = {
    php = _: adjusted php;
    frankenphp = _: plain frankenphp;
    composer = _: plain php.packages.composer;
    node = tool: plain (attr pkgs "nodejs_${series 1 tool.version}" "Node ${tool.version}");
    bun = _: plain pkgs.bun;
    pnpm = tool: plain (attr pkgs "pnpm_${series 1 tool.version}" "pnpm ${tool.version}");
    yarn = tool: plain (if series 1 tool.version == "1" then pkgs.yarn else pkgs.yarn-berry);
    inherit postgres;
    mysql = tool: plain (attr pkgs "mysql${series 2 tool.version}" "MySQL ${tool.version}");
    valkey = _: plain pkgs.valkey;
  };
in
lib.mapAttrs (name: tool: (attr build name "tool ${name}") tool) byName
