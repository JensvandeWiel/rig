-- A process is told by a token in its environment, no longer by its session.
-- The table only holds what runs, so nothing in it is worth keeping.
DROP TABLE processes;

CREATE TABLE processes (
    instance TEXT    NOT NULL,
    name     TEXT    NOT NULL,
    pgid     INTEGER NOT NULL,
    boot     TEXT    NOT NULL,
    start    TEXT    NOT NULL,
    token    TEXT    NOT NULL,
    PRIMARY KEY (instance, name)
);
