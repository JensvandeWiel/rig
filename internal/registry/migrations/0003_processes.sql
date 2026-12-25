CREATE TABLE processes (
    instance TEXT    NOT NULL,
    name     TEXT    NOT NULL,
    pgid     INTEGER NOT NULL,
    boot     TEXT    NOT NULL,
    start    TEXT    NOT NULL,
    session  INTEGER NOT NULL,
    PRIMARY KEY (instance, name)
);
