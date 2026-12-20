---
name: find-jellyfin-torrents
description: Find high-quality M-Team torrents for Jellyfin (anime, movies, TV series) via the swarmfolio CLI, and optionally download or push confirmed picks to qBittorrent.
---

# Find Jellyfin Torrents

Search M-Team with `swarmfolio` and judge candidates by real MediaInfo, file lists, release notes, and comments — never titles or tags alone.

## Workflow

1. Search title variants (简/繁/英/日/罗马音) and IMDb/Douban IDs via `swarmfolio mteam search <kw>... --mode normal` (raw M-Team JSON); compare TV and movies separately.
2. Verify shortlisted candidates via `swarmfolio mteam detail <id>...`, `files <id>...`, and `comments <id>...` (raw M-Team JSON).
3. Present a table (`https://kp.m-team.cc/detail/<id>`, Size, Video Codec, Audio Codec, Standard, Soft Subtitles, Seeders, Promotion — check `status.discount`, `status.promotionRule`, and `status.mallSingleFree`) and recommend the best pick.
4. Only after explicit confirmation, push via `swarmfolio qbt add --mteam <id>... --category <cat>` (stamps `comment` with the M-Team ID; check `swarmfolio qbt categories` first — only existing categories are allowed), or run `swarmfolio mteam download <id> -o <path>`.

## Priorities & Guardrails

- **Default target**: H.265 10-bit MKV BDRip + embedded Simplified Chinese soft subtitles. Only consider H.264, Remux, or external subs if none exists or all have clear defects.
- **Jellyfin plug-and-play**: Must direct-play and scrape cleanly out of the box — reject BDMV/ISO, non-HW-decodable streams (Hi10P, 4:4:4), fonts trapped in `.7z`/`.rar` or missing from ASS, and flat/mixed packs.
- **Subtitles**: Soft only, zero burn-in. Rank: **embedded + embedded fonts > PGS > same-name external**; language: **Simplified Chinese + audio language (bilingual > monolingual)**.
- **Quality**: Judge by real video bitrate/share and encode settings (not total size), original audio, `REPACK`/`PROPER`, and active seeders. Reject 50/60fps interpolation; flag DV Profile 5 without HDR10 fallback.
- **Safety**: Never push to Swarmfolio's managed category (`qbittorrent.category`). Never print API keys or download token URLs.
