-- JobLens 元数据库 DDL，原样移植自 legacy Python：
--   backend/db/monitor_db.py（4 表）、backend/auth/state.py（3 表）、backend/auth/passwd.py（3 表）。
-- 与 Python 的两处字符级差异（语义等价）：
--   1. job_monitor_records 建表直接包含迁移列 cluster_name / user_groups
--      （Python 建表含 cluster_name，user_groups 靠 ALTER 补列；新建库需一次到位，
--       旧库缺列时由 store.migrateRecordColumns 补齐，与 Python 行为一致）。
--   2. user_groups 的默认值写作 ''（Python 写 ""，SQLite 将无法作标识符解释的
--      双引号串按字符串回退处理，二者等价；单引号无歧义）。
-- note / archived 是本应用扩展列，旧库由 migrateRecordColumns 补齐。

CREATE TABLE IF NOT EXISTS job_monitor_records (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    owner TEXT NOT NULL,
    jobId TEXT NOT NULL,
    cluster_name TEXT,
    nodeIp TEXT,
    startTime TEXT,
    monitorStartTime TEXT,
    created_at TIMESTAMP DEFAULT (datetime('now', 'localtime')),
    user_groups TEXT DEFAULT '',
    note TEXT NOT NULL DEFAULT '',
    archived INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_username ON job_monitor_records(owner);

CREATE INDEX IF NOT EXISTS idx_owner_jobid_cluster ON job_monitor_records(owner, jobId, cluster_name);

-- 仅权威调度器观测写入，不从普通监控记录回填授权。
CREATE TABLE IF NOT EXISTS job_ownership_grants (
    cluster_name TEXT NOT NULL,
    tag TEXT NOT NULL,
    job_id TEXT NOT NULL,
    owner TEXT NOT NULL,
    submitted_at TEXT NOT NULL,
    verified_until TEXT NOT NULL,
    PRIMARY KEY (cluster_name, tag, job_id)
);

CREATE TABLE IF NOT EXISTS joblens_dashboards (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    uid TEXT NOT NULL UNIQUE,
    title TEXT NOT NULL,
    config TEXT NOT NULL,
    owner TEXT NOT NULL DEFAULT '',
    is_public INTEGER NOT NULL DEFAULT 0,
    version INTEGER NOT NULL DEFAULT 1,
    created_at TEXT DEFAULT (datetime('now', 'localtime')),
    updated_at TEXT
);

CREATE TABLE IF NOT EXISTS share_tokens (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    token TEXT NOT NULL UNIQUE,
    cluster_name TEXT NOT NULL,
    job_id TEXT NOT NULL,
    user_groups TEXT NOT NULL DEFAULT '[]',
    created_by TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    revoked INTEGER NOT NULL DEFAULT 0,
    access_count INTEGER NOT NULL DEFAULT 0,
    last_accessed_at TEXT
);

CREATE TABLE IF NOT EXISTS agent_tokens (
    username TEXT PRIMARY KEY,
    token TEXT NOT NULL UNIQUE,
    user_groups TEXT NOT NULL DEFAULT '[]',
    is_admin INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    revoked INTEGER NOT NULL DEFAULT 0,
    last_used_at TEXT
);

CREATE TABLE IF NOT EXISTS joblens_sessions (
    session_id   TEXT PRIMARY KEY,
    user_json    TEXT NOT NULL,
    csrf_token   TEXT NOT NULL,
    expires_at   REAL NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_sessions_expires
ON joblens_sessions(expires_at);

CREATE TABLE IF NOT EXISTS joblens_login_states (
    state        TEXT PRIMARY KEY,
    next_path    TEXT NOT NULL,
    expires_at   REAL NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_login_states_expires
ON joblens_login_states(expires_at);

CREATE TABLE IF NOT EXISTS joblens_oidc_states (
    state         TEXT PRIMARY KEY,
    code_verifier TEXT NOT NULL,
    nonce         TEXT NOT NULL,
    next_path     TEXT NOT NULL,
    expires_at    REAL NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_oidc_states_expires
ON joblens_oidc_states(expires_at);

CREATE TABLE IF NOT EXISTS auth_users (
    username      TEXT PRIMARY KEY,
    password_hash TEXT NOT NULL,
    permissions   TEXT NOT NULL,
    created_at    REAL NOT NULL,
    updated_at    REAL NOT NULL
);

CREATE TABLE IF NOT EXISTS auth_access_codes (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    code_hash       TEXT NOT NULL UNIQUE,
    label           TEXT NOT NULL DEFAULT '',
    permissions     TEXT NOT NULL,
    linked_username TEXT,
    created_by      TEXT NOT NULL,
    created_at      REAL NOT NULL,
    expires_at      REAL,
    revoked         INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS auth_login_throttle (
    key          TEXT PRIMARY KEY,
    fails        INTEGER NOT NULL DEFAULT 0,
    locked_until REAL
);

-- 管理员批次及逐节点结果检查点；幂等键按操作者隔离。
CREATE TABLE IF NOT EXISTS admin_batches (
    id TEXT PRIMARY KEY,
    actor TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    cluster_name TEXT NOT NULL,
    status TEXT NOT NULL,
    payload TEXT NOT NULL CHECK (json_valid(payload)),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (actor, idempotency_key)
);

CREATE INDEX IF NOT EXISTS idx_admin_batches_created
ON admin_batches(created_at DESC, id DESC);
