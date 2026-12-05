-- Teams share the platform; budgets are monthly token budgets.
CREATE TABLE teams (
    id                   text PRIMARY KEY,
    name                 text        NOT NULL,
    monthly_token_budget bigint      NOT NULL CHECK (monthly_token_budget >= 0),
    soft_limit_pct       int         NOT NULL DEFAULT 80 CHECK (soft_limit_pct BETWEEN 1 AND 100),
    rpm                  int         NOT NULL CHECK (rpm > 0),
    burst                int         NOT NULL DEFAULT 1 CHECK (burst > 0),
    allowed_models       text[]      NOT NULL DEFAULT '{}',
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now()
);

-- Only the SHA-256 of a key is stored; the plaintext is shown once at creation.
-- (A fast hash is fine here: keys are 128-bit random, not user-chosen passwords.)
CREATE TABLE api_keys (
    id         bigserial PRIMARY KEY,
    team_id    text        NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    key_hash   bytea       NOT NULL UNIQUE,
    key_prefix text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz
);

-- One row per request. Source of truth for billing and for rebuilding the
-- Valkey budget counters if they are lost.
CREATE TABLE usage_ledger (
    id                bigserial PRIMARY KEY,
    ts                timestamptz NOT NULL,
    request_id        text        NOT NULL,
    team_id           text        NOT NULL,
    model             text        NOT NULL,
    prompt_tokens     int         NOT NULL,
    completion_tokens int         NOT NULL,
    cached            boolean     NOT NULL,
    status            int         NOT NULL,
    latency_ms        int         NOT NULL
);
CREATE INDEX usage_ledger_team_ts ON usage_ledger (team_id, ts);
