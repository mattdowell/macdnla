# MacDLNA

A tiny, dependency-free DLNA/UPnP media server for macOS, written in Go.

Pick one folder in the local web UI and it appears on DLNA clients on the same
network — smart TVs, game consoles, VLC, Infuse, and similar apps. Press
**Refresh** after adding or removing files.

## Requirements

- macOS (the folder chooser uses `osascript`)
- Go 1.22+ to build
- Media server and client on the same local network

## Run

```sh
cd ~/development/macdlna
go run .
```

The browser opens at <http://127.0.0.1:8898/>. Choose a folder and the server
starts broadcasting immediately.

To build a normal binary:

```sh
make build
./macdlna
```

## Build a double-clickable app

```sh
make app
open MacDLNA.app
```

`MacDLNA.app` is a small stay-open launcher around the Go server. It starts the
server, opens the UI in your browser, and keeps an icon in the Dock. Clicking
the app again (even after closing the browser tab) brings the UI back. Quit from
the Dock (⌘Q) or with the **Quit MacDLNA** link in the UI; both stop the server
cleanly.

The first time it runs, macOS may ask whether `macdlna` may accept incoming
network connections. Click **Allow**, otherwise other devices cannot reach it.
You can also allow it later in System Settings → Network → Firewall → Options.

The app writes its server log to `~/Library/Logs/MacDLNA.log`. Apps built
locally are ad-hoc signed. If you copy one from another Mac and macOS refuses
to open it, right-click the app and choose **Open**, or use System Settings →
Privacy & Security → Open Anyway.

## Using it

1. Click **Choose Folder…** and pick the folder to share (subfolders are
   included). You can also paste a path under “Type a folder path instead”.
2. On the client, open its DLNA/UPnP/“Local Network” source and select
   **&lt;your Mac's name&gt; Media**.
3. To update the library, add/remove files and click **Refresh**.
4. To stop everything, use **Quit MacDLNA** in the UI, or quit the app from the
   Dock (⌘Q). Running from Terminal, use Ctrl+C.

Closing the browser tab does not stop the server. Click the app icon again to
reopen the UI. The folder is remembered between launches. Settings and the
stable device UUID are stored in
`~/Library/Application Support/macdlna/state.json`.

## Options

```text
-folder string   folder to share (default: last used folder)
-port int        TCP port for media and the web UI (default 8898)
-ip string       LAN IP address to advertise (default: auto-detect)
-name string     name shown to DLNA clients (default: "<hostname> Media")
-no-open         do not open the web UI in a browser
-v               verbose logging
```

Examples:

```sh
./macdlna -folder ~/Movies
./macdlna -name "Living Room" -port 9000
```

## What it speaks

- **SSDP**: answers `M-SEARCH` for `ssdp:all`, `upnp:rootdevice`,
  `urn:schemas-upnp-org:device:MediaServer:1`, and its own UUID. Sends
  `ssdp:alive` at startup, every 5 minutes, and after a refresh.
- **UPnP device description** at `/rootDesc.xml`, with `ContentDirectory:1`
  and `ConnectionManager:1`.
- **ContentDirectory**: `Browse`, `Search`, `GetSystemUpdateID`,
  `GetSearchCapabilities`, `GetSortCapabilities`, with `DIDL-Lite` results.
- **ConnectionManager**: `GetProtocolInfo`, `GetCurrentConnectionIDs`,
  `GetCurrentConnectionInfo`.
- **HTTP media**: correct MIME type, `Accept-Ranges`, byte-range requests,
  `transferMode.dlna.org`, and `contentFeatures.dlna.org`.

Supported extensions: MP4/M4V/MOV/MKV/WebM/AVI/MPG/TS/M2TS/WMV/FLV/3GP/OGV,
MP3/M4A/AAC/FLAC/WAV/AIFF/OGG/OPUS/WMA, and
JPG/PNG/GIF/WebP/BMP/HEIC/TIFF.

## Limitations

- **No transcoding.** The client must support the file's container and codec.
  If a video will not play, remux/convert it to something the client supports.
  MP4 with H.264/AAC is the safest choice for TVs and consoles.
- **No thumbnails or subtitle resources.** Clients show their own icons and
  read embedded metadata themselves.
- **No GENA eventing.** Clients learn about changes when they browse again.
  After **Refresh**, clients that aggressively cache may need the source
  reopened. The refresh also re-announces the server with a new boot ID.
- **One folder at a time**, shared read-only, with no authentication. Run it on
  a trusted home network only. Hidden files (names starting with `.`), symlinks,
  and folders containing no playable files are skipped.
- If the Mac has a VPN or several network interfaces, automatic address
  selection may pick the wrong one. Pass `-ip` with the LAN address to fix it.

## How it fits together

```text
main.go            flags, settings, startup/shutdown, LAN address selection
library.go         folder scanning, media typing, in-memory tree and search
ssdp.go            SSDP socket, M-SEARCH replies, alive/byebye notifications
dlna.go            device description, SCPD, SOAP Browse/Search, media streaming
webui.go           local web UI, folder picker, JSON API
launcher.applescript  Mac app wrapper: start, reopen, quit
```

IDs in the content directory are hashes of each file's path relative to the
shared folder, so they stay stable across refreshes. Range requests are served
by Go's `http.ServeContent`.
