# Several databases in one monitor

A PostgreSQL server holds several databases, and a pgwatch source reads one.
With one monitor for each database, a server with three databases has three
collector pods, each of which collects the metrics of the whole server again.
[`spec.additionalDatabases`](crd-reference.md#specadditionaldatabases) lets one
monitor, and one pod, read them all: the database of `spec.database` with the
metrics of the server, and each additional one with what differs between
databases.

```yaml
apiVersion: pgpilot.io/v1
kind: PgpilotMonitor
metadata:
  name: pg1
  namespace: team-db
spec:
  database:
    host: pg1.db.svc
    database: postgres
    credentialsSecret: {name: pgwatch-creds}
  metrics:
    preset: exhaustive_no_python       # the server, and the database postgres
  additionalDatabases:
    - name: app-a                      # series: dbname="pg1_app-a"
      database: application_a
      metrics:
        builtin:
          - {name: table_stats, interval: 5m}
          - {name: index_stats, interval: 15m}
    - name: app-b
      database: application_b
      metrics:
        builtin:
          - {name: table_stats, interval: 10m}
  connections:
    maxPerDatabase: 2
  rollout:
    strategy: Recreate
  sinks:
    prometheus: {enabled: true}
```

## When it fits, and when another monitor does

One monitor for several databases fits where they are databases of one
server, read as one role. Host, port, `sslmode`, certificates and credentials
are those of `spec.database` for all of them.

Use a monitor of its own for

- a database on another server, or one that is read as another role;
- a database whose collection must not stop when another one is changed:
  adding, changing or removing a database replaces the one pod, and with it
  the collection from all of them;
- a database that belongs to another team: whoever may write the monitor
  decides what is run in every database it lists (see
  [security.md](security.md)).

## Before a database is added

On the server, for every additional database:

- The monitoring role may connect: `GRANT CONNECT ON DATABASE ... TO ...`
  where `PUBLIC` does not have it, and a line in `pg_hba.conf` that matches
  the database. `pg_monitor` is a role of the server and holds in every
  database.
- What a metric reads is there. An extension is created in a database, not
  on the server: `stat_statements` in an additional database needs
  `CREATE EXTENSION pg_stat_statements` in that database.
- The role has room for the sessions: see [connections](#connections).

A database that cannot be reached does not stop the others; it shows as
`pgwatch_instance_up{dbname="<monitor>_<name>"} 0`. See
[troubleshooting](troubleshooting.md#one-database-of-a-monitor-is-missing-or-stale).

## What to collect where

`spec.metrics` belongs to `spec.database`: its preset holds what describes
the server (WAL, replication, the background writer, the settings) and what
describes that one database (its size, its tables).

An additional database lists metrics by name, with an interval each. The ones
that differ between databases:

| Metric | What it holds | Interval in the presets |
|--------|---------------|-------------------------|
| `table_stats` | size, scans, tuples, vacuum and analyze times of the tables | 5m |
| `index_stats` | size and use of the indexes | 15m |
| `table_io_stats` | blocks read and hit, for each table | 10m |
| `sproc_stats` | calls and time of functions | 3m |
| `db_size` | size of the database | 5m |
| `db_stats` | commits, rollbacks, tuples, deadlocks of the database | 1m |
| `locks_mode` | locks held in the database, by mode | 1m |
| `sequence_health` | how far the sequences are from their end | 1h |
| `autovacuum_scores` | what autovacuum would do next (PostgreSQL 19 and newer) | 2m |

The names are those of pgwatch's registry,
[`internal/builder/pgwatchdata/metrics.yaml`](../internal/builder/pgwatchdata/metrics.yaml);
a metric with statements of your own goes into a
[PgpilotMetricLibrary](crd-reference.md#pgpilotmetriclibrary), which an
additional database lists under `fromLibraries`.

On a standby the statistics of tables say what that standby did: its scans
are counted there, and nothing vacuums or analyzes on it. The times of the
last vacuum and analyze are those of the primary's tables only on the
primary. A monitor for each member of a cluster that lists `table_stats` for
every database gets little from the standbys.

## Connections

Every database of a monitor has a connection pool of its own in the
collector. The role needs room for all of them, and during a rolling update
for two collectors:

| | sessions of the role, at most |
|---|---|
| one collector | databases × `spec.connections.maxPerDatabase` (4 where it is not set) |
| while its pod is replaced by a rolling update | twice that |
| on the server | the sum over all monitors that read it |

Counted with a real collector, a database holds one session while it is
collected and none when all its metrics have intervals of a minute or more;
the ceiling is what a `CONNECTION LIMIT` has to leave room for. Where the
role has such a limit and two collectors do not fit into it, the new pod of a
rolling update is refused by the server and collects nothing until the old
one is gone and two more minutes have passed: set
`spec.rollout.strategy: Recreate` there. The numbers, and why
`maxPerDatabase` cannot be 1, are in the
[reference](crd-reference.md#specconnections).

## Moving from a monitor for each database

The series of a database keep their names and labels except for one:
`dbname`, which was the name of the old monitor and becomes
`<monitor>_<name>`. Nothing connects the two. Dashboards, alerts and
recording rules that select by `dbname` have to name the new value, and the
history stays under the old one.

1. Make room on the server first. The role needs sessions for the databases
   that are added, and while both the old monitors and the new entries run it
   needs them twice. Raise the `CONNECTION LIMIT` of the role if it has one,
   or set `spec.connections.maxPerDatabase` and `spec.rollout.strategy` on
   the monitor that will hold the databases.
2. Add the databases to the monitor of the server, each with the metrics its
   own monitor collected that differ between databases. The collector pod is
   replaced once.
3. Check that the series of each database arrive under the new `dbname`
   (`pgwatch_instance_up{dbname="<monitor>_<name>"}` is 1), and move
   dashboards and alerts over.
4. Delete the old monitors. Each takes its collector, its Service and its
   ConfigMaps along; its series end.

Between the second step and the fourth every database is collected twice:
twice the sessions, and the metrics of the server once more for each old
monitor, as before.

## Going back

The databases can be taken out of a monitor again at any time; the pod is
replaced and the series of those databases end.

An operator of a release before v1.2.0 does not know the field. Rolled back
to, with the CRDs of v1.2.0 left in place, it renders the database of
`spec.database` alone at its first reconcile, replaces the collector, and
the additional databases are no longer collected: nothing reports it, and
the entries stay in the monitors for the day the newer operator returns.
With the CRDs rolled back as well, the API server no longer returns the
fields, and drops them from a monitor the next time it is written.
