-- V2 write-path schema (plan 3.4/3.5). V1 tables remain untouched for the
-- parallel-run period; V2 tables carry the agg2_/…_v2 names until the
-- Phase 3.23 cleanup swaps them in.

-- The event fact: typed dimensions, unix-micro timestamps, append-oriented.
-- NOTE: intentionally NOT range-partitioned despite plan 3.4: a partitioned
-- table cannot enforce GLOBAL UNIQUE(site_id, event_id) (the partition key
-- would have to be in the constraint), and that uniqueness IS the
-- idempotency boundary. Partitioning moves to the 3.16/3.23 decision point
-- (partition + separate gate table, or BRIN-only retention deletes).
CREATE TABLE IF NOT EXISTS events_v2 (
    site_id     TEXT   NOT NULL,
    event_id    TEXT   NOT NULL,
    name        TEXT   NOT NULL,              -- 'pageview' | custom event name
    host        TEXT   NOT NULL,
    path        TEXT   NOT NULL,
    title       TEXT,
    ref_host    TEXT,
    source      TEXT   NOT NULL,              -- direct|organic|social|referral|campaign
    medium      TEXT   NOT NULL,
    campaign    TEXT,
    country     TEXT,                         -- NULL when no GeoIP loaded
    os          TEXT   NOT NULL,
    browser     TEXT   NOT NULL,
    device      TEXT   NOT NULL,              -- desktop|mobile|tablet|other
    visitor     TEXT   NOT NULL,              -- visitor identity (cookieless hash in prod)
    session     TEXT   NOT NULL,              -- server-side session id
    props       JSONB,                        -- allowlisted custom properties
    occurred_at BIGINT NOT NULL,              -- unix micro
    received_at BIGINT NOT NULL,
    schema_ver  INT    NOT NULL DEFAULT 2,
    PRIMARY KEY (site_id, event_id)           -- the idempotency gate index
);

-- 3.5 index strategy: dedup + the two proven dashboard access paths.
-- BRIN vs B-tree on occurred_at is decided by the 3.5 benchmark; both are
-- created now so the benchmark can compare them in place.
CREATE INDEX IF NOT EXISTS idx_events_v2_site_time ON events_v2 (site_id, occurred_at);
CREATE INDEX IF NOT EXISTS idx_events_v2_brin_time ON events_v2 USING brin (occurred_at);
CREATE INDEX IF NOT EXISTS idx_events_v2_session ON events_v2 (site_id, session);

CREATE TABLE IF NOT EXISTS sessions_v2 (
    site_id    TEXT    NOT NULL,
    session_id TEXT    NOT NULL,
    visitor    TEXT    NOT NULL,
    started_at BIGINT  NOT NULL,              -- unix micro
    ended_at   BIGINT  NOT NULL,
    events     INT     NOT NULL DEFAULT 1,
    entry_path TEXT    NOT NULL,
    exit_path  TEXT    NOT NULL,
    is_bounce  BOOLEAN NOT NULL DEFAULT TRUE,
    PRIMARY KEY (site_id, session_id)
);
CREATE INDEX IF NOT EXISTS idx_sessions_v2_started ON sessions_v2 (site_id, started_at);

-- Aggregate tier: five dimensions x two grains. Counters are additive
-- integers; unique visitors live in a mergeable HyperLogLog sketch
-- (internal/sketch, ~3 KB) so any range query unions sketches instead of
-- summing non-additive scalars.
CREATE TABLE IF NOT EXISTS agg2_site_hourly (
    site_id      TEXT   NOT NULL,
    hour         BIGINT NOT NULL,             -- hour bucket, unix micro
    views        BIGINT NOT NULL DEFAULT 0,
    events       BIGINT NOT NULL DEFAULT 0,
    sessions     BIGINT NOT NULL DEFAULT 0,   -- session starts
    bounces      BIGINT NOT NULL DEFAULT 0,
    duration_us  BIGINT NOT NULL DEFAULT 0,
    visitors_hll BYTEA  NOT NULL,
    PRIMARY KEY (site_id, hour)
);

