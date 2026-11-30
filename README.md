# TorBox Setup for Silo

Browse and play everything in your debrid accounts from one page inside Silo.

| Service | Browse | Play | Browser-friendly transcode | Add | Delete |
|---|---|---|---|---|---|
| Real-Debrid | Torrents | ✓ | ✓ (MP4/WebM + HLS) | Magnets, hashes | ✓ |
| AllDebrid | Magnets | ✓ | – | Magnets, hashes | ✓ |
| TorBox | Torrents, Usenet, web downloads | ✓ | – | Magnets, hashes, links, `.nzb` links | ✓ |
| Premiumize | Transfers and cloud drive | ✓ | ✓ (MP4) | Magnets, hashes, links | ✓ |
| Debrid-Link | Seedbox | ✓ | – | Magnets, hashes, `.torrent` URLs | ✓ |
| Offcloud | Cloud history | ✓ | – | Magnets, links | on offcloud.com |

You only need keys for the services you use.

- **All your accounts on one page**, newest first, with search, Ready / Downloading / Failed filters and a Videos only switch. Click an account card to show just that service.
- **Play in Silo**: videos stream straight from the debrid CDN in the browser player. Some MKV, HEVC or DTS files won't play in a browser. For those, Real-Debrid and Premiumize offer a *browser-friendly* transcoded version (picked automatically), and every file has **VLC**, **Infuse**, **Copy link** and **Download** buttons.
- **M3U playlists**: the **M3U** button downloads a playlist of every video in a download (a whole season, say) for VLC, Kodi, mpv or Infuse.
- **Add and delete**: paste one or more magnets, hashes or links (one per line). Admins only.

## Install

1. Download `silo-plugin-debrid-linux-amd64.zip` (or `linux-arm64` for ARM) from the [latest release](../../releases/latest). Use the file under **Assets**, not "Source code".
2. In Silo, go to **Admin → Plugins → Upload Plugin** and upload the zip.
3. Open the plugin's **Settings** and paste your API keys:

| Setting | Where to get it |
|---|---|
| Real-Debrid API token | https://real-debrid.com/apitoken |
| AllDebrid API key | https://alldebrid.com/apikeys |
| TorBox API key | https://torbox.app/settings |
| Premiumize API key | https://www.premiumize.me/account |
| Debrid-Link API key | https://debrid-link.com/webapp/apikey |
| Offcloud API key | https://offcloud.com/#/account |

4. Open **TorBox Setup** from Silo's menu.

Keys are stored as secret settings by Silo and each one is only sent to its own service. They never appear on the page, in playback links or in error messages. Premiumize, Offcloud and TorBox's download-link request take the key in the request URL because their APIs require it; those requests go from your Silo server straight to the service.

### Other settings

| Setting | What it does |
|---|---|
| Who can use it | **Admins only** (default): only Silo admins see the page. **Everyone signed in**: every Silo user can browse and play, but only admins can add or delete. Everyone then uses your accounts and bandwidth, and most debrid services limit how many IPs can stream at once. |
| Show videos only | Hides NFOs, subtitles and samples by default. Each viewer can switch it on the page. |

## How playback works

Silo plugins can't stream video through Silo itself, so the page asks the service for a fresh download link for the file you pick and plays it directly in the browser. That means:

- Playback quality and speed are whatever your debrid service gives you, with no transcoding load on your Silo server.
- Links come from the service and expire after a few hours, like the service's own links. M3U files are made on demand, so download a fresh one if an old one stops working.
- The video comes from the debrid CDN to the device you're watching on, so it plays from that device's IP. Keep that in mind with services that limit you to one IP.
- The page works in Silo's web app in a browser. Silo's native TV and mobile apps don't show plugin pages; use the M3U or VLC/Infuse buttons from a phone instead.

### Putting debrid files in Silo's libraries

This plugin doesn't put debrid files into your Silo libraries, because Silo can only scan files it can see on disk. To get them there, mount your debrid account on the Silo server with a tool like Zurg (Real-Debrid) or rclone pointed at your service's WebDAV (TorBox, Premiumize and others offer one), then add the mount as a library folder.

## API

Every route requires a signed-in Silo user and lives under `/api/v2/plugin-content/plugins/<installation>/debrid`:

| Route | Returns |
|---|---|
| `GET /` | The Debrid page |
| `GET /api/state` | Connected accounts and whether the viewer can add or delete |
| `GET /api/items?service=&fresh=1` | Downloads per service. Each service reports its own error without hiding the others |
| `GET /api/files?service=&id=` | Files in one download, videos first, episodes in order |
| `GET /api/stream?service=&id=&file=` | `url` (original), plus `browser` and `hls` when the service transcodes |
| `GET /playlist.m3u?service=&id=[&file=]` | M3U of a download's videos (up to 60) |
| `POST /api/add` `{service, source}` | Adds a magnet, hash or link (admins, needs the `X-Debrid-Hub: 1` header) |
| `POST /api/delete` `{service, id}` | Deletes a download (admins, needs the `X-Debrid-Hub: 1` header) |

Lists are cached for 20 seconds, file lists for 2 minutes and links for 30 minutes, so refreshing the page doesn't hit the services' rate limits.

## Build

```sh
make test                       # vet + tests
make package                    # dist/silo-plugin-debrid-linux-amd64.zip
make package GOOS=linux GOARCH=arm64
```

Needs Go 1.26 and `jq`. To make a release, push a tag that starts with `v`, for example `v1.0.0`. GitHub Actions then attaches the zips for every platform to the release.

## License

MIT
