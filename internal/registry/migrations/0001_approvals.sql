CREATE TABLE approvals (
    project_id  TEXT    NOT NULL,
    hash        TEXT    NOT NULL,
    config      BLOB    NOT NULL,
    lock        BLOB    NOT NULL,
    approved_at INTEGER NOT NULL,
    PRIMARY KEY (project_id, hash)
);

CREATE TABLE envrc (
    project_id TEXT NOT NULL,
    hash       TEXT NOT NULL,
    PRIMARY KEY (project_id, hash)
);
