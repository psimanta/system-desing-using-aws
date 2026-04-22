# PostgreSQL Streaming Replication — Learning Notes

## Architecture

```
              writes
  Client ──────────► [pg-master :5432]
                         │
                   WAL stream (slot: replica0)
                         ├──────────► [pg-replica-0 :5433]  (read-only)
                         │
                   WAL stream (slot: replica1)
                         └──────────► [pg-replica-1 :5434]  (read-only)
```

Three `postgres:16` containers on a Docker bridge network:

- **master** — the single primary that accepts writes.
- **replica-0**, **replica-1** — read-only hot standbys that stay in sync via
  WAL streaming, each with its own replication slot.

---

## File-by-file breakdown

### `docker-compose.yml`

Defines the three services:

- **master** — Primary Postgres instance. Key flags:
  - `wal_level=replica` — includes enough detail in WAL for standbys to
    reconstruct data.
  - `max_wal_senders=10` — up to 10 concurrent WAL streaming connections.
  - `max_replication_slots=10` — up to 10 named replication slots (prevents
    WAL cleanup before replicas consume it).
  - `wal_keep_size=1GB` — belt-and-suspenders: retains at least 1 GB of WAL
    segments even if a slot is accidentally dropped.
  - A healthcheck (`pg_isready`) gates the replicas so they don't start before
    the master is ready.

- **replica-0 / replica-1** — Identical standby definitions. Each gets its own
  replication slot name (`replica0`, `replica1`) via `REPLICA_SLOT_NAME`, and
  uses a custom `replica-entrypoint.sh`.

### `init-master.sql`

Runs once on the master's first boot (via `/docker-entrypoint-initdb.d`).
Creates the `replicator` role:

```sql
CREATE USER replicator WITH LOGIN REPLICATION PASSWORD 'replicator-pass';
```

The `REPLICATION` privilege is a special Postgres role attribute that allows
this user to connect in replication mode (open a WAL stream), but doesn't
grant access to regular databases.

### `pg_hba.master.conf`

Custom host-based authentication for the master. The critical line:

```
host    replication     replicator      all     md5
```

Allows the `replicator` user to make replication-type connections from any IP,
authenticated via password. Without this, replica connection attempts would be
rejected even though the role exists.

### `replica-entrypoint.sh`

Bootstrap script for each replica. Three phases:

