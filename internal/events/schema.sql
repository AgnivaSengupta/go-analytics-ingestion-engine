-- Column order must match the AppendRow call in store.go.
CREATE TABLE IF NOT EXISTS events (
    site_id  VARCHAR   NOT NULL,
    event_id VARCHAR   NOT NULL,
    ts       TIMESTAMP NOT NULL,
    name     VARCHAR   NOT NULL, -- 'pageview' or a custom event name
    host     VARCHAR,
    path     VARCHAR,
    title    VARCHAR,
    ref_host VARCHAR,
    source   VARCHAR,
    medium   VARCHAR,
    campaign VARCHAR,
    country  VARCHAR,
    os       VARCHAR,
    browser  VARCHAR,
    device   VARCHAR,
    visitor  VARCHAR   NOT NULL,
    session  VARCHAR   NOT NULL,
    props    VARCHAR
);
