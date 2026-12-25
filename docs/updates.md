# Automatic updates

[Documentation index](README.md) | [Installation](installation.md) | [Configuration](configuration.md#automatic-updates)

The daemon looks for a new stable release when it starts and every 6 hours after that. How the release gets installed depends on how you installed sql-not-so-lite.

| Installation | What happens | Setup |
|--------------|--------------|-------|
| Portable archive or your own release copy | The daemon replaces its own binary | The folder must be writable by the user who runs the daemon |
| Homebrew | The daemon runs `brew update` and `brew upgrade` for this formula only | None. A release installs once the tap has it. |
| `.deb` or `.rpm` package | A root-owned systemd timer installs the new package, then your daemon restarts itself | Run the command below once |
| Container | Nothing is installed. The GUI and logs say a new image exists. | Pull the image and recreate the container |
| `go install` | Nothing is installed. The GUI and logs show the command to run. | Run `go install` again; the daemon then restarts itself |
| Source build (`dev` version) | Updates are off | Rebuild |

Releases before this feature have no updater. Install the first release that includes it by hand; later releases then arrive automatically.

## Linux packages

The daemon runs as your normal user and cannot replace `/usr/bin/sqnsl`. The packages include a separate updater, turned off by default. To turn it on:

```bash
sudo systemctl enable --now sqnsl-update.timer
```

The timer runs `sqnsl update` as root every 6 hours. It downloads the package, verifies it, and installs it with `dpkg` or `rpm`. Running daemons notice the new binary within a minute and restart themselves. To see what the updater did, run `journalctl -u sqnsl-update`. To turn it off, run `sudo systemctl disable --now sqnsl-update.timer`.

## Containers

Pull the new image and recreate the container with the same `/data` volume. The daemon never changes files inside a container, because the next restart would discard them.

## What happens during an update

1. The daemon finds a release with a higher version. It never downgrades and ignores prereleases.
2. It verifies the release and installs or stages it. For portable archives and packages, the signature on `checksums.txt` must come from this repository's release workflow for that exact tag, and the downloaded file must match its checksum. Homebrew checks the archive against the checksum in the formula instead.
3. It waits until no API request, scan, or replication sync is running. There is no time limit. From then on, new database requests get HTTP `503` or gRPC `UNAVAILABLE` until the restart is over, normally a few seconds.
4. It stops, then starts the new version once with your real configuration and data to see whether it serves.
5. If that works, the new version takes over the same process, so launchd, systemd, and `brew services` keep tracking it. If not, the old version resumes.

Configuration, databases, replicas, and snapshots are not touched. The new version may add columns to the internal catalog, which older versions ignore.

An open browser tab still runs the old GUI after an update and asks you to reload it.

## Postpone or turn off updates

Open **Updates** at the bottom of the GUI sidebar (in the top bar on small screens) to see the installed version, progress, and errors. There you can install now, postpone for 24 hours, or turn automatic installation off. The choice survives restarts.

To turn updates off in the configuration, set `updates.enabled = false` or `SQNSL_AUTO_UPDATE=false`. The daemon then makes no update requests unless you press **Check now**, and the GUI switch stays disabled.

For Linux packages, those settings control only the daemon. Disable the timer to stop package installation.

## When an update fails

The running version keeps working. The GUI and the daemon's log show the reason.

| Message | What to do |
|---------|------------|
| `cannot write to ...` | Make the folder writable by the daemon's user, or move `sqnsl` to a folder you own, such as `~/.local/bin` |
| `GitHub is limiting requests from this network` | Nothing. The daemon tries again within 30 minutes. |
| `is not signed for automatic updates` | Wait for a corrected release, or install that release by hand after checking its checksum |
| `failed its start check` | Read the reason in the message. The old version is running again. |
| The formula is pinned | Run `brew unpin sql-not-so-lite` |

A release that fails verification, installation, or its start check is tried again after 24 hours, or when you press **Install now**. Network failures are tried again within 30 minutes.

If a Homebrew or package upgrade installs a version that fails its start check, the old version keeps running from memory until the daemon stops. The next start uses the installed version, so fix the reported problem or reinstall an older version before you restart.

## Network access

The updater connects to `api.github.com`, `github.com`, `*.githubusercontent.com`, and `tuf-repo-cdn.sigstore.dev`. Homebrew makes its own connections. The usual proxy variables apply. Requests carry no information about you or your databases.