CREATE TABLE IF NOT EXISTS agg2_site_daily (
    site_id      TEXT   NOT NULL,
    day          BIGINT NOT NULL,
    views        BIGINT NOT NULL DEFAULT 0,
    events       BIGINT NOT NULL DEFAULT 0,
    sessions     BIGINT NOT NULL DEFAULT 0,
    bounces      BIGINT NOT NULL DEFAULT 0,
    duration_us  BIGINT NOT NULL DEFAULT 0,
    visitors_hll BYTEA  NOT NULL,
    PRIMARY KEY (site_id, day)
);

CREATE TABLE IF NOT EXISTS agg2_pages_hourly (
    site_id      TEXT   NOT NULL,
    hour         BIGINT NOT NULL,
    path         TEXT   NOT NULL,
    views        BIGINT NOT NULL DEFAULT 0,
    events       BIGINT NOT NULL DEFAULT 0,
    visitors_hll BYTEA  NOT NULL,
    PRIMARY KEY (site_id, hour, path)
);
CREATE TABLE IF NOT EXISTS agg2_pages_daily (LIKE agg2_pages_hourly INCLUDING DEFAULTS);
ALTER TABLE agg2_pages_daily RENAME COLUMN hour TO day;
ALTER TABLE agg2_pages_daily ADD PRIMARY KEY (site_id, day, path);

CREATE TABLE IF NOT EXISTS agg2_sources_hourly (
    site_id      TEXT   NOT NULL,
    hour         BIGINT NOT NULL,
    source       TEXT   NOT NULL,
    medium       TEXT   NOT NULL,
    campaign     TEXT,
    views        BIGINT NOT NULL DEFAULT 0,
    events       BIGINT NOT NULL DEFAULT 0,
    visitors_hll BYTEA  NOT NULL,
    PRIMARY KEY (site_id, hour, source, medium, campaign)
);
CREATE TABLE IF NOT EXISTS agg2_sources_daily (LIKE agg2_sources_hourly INCLUDING DEFAULTS);
ALTER TABLE agg2_sources_daily RENAME COLUMN hour TO day;
ALTER TABLE agg2_sources_daily ADD PRIMARY KEY (site_id, day, source, medium, campaign);

CREATE TABLE IF NOT EXISTS agg2_geo_hourly (
    site_id      TEXT   NOT NULL,
    hour         BIGINT NOT NULL,
    country      TEXT   NOT NULL,
    views        BIGINT NOT NULL DEFAULT 0,
    events       BIGINT NOT NULL DEFAULT 0,
    visitors_hll BYTEA  NOT NULL,
    PRIMARY KEY (site_id, hour, country)
);
CREATE TABLE IF NOT EXISTS agg2_geo_daily (LIKE agg2_geo_hourly INCLUDING DEFAULTS);
ALTER TABLE agg2_geo_daily RENAME COLUMN hour TO day;
ALTER TABLE agg2_geo_daily ADD PRIMARY KEY (site_id, day, country);

CREATE TABLE IF NOT EXISTS agg2_devices_hourly (
    site_id      TEXT   NOT NULL,
    hour         BIGINT NOT NULL,
    browser      TEXT   NOT NULL,
    os           TEXT   NOT NULL,
    device       TEXT   NOT NULL,
    views        BIGINT NOT NULL DEFAULT 0,
    events       BIGINT NOT NULL DEFAULT 0,
    visitors_hll BYTEA  NOT NULL,
    PRIMARY KEY (site_id, hour, browser, os, device)
);
CREATE TABLE IF NOT EXISTS agg2_devices_daily (LIKE agg2_devices_hourly INCLUDING DEFAULTS);
ALTER TABLE agg2_devices_daily RENAME COLUMN hour TO day;
ALTER TABLE agg2_devices_daily ADD PRIMARY KEY (site_id, day, browser, os, device);

-- Public read-only dashboard sharing (plan 3.4 / share_tokens).
CREATE TABLE IF NOT EXISTS share_tokens (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    site_id    UUID NOT NULL REFERENCES sites(id),
    token_hash TEXT NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    revoked_at TIMESTAMPTZ
);

-- Per-site settings used by the V2 pipeline.
ALTER TABLE sites ADD COLUMN IF NOT EXISTS timezone TEXT NOT NULL DEFAULT 'UTC';
ALTER TABLE sites ADD COLUMN IF NOT EXISTS bot_filter_enabled BOOLEAN NOT NULL DEFAULT FALSE;
