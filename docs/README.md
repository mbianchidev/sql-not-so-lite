# Documentation

[Project overview](../README.md)

## Using sql-not-so-lite

| Guide | Start here for |
|-------|----------------|
| [Installation](installation.md) | Releases and source builds, supported platforms, user services, Docker, and troubleshooting |
| [Automatic updates](updates.md) | What updates itself, Linux package setup, postponing, opting out, and failures |
| [Usage](usage.md) | GUI workflows, CLI commands, discovery, optional Etcqlite inspection, local replication, and safe snapshot recovery |
| [Configuration](configuration.md) | TOML settings, defaults, storage paths, environment overrides, and inactive settings |
| [APIs](api.md) | gRPC and REST examples, endpoint reference, and query-result limitations |
| [CRUD APIs](crud.md) | Expose ordinary registered SQLite files with typed JSON, scoped tokens, filters, and explicit write access |

The daemon distinguishes writable **managed databases** from read-only inspection of **discovered source files**. CRUD APIs can write to discovered originals only after explicit opt-in. Listeners default to loopback; external access requires admin authentication and a TLS-terminating proxy. Start with a small scan root.

Optional [Etcqlite inspection](usage.md#optional-etcqlite-inspection) uses authenticated, explicitly consented immutable projections, not internal stores or recovery backups. Raw user KV data requires separate consent; protected Etcqlite files cannot enter generic CRUD or replication.

## Developing and releasing

- [Developer guide](development.md): setup, hot reload, [architecture diagram](development.md#architecture), checks, and contributing.
- [Installation and release operations](releases.md): configured distribution artifacts, upgrades, CI policy, publication, credentials, retries, and recovery.
- [Protobuf contract](../api/proto/sqnsl.proto): service definitions and message types.
- [Build targets](../Makefile): the commands used by local development and CI.

## Current limits

Local replication is table-level polling, not streaming or remote replication. Snapshots are stored baselines, not a continuous point-in-time recovery log. [Recovery](usage.md#snapshot-recovery), [schema tracking](usage.md#schema-versioning), and [query-result limits](api.md#query-result-limitations) describe the behavior to account for before using real data.
