# PostgreSQL 16 Replication — Local Docker Test Stack

Minimal Docker Compose setup that reproduces the master/replica streaming
replication from the manual, without any AWS/Pulumi/VPC machinery.

Three `postgres:16` containers on a bridge network:

- `master` — accepts writes
- `replica-0`, `replica-1` — read-only standbys, each consuming WAL via its
  own replication slot (`replica0`, `replica1`)

## Ports & credentials

| Container  | Host port |
| ---------- | --------- |
| master     | 5432      |
| replica-0  | 5433      |
| replica-1  | 5434      |

- Superuser: `postgres` / `postgres`
- Replication user: `replicator` / `replicator-pass`

## Bring it up

    docker compose up -d

Replicas block on the master's healthcheck, then run `pg_basebackup` on their
first boot only. Subsequent restarts skip the base backup.

## Verify replication is streaming

On the master — you should see two rows in `streaming` state:

    docker exec -it pg-master psql -U postgres -c \
      "SELECT client_addr, state, sent_lsn, replay_lsn FROM pg_stat_replication;"

On a replica — must return `t`, and the lag should be tiny:

    docker exec -it pg-replica-0 psql -U postgres -c "SELECT pg_is_in_recovery();"
    docker exec -it pg-replica-0 psql -U postgres -c \
      "SELECT now() - pg_last_xact_replay_timestamp() AS replication_lag;"

## End-to-end data integrity test

On the master:

    docker exec -i pg-master psql -U postgres <<'SQL'
    CREATE DATABASE test_db;
    \c test_db
    CREATE TABLE t (id int, payload text);
    INSERT INTO t VALUES (1, 'hello from master');
    SQL

On a replica (note `\c test_db` — the session defaults to `postgres`):

    docker exec -i pg-replica-0 psql -U postgres <<'SQL'
    \c test_db
    SELECT * FROM t;
    SQL

Writes against a replica fail with `cannot execute INSERT in a read-only
transaction` — confirming it really is a standby.

## Tear it down

    docker compose down         # keeps data volumes
    docker compose down -v      # wipes volumes; next `up` re-runs pg_basebackup
