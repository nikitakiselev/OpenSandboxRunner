CREATE TABLE IF NOT EXISTS sandboxes (
    id TEXT PRIMARY KEY NOT NULL,
    name TEXT UNIQUE NOT NULL,
    fingerprint TEXT NOT NULL DEFAULT '',
    config TEXT NOT NULL DEFAULT '{}',
    state TEXT NOT NULL,
    cpu INTEGER NOT NULL CHECK(cpu > 0),
    ram INTEGER NOT NULL CHECK(ram > 0),
    reserved_cpu INTEGER NOT NULL,
    reserved_ram INTEGER NOT NULL,
    reserved_disk INTEGER NOT NULL CHECK(reserved_disk > 0),
    created_at TEXT NOT NULL,
    expires_at TEXT,
    error TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS retired_ids (id TEXT PRIMARY KEY NOT NULL);

CREATE TABLE IF NOT EXISTS workspace (
    id TEXT PRIMARY KEY NOT NULL REFERENCES sandboxes ON DELETE CASCADE,
    state TEXT NOT NULL DEFAULT 'empty',
    requested_sha TEXT NOT NULL DEFAULT '',
    active_sha TEXT NOT NULL DEFAULT '',
    pending_tree TEXT NOT NULL DEFAULT '',
    phase TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL,
    error TEXT NOT NULL DEFAULT '',
    init_ok INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS operations (
    id TEXT PRIMARY KEY NOT NULL REFERENCES sandboxes ON DELETE CASCADE,
    owner TEXT NOT NULL,
    phase TEXT NOT NULL,
    incus_id TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS executions (
    id TEXT PRIMARY KEY NOT NULL,
    sandbox_id TEXT NOT NULL REFERENCES sandboxes ON DELETE CASCADE,
    state TEXT NOT NULL,
    command TEXT NOT NULL,
    incus_id TEXT NOT NULL DEFAULT '',
    exit_code INTEGER,
    truncated INTEGER NOT NULL DEFAULT 0,
    started_at TEXT NOT NULL,
    finished_at TEXT
);

CREATE TABLE IF NOT EXISTS chunks (
    exec_id TEXT NOT NULL REFERENCES executions ON DELETE CASCADE,
    cursor INTEGER NOT NULL,
    stream TEXT NOT NULL,
    data BLOB NOT NULL,
    PRIMARY KEY (exec_id, cursor)
);

CREATE TABLE IF NOT EXISTS ports (
    id TEXT PRIMARY KEY NOT NULL,
    sandbox_id TEXT NOT NULL REFERENCES sandboxes ON DELETE CASCADE,
    name TEXT,
    address TEXT NOT NULL,
    protocol TEXT NOT NULL,
    host_port INTEGER NOT NULL,
    dynamic INTEGER NOT NULL DEFAULT 0,
    port INTEGER NOT NULL,
    state TEXT NOT NULL,
    UNIQUE (address, protocol, host_port),
    UNIQUE (sandbox_id, name)
);
