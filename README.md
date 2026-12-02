<div align="center" markdown>

![Swarmfolio](https://socialify.git.ci/liblaf/swarmfolio/image?description=1&forks=1&issues=1&language=1&name=1&owner=1&pattern=Transparent&pulls=1&stargazers=1&theme=Auto)

[![Made with Copier](https://img.shields.io/endpoint?url=https://raw.githubusercontent.com/copier-org/copier/master/img/badge/badge-black.json)](https://github.com/copier-org/copier)
[![Test](https://github.com/liblaf/swarmfolio/actions/workflows/test.yaml/badge.svg)](https://github.com/liblaf/swarmfolio/actions/workflows/test.yaml)
[![MegaLinter](https://github.com/liblaf/swarmfolio/actions/workflows/shared-mega-linter.yaml/badge.svg)](https://github.com/liblaf/swarmfolio/actions/workflows/shared-mega-linter.yaml)
[![Release](https://img.shields.io/github/v/release/liblaf/swarmfolio?logo=github)](https://github.com/liblaf/swarmfolio/releases/latest)

[Releases](https://github.com/liblaf/swarmfolio/releases) · [Report Bug](https://github.com/liblaf/swarmfolio/issues) · [Request Feature](https://github.com/liblaf/swarmfolio/issues)

![Rule](https://cdn.jsdelivr.net/gh/andreasbm/readme/assets/lines/rainbow.png)

</div>

Swarmfolio is a stateless, HTTP-only M-Team freeleech automation tool for qBittorrent. It runs every 5 minutes to clean up stale or failing torrents, keep at least **1 TiB** of free disk space, and add top freeleech torrents for upload traffic.

## 🧠 Strategy

Swarmfolio keeps zero local state — qBittorrent and M-Team APIs are the only sources of truth. Every torrent in the configured `qbittorrent.category` (default `swarmfolio`) is managed; all deletions remove files (`deleteFiles=true`). Before uploading `.torrent` files to qBittorrent, Swarmfolio stamps the top-level `comment` with the numeric M-Team ID while preserving the `info` dictionary byte-for-byte (`info_hash` unchanged, no qBittorrent tags created).

### Freeleech Resolution (M-Team 3-Layer Promotions)

Every torrent's effective free status, upload multiplier (`1×` or `2×`), and latest continuous expiry are resolved across all three M-Team promotion layers:

1. **Torrent discount**: `status.discount ∈ {"FREE", "_2X_FREE"}` (`discountEndTime` `null`/empty means permanent).
2. **Site / scoped promotion rule**: active `status.promotionRule` with `discount ∈ {"FREE", "_2X_FREE"}`.
3. **Mall single-torrent free**: `status.mallSingleFree.status == "ONGOING"` with a valid future `endDate` (`PENDING` entries are not free).

### Per-Run Pipeline (Cleanup → Reclaim → Add)

1. **Cleanup** (managed category only):
   - Hard error states (`error`, `missingFiles`, `unknown`).
   - Incomplete downloads (`Progress < 1`):
     - Checked against M-Team `INCOMPLETE` offers using the M-Team ID in qBittorrent's `comment` field: removed immediately if no longer free or if `now + 1h > free_until`.
     - After the 5-minute grace period (`AddedOn >= 5m`): removed if missing from M-Team's incomplete list, if `stoppedDL`/`pausedDL`, if `stalledDL` with `>= 5m` idle, or (outside `checking*`/`allocating`/`moving`) if `now + eta + 1h > free_until`, `eta` is infinite (`8640000s` sentinel) with `>= 5m` idle, or `availability < 1`.
   - Completed seeds (`Progress >= 1`):
     - Idle for `>= 7d` without upload (`now - LastActivity >= 7d`).

2. **Disk Space Reclaim** (unbounded, guarantees `>= 1 TiB` available):
   - Uses `free_space_on_disk` directly when qBittorrent has `preallocate_all = true`, or `free_space_on_disk - outstanding` (`∑ amount_left`) otherwise.
   - If available space is still `< 1 TiB` after cleanup, evicts managed torrents by `popularity ASC` in three tiers until `>= 1 TiB`:
     1. Completed seeds seeded `>= 7d`.
     2. Completed seeds seeded `< 7d`.
     3. Incomplete managed downloads.

3. **Candidate Discovery, Filtering & Additions** (max **8** additions per run, capped at **3** concurrent managed downloads):
   - Skips M-Team search entirely when download slots are full or spare space above `1 TiB` is `< min-size`.
   - Checks `POST /api/system/promotion/rules`:
     - During a site-wide free event: 1 unfiltered `POST /api/torrent/search` (`mode="all"`, `LEECHERS DESC`, `pageSize=200`).
     - Otherwise: `FREE` + `_2X_FREE` searches (`mode="all"`, `LEECHERS DESC`, `pageSize=200`), `POST /api/mall/getGlobalFreeSingleListV2` (`normalList` + `ONGOING` only), and any active scoped promotion rules.
   - Filters: verified free, `1 GiB <= size <= 128 GiB`, `seeders >= 1`, `leechers / seeders >= 1`, remaining free time `> size / 100 Mbps + 1h` (permanent free always passes), and not already present in qBittorrent (deduplicated via `comment` M-Team ID before requesting download tokens, and by `info_hash` before adding).
   - Ranks descending by `upload_multiplier * leechers / (seeders + 1)`.
   - Adds up to `min(max-additions, max-downloading - active_incomplete)` torrents that fit within the spare space above `1 TiB` (never evicting existing seeds to make room).

## 📦 Installation

Download an archive from [the latest release](https://github.com/liblaf/swarmfolio/releases/latest) (`darwin/arm64`, `linux/amd64`, `windows/amd64`) or install with Go 1.26+:

```bash
go install github.com/liblaf/swarmfolio/cmd/swarmfolio@latest
```

Swarmfolio targets qBittorrent 5.2+ (which exposes `comment`, `popularity`, and `availability` in `/api/v2/torrents/info`).

## ⚙️ Configuration

Initialize the configuration file:

```bash
swarmfolio config init
swarmfolio config path
```

Minimal configuration:

```toml
[mteam]
api-key = "replace-me"
```

All optional settings and their defaults:

```toml
[mteam]
base-url = "https://api.m-team.cc"
mode = "all"
page-size = 200
timezone = "Asia/Shanghai"
timeout = "30s"

[qbittorrent]
base-url = "http://localhost:8080"
# api-key = "optional-bearer-token"
category = "swarmfolio"
timeout = "30s"

[strategy]
min-free = "1 TiB"
freeleech-buffer = "1h"

[strategy.cleanup]
grace-period = "5m"
max-idle = "7d"

[strategy.reclaim]
min-seeding-time = "7d"

[strategy.add]
min-size = "1 GiB"
max-size = "128 GiB"
min-leechers-per-seeder = 1.0
estimated-download-rate = "100 Mbps"
max-additions = 8
max-downloading = 3
```

Create the configured category (`swarmfolio`) in qBittorrent before running. Preview a read-only pass (zero download token quota used) or apply changes:

```bash
swarmfolio plan
swarmfolio run --apply
swarmfolio plan --json
```

## ⏱️ Unattended Operation (Linux)

Install the embedded systemd user service and 5-minute timer:

```bash
swarmfolio systemd install --force
systemctl --user list-timers swarmfolio.timer
```

Use `swarmfolio systemd uninstall` to stop and remove the units, and `loginctl enable-linger "$USER"` if the timer must run while logged out.

## 🐟 Fish Completion

```fish
mkdir -p "${XDG_CONFIG_HOME:-$HOME/.config}/fish/completions"
swarmfolio completion fish >"${XDG_CONFIG_HOME:-$HOME/.config}/fish/completions/swarmfolio.fish"
```

## ⌨️ Development

```bash
go test -race ./...
go vet ./...
go build ./cmd/swarmfolio
```

---

#### 📝 License

Copyright © 2026 [liblaf](https://github.com/liblaf). <br />
This project is [MIT](https://github.com/liblaf/swarmfolio/blob/main/LICENSE) licensed.
