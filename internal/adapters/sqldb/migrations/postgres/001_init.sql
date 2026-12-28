CREATE TABLE IF NOT EXISTS codebases (
    name VARCHAR(31) NOT NULL PRIMARY KEY,
    image VARCHAR(255) NOT NULL,
    port INT NOT NULL,
    docroot VARCHAR(255) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS sites (
    name VARCHAR(31) NOT NULL PRIMARY KEY,
    codebase VARCHAR(31) NOT NULL
    REFERENCES codebases (name) ON DELETE RESTRICT,
    status VARCHAR(16) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- is_primary is a 0/1 SMALLINT, as in MariaDB, so the drop-in's
-- "is_primary = 1" works on both.
CREATE TABLE IF NOT EXISTS domains (
    host VARCHAR(255) NOT NULL PRIMARY KEY,
    site VARCHAR(31) NOT NULL REFERENCES sites (name) ON DELETE CASCADE,
    is_primary SMALLINT NOT NULL DEFAULT 0
);