1. **`.pgpass` setup** — stores the replicator password so the WAL receiver
   can silently re-authenticate after restarts (since `pg_basebackup -R`
   doesn't embed the password in `primary_conninfo`).

2. **First-boot `pg_basebackup`** — if `PGDATA` is empty, waits for the
   master, then copies the full data directory with:
   - `--write-recovery-conf` — writes `standby.signal` and `primary_conninfo`
     so Postgres starts as a standby.
   - `--wal-method=stream` — streams WAL in parallel for a consistent snapshot.
   - `--create-slot` / `--slot` — creates a named replication slot on the
     master.

3. **Starts Postgres** — hands off to `gosu postgres postgres`, which starts
   in standby mode. On subsequent restarts, step 2 is skipped (data already
   exists).

---

## The `replicator` role

The replicator is not a service or container — it's a PostgreSQL role that acts
as the shared credential replicas use to stream WAL from the master. It appears
in three places:

| Where                    | What it does                                                |
| ------------------------ | ----------------------------------------------------------- |
| `init-master.sql`        | Creates the role with `LOGIN REPLICATION` privileges        |
| `pg_hba.master.conf`     | Allows the role through the master's auth firewall          |
| `replica-entrypoint.sh`  | Used by replicas for `pg_basebackup` and ongoing WAL auth   |

The password (`replicator-pass`) is set in `init-master.sql` and passed to
replicas via the `REPLICATOR_PASSWORD` env var in `docker-compose.yml`.

---

## How replicas learn about new writes

Replicas don't poll for changes. The master **pushes** WAL records to each
replica over a persistent TCP connection in real time.

### Step by step

**1. A write happens on the master**

When you run an `INSERT`, `UPDATE`, `DELETE`, or DDL, Postgres writes a **WAL
record** — a compact, sequential log entry describing the change — to WAL
segment files on disk. This is the same mechanism Postgres uses for crash
recovery.

**2. The WAL sender ships it to replicas**

The master runs a background process called a **WAL sender** (`walsender`) for
each connected replica. As soon as new WAL is written, the WAL sender streams
those bytes over the open TCP connection to the replica.

```
wal_level=replica        →  include enough detail for standbys
max_wal_senders=10       →  allow up to 10 streaming connections
```

**3. The WAL receiver accepts and replays it**

Each replica runs a **WAL receiver** (`walreceiver`) that maintains the
persistent connection and writes incoming WAL to the replica's own WAL files.
A separate startup/recovery process then **replays** those records against the
local data files, applying the same changes.

This connection was established by `pg_basebackup --write-recovery-conf`, which
wrote `primary_conninfo` (containing `host=master user=replicator`) and a
`standby.signal` file into the data directory.

**4. Replication slots guarantee nothing is lost**

Each replica has a named replication slot on the master (`replica0`, `replica1`).
The slot tracks exactly how far each replica has consumed. Even if a replica
goes down for hours, the master **will not delete WAL segments** that the slot
says haven't been consumed yet.

### The flow visualized

```
 Client: INSERT INTO t VALUES (1, 'hello')
                │
                ▼
      ┌──── Master ────┐
      │  1. Write WAL   │
      │  2. Flush disk   │
      │                  │
      │  walsender-0 ───────► replica-0: walreceiver → replay WAL → data updated
      │  walsender-1 ───────► replica-1: walreceiver → replay WAL → data updated
      └──────────────────┘
           (push, not pull)
```

There is **no application-level logic** in this codebase that propagates data.
All of it is handled by Postgres internals — `walsender` on the master side
and `walreceiver` on the replica side. The codebase only *configures* the right
conditions for this built-in mechanism to work.

---

## Key design decisions

| Decision              | Why                                                                      |
| --------------------- | ------------------------------------------------------------------------ |
| Replication slots     | Master retains WAL until each replica has consumed it — no data loss     |
| `.pgpass` file        | Postgres-recommended approach for non-interactive password auth          |
| `gosu postgres`       | Drops from root to the `postgres` user for proper privilege separation   |
| `wal_keep_size=1GB`   | Safety net on top of slots, in case a slot is accidentally dropped       |
| Separate HBA file     | Keeps it outside PGDATA to avoid bind-mount permission problems          |

---

## Deploying on AWS — approaches compared

This Docker Compose setup is great for learning, but moving to AWS introduces
a choice: how much of the replication stack do you want to manage yourself?

### Option 1: AWS RDS — Managed replication

The simplest path. RDS handles replication out of the box:

- Create an RDS PostgreSQL instance (the primary).
- Click "Create read replica" (or one API call).
- AWS handles WAL streaming, failover, backups, patching — everything.

No Pulumi, Terraform, or scripts required. The `pg_hba.conf`,
`init-master.sql`, `replica-entrypoint.sh` — all abstracted away. You never
touch WAL settings, replication slots, or `pg_basebackup`.

**Downside:** less control over `wal_level`, custom HBA rules, replication
slot tuning, etc.

### Option 2: EC2 + manual setup (what this project models)

Provision EC2 instances, install PostgreSQL, apply the same configs from this
repo. This is where **IaC tools become useful** — not for replication itself,
but for infrastructure provisioning:

| IaC automates                   | IaC does NOT automate              |
| ------------------------------- | ---------------------------------- |
| VPC, subnets, security groups   | PostgreSQL config (`wal_level` …)  |
| EC2 instances / ECS tasks       | `pg_basebackup` on replicas        |
| EBS volumes for data            | Replication slot creation          |
| IAM roles, DNS records          | `.pgpass`, HBA rules               |

For the Postgres-level setup (the stuff in the shell scripts), pair IaC with
a provisioner:

- **User data / cloud-init** — bash scripts on first boot (basically
  `replica-entrypoint.sh` adapted for EC2).
- **Ansible** — SSH into instances and configure everything.
- **Packer** — pre-bake an AMI with Postgres configured so instances launch
  ready.

### Option 3: ECS/EKS + containers (closest to this project)

Push the existing Docker images to ECR and run them on ECS (Fargate/EC2) or
EKS (Kubernetes). Pulumi/Terraform provisions the cluster, task definitions,
and networking. The containers run the same `replica-entrypoint.sh` logic.

### Summary

| Approach           | IaC needed?            | You manage replication? | Complexity |
| ------------------ | ---------------------- | ----------------------- | ---------- |
| RDS + read replica | Optional (nice to have)| No — AWS does it        | Low        |
| EC2 + scripts      | Yes (recommended)      | Yes — full control      | High       |
| ECS/EKS + Docker   | Yes (required)         | Yes — same as this repo | Medium     |

**For learning replication internals**, go with EC2 or ECS and use
Pulumi/Terraform for the infrastructure bits. The replication setup is always
Postgres config + shell scripts — no IaC tool handles that part.

**For production**, RDS is the pragmatic choice. One API call, done.
