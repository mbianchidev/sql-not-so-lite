<img src="docs/assets/logo.svg" width="96" height="96" alt="sql-not-so-lite logo">

# sql-not-so-lite

A SQLite workspace with searchable navigation, schema editing, and local SQL tools.

[Documentation](docs/README.md) | [Issues](https://github.com/synctune-open/sql-not-so-lite/issues) | [Releases](https://github.com/synctune-open/sql-not-so-lite/releases)

![Schema viewer and column editor in the sql-not-so-lite web interface](docs/images/schema-view.png)

Run one daemon to manage SQLite files through gRPC or REST, explore data in a browser, and find existing databases across your development directories.

Managed databases support writes. Discovered databases stay at their original paths and have a separate read-only inspector; discovery does not import or move them.

## Contents

[Quickstart](#quickstart) | [Why sql-not-so-lite](#why-sql-not-so-lite) | [How it works](#how-it-works) | [Get started](#get-started) | [Features](#features) | [Documentation](#documentation) | [AI policy](#ai-policy) | [Contributing](#contributing) | [License](#license)

## Quickstart

Supports **macOS and Linux, AMD64 and ARM64**. With [Homebrew](https://brew.sh/):

```bash
brew install mbianchidev/tap/sql-not-so-lite

mkdir -p "$HOME/sqnsl-scan"
SQNSL_SCAN_ROOT="$HOME/sqnsl-scan" sqnsl start
```

Release binaries include the GUI; Go and Node.js are only needed for source builds. The explicit scan root keeps the first run scoped to one directory. See [installation](docs/installation.md) for portable archives, Linux packages, and source setup.

Open **[http://localhost:9147](http://localhost:9147)**. In another terminal, verify the daemon:

```bash
curl -fsS http://localhost:9147/api/health
# Returns status "ok" and the installed version.
```

Stop it with **Ctrl+C**. See [installation](docs/installation.md) for a persistent binary, user services, Docker, and troubleshooting.

> **Safe defaults:** HTTP and gRPC bind to loopback. External binds require an admin token; use a TLS-terminating proxy for remote clients. Run as your normal user. Without an explicit scan root, the daemon scans your home directory. See [authentication](docs/configuration.md#authentication-and-network-access).

## Why sql-not-so-lite

- **Keep SQLite files portable.** Each managed database is a standard `.sqlite` file, not a separate database-server installation.
- **Use one interface for development data.** Browse managed data and inspect existing SQLite files without moving the originals.
- **Choose your client.** Use the embedded browser UI, a typed gRPC client, or the REST API.

## How it works

The `sqnsl` daemon serves gRPC on port **50051** and the GUI/REST API on **9147**. It stores managed files and discovery metadata locally, closes idle database connections, and can maintain local replicas of selected discovered databases.

Discovery and replication operate only on files the process can access. Local replicas and stored snapshots are not remote replication, high availability, or arbitrary point-in-time recovery. See the [usage guide and limitations](docs/usage.md).

## Get started

Create a database from the GUI sidebar, then use **Browse**, **Schema**, or **SQL Editor**. To inspect existing files, open **Discovery** and scan a directory.

Run `sqnsl config init` once to create `~/.sql-not-so-lite/config.toml`. Choose a persistent scan root before installing a service, then restart the daemon after configuration changes. TOML paths must be absolute; they do not expand `~` or `$HOME`.

Follow the [configuration reference](docs/configuration.md) for storage paths, scan intervals, and environment overrides, or the [API examples](docs/api.md) to connect an application.

## Features

- Create, list, query, and delete managed databases through gRPC or REST.
- Expose managed or discovered SQLite files as [scoped JSON CRUD APIs](docs/crud.md), with table allowlists, individual tokens, and explicit write opt-in.
- Browse and insert rows, edit supported schemas, run SQL with Monaco, and export query results as CSV or JSON.
- Search discovered databases, inspect them read-only, preserve favorites, and show repository associations.
- Optionally inspect [Etcqlite metadata projections](docs/usage.md#optional-etcqlite-inspection), with authenticated access and separate consent for sensitive user keys and values.
- [Update installed releases automatically](docs/updates.md), with signed downloads, a start check before switching, and an opt-out.
- Maintain local table-level replicas and restore stored snapshots, with the [current recovery and schema-history limits](docs/usage.md#replication-and-recovery).

## Documentation

- [User guides and reference index](docs/README.md)
- [Architecture diagram](docs/development.md#architecture) and [developer setup/checks](docs/development.md)
- [Installation packages and release operations](docs/releases.md)

## AI policy

You are responsible for everything you contribute, including AI-assisted code, documentation, and assets. Review and test your contribution, and be able to explain what the code does and why it is needed.

## Contributing

Bug reports, documentation improvements, and focused pull requests are welcome. Read the [contribution workflow](docs/development.md#contributing), include reproduction steps and relevant checks, and use synthetic data rather than private application databases.

## License

[MIT](LICENSE).
