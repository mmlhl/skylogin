CREATE TABLE IF NOT EXISTS versions (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    version         TEXT NOT NULL,              -- 语义化版本，如 "1.9.1"
    build           INTEGER NOT NULL UNIQUE,    -- 单调递增构建号（新旧判断依据）
    download_url    TEXT NOT NULL,              -- GitHub Releases 页（兜底/旧版兼容）
    direct_url      TEXT NOT NULL DEFAULT '',   -- Cloudflare R2 安装包直链
    sha256          TEXT NOT NULL DEFAULT '',   -- 安装包 SHA-256（小写 64 位十六进制）
    size            INTEGER NOT NULL DEFAULT 0, -- 安装包字节数
    attestation_url TEXT NOT NULL DEFAULT '',   -- Sigstore Build Provenance Bundle 直链
    commit_sha      TEXT NOT NULL DEFAULT '',   -- Git 提交哈希
    run_url         TEXT NOT NULL DEFAULT '',   -- GitHub Actions 构建链接
    changelog       TEXT NOT NULL DEFAULT '',   -- 更新说明（可多行）
    force           INTEGER NOT NULL DEFAULT 0, -- 1 = 低于该版本强制更新
    created_at      TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_versions_sha256 ON versions(sha256);

CREATE TABLE IF NOT EXISTS announcements (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    type       TEXT NOT NULL CHECK (type IN ('notification', 'update')),
    title      TEXT NOT NULL,
    content    TEXT NOT NULL DEFAULT '{}',   -- JSON: {author_words, fixes, updates}
    version    INTEGER NOT NULL,             -- 增量拉取游标 / 弹窗排队序号
    build_code INTEGER,                      -- update 类型：仅向 build 更旧的客户端弹出
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
