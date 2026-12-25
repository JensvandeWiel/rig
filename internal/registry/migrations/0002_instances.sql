CREATE TABLE records (
    id      TEXT PRIMARY KEY,
    project TEXT NOT NULL,
    name    TEXT NOT NULL,
    root    TEXT NOT NULL
);

CREATE UNIQUE INDEX project_names ON records (name) WHERE project = '';

CREATE TABLE ports (
    port  INTEGER PRIMARY KEY,
    owner TEXT NOT NULL,
    name  TEXT NOT NULL,
    UNIQUE (owner, name)
);

CREATE TABLE secrets (
    owner TEXT NOT NULL,
    name  TEXT NOT NULL,
    value TEXT NOT NULL,
    PRIMARY KEY (owner, name)
);
