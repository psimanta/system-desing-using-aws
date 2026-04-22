#!/bin/bash
set -e

PGDATA="${PGDATA:-/var/lib/postgresql/data}"
PG_HOME="/var/lib/postgresql"

mkdir -p "$PGDATA"
chown postgres:postgres "$PGDATA"
chmod 0700 "$PGDATA"

# .pgpass lets the walreceiver reconnect to master after every restart,
# since pg_basebackup -R does not embed the password into primary_conninfo.
cat > "$PG_HOME/.pgpass" <<EOF
master:5432:replication:replicator:$REPLICATOR_PASSWORD
master:5432:*:replicator:$REPLICATOR_PASSWORD
EOF
chown postgres:postgres "$PG_HOME/.pgpass"
chmod 0600 "$PG_HOME/.pgpass"

if [ ! -s "$PGDATA/PG_VERSION" ]; then
  echo "[replica-entrypoint] PGDATA is empty; running pg_basebackup from master..."

  until PGPASSWORD="$REPLICATOR_PASSWORD" gosu postgres \
        psql -h master -p 5432 -U replicator -d postgres -c '\q' 2>/dev/null; do
    echo "[replica-entrypoint] waiting for master to accept replicator auth..."
    sleep 2
  done

  PGPASSWORD="$REPLICATOR_PASSWORD" gosu postgres pg_basebackup \
    --host=master \
    --port=5432 \
    --username=replicator \
    --pgdata="$PGDATA" \
    --write-recovery-conf \
    --wal-method=stream \
    --create-slot \
    --slot="$REPLICA_SLOT_NAME" \
    --progress \
    --verbose

  echo "[replica-entrypoint] pg_basebackup complete"
fi

echo "[replica-entrypoint] starting postgres..."
exec gosu postgres "$@"
