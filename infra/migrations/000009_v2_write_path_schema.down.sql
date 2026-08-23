ALTER TABLE sites DROP COLUMN IF EXISTS bot_filter_enabled;
ALTER TABLE sites DROP COLUMN IF EXISTS timezone;

DROP TABLE IF EXISTS share_tokens;
DROP TABLE IF EXISTS agg2_devices_daily;
DROP TABLE IF EXISTS agg2_devices_hourly;
DROP TABLE IF EXISTS agg2_geo_daily;
DROP TABLE IF EXISTS agg2_geo_hourly;
DROP TABLE IF EXISTS agg2_sources_daily;
DROP TABLE IF EXISTS agg2_sources_hourly;
DROP TABLE IF EXISTS agg2_pages_daily;
DROP TABLE IF EXISTS agg2_pages_hourly;
DROP TABLE IF EXISTS agg2_site_daily;
DROP TABLE IF EXISTS agg2_site_hourly;
DROP TABLE IF EXISTS sessions_v2;
DROP TABLE IF EXISTS events_v2;
