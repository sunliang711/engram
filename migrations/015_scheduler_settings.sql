-- Persistent system settings for scheduled task execution timezone (single-row persisted settings).
CREATE TABLE IF NOT EXISTS scheduler_settings (
    id TEXT PRIMARY KEY DEFAULT 'default',
    timezone TEXT NOT NULL DEFAULT 'Asia/Singapore',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (timezone IN ('UTC', 'Asia/Singapore'))
);
