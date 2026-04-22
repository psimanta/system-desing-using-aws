-- Runs once, via the postgres image's /docker-entrypoint-initdb.d mechanism,
-- during first-time initdb of the master container. Creates the replication
-- role that both standbys use to open their WAL streams.
CREATE USER replicator WITH LOGIN REPLICATION PASSWORD 'replicator-pass';
