# static

<table>
    <tbody>
        <tr>
            <td><code>brew install adithyasource/tools/static</code></td>
            <td>a local copy of your spotify, statically stored</td>
        </tr>
    </tbody>
</table>

> ⚠️ spotify has changed their api policies [click here to learn more](https://developer.spotify.com/blog/2026-02-06-update-on-developer-access-and-platform-security) \
>  basically now, having a premium subscription is mandatory for you to use their api, and by extension, static

<img width="1240" height="796" alt="Group 52" src="https://github.com/user-attachments/assets/ac2c9b3c-2f1f-4a12-a3ef-17a09567b12c" />

effortlessly and accurately syncs up all your spotify playlists into a music library on your computer so that you can have an offline copy at all times. songs are filed once, by album, and every playlist is just an `m3u8` pointing into that library, so the same track is never downloaded twice and the whole thing stays playable from [foobar2000](https://www.foobar2000.org/) (and plex, jellyfin, navidrome or whatever else scans a music folder).

already own the album? drop the tagged flac in the right folder, run `static sync`, and the playlists point at your copy instead of downloading it from youtube again.

## library layout

```
~/Music/spotify/
├── Library/
│   └── Pink Floyd/
│       └── 1973 - The Dark Side of the Moon/
│           ├── 01 - Speak to Me.flac
│           ├── 02 - Breathe.flac
│           └── cover.jpg
├── Playlists/
│   ├── chill.m3u8
│   └── chill.jpg        <- spotify's playlist cover, sidecar for navidrome
└── .static/tmp/
```

- `Library/<album artist>/<year> - <album>/` is the only folder a media server needs to scan.
- `Playlists/<name>.m3u8` is rewritten on every sync and holds relative paths into the library.
- `Playlists/<name>.jpg` is spotify's playlist artwork, written beside the playlist file, which is where navidrome (and most players) look for it. it is re-fetched on every sync, because artwork changes without any track changing, and only rewritten when the bytes actually differ.
- a track is found by deriving its album folder from its own metadata and matching the files in that one folder — no index, no database. tags (`isrc`, `STATIC_SPOTIFY_ID`, duration) settle anything the file names can't.
- every folder that could be the album is searched, so a reissue sitting next to a partial download (`2026 - USB` and `2026 - USB (2026 Reissue)`) is found, and the lossless copy wins over the mp3 static downloaded.
- folders you renamed by hand still resolve: a wrong or missing year, different case, or extra decorations on the album name are fine, and so are file names that spell out every artist (`01. Fred again.. & Jamie T - Lights Burn Dimmer.flac`), with or without tags. static never renames or moves your files.
- `./static explain <spotify link>` prints exactly what was considered for each track, which is the thing to run when it picks something you didn't expect.
- a sync only ever deletes stale playlist files. library files are yours, static does not touch them.
- `./static scan` walks the library and reports what it can identify, which is the thing to run after dropping albums in by hand.
- replaced a downloaded album with your own rip? the next `sync` re-points playlists at the new files as soon as it sees the old paths are gone, or run `./static rebuild-playlists` to do it right away. static never deletes, renames or re-tags files it did not just download, so your tags and `cover.jpg` are left alone.

> currently only tested on macOS

> ⚠️ for personal use

## instructions
### installation
install it using brew

```brew install adithyasource/tools/static```

or you can use it manually
- clone the repository with ```git clone https://github.com/adithyasource/static/```
- install [go](https://go.dev/dl/), [yt-dlp](https://github.com/yt-dlp/yt-dlp#installation) and ffmpeg (static needs `ffprobe` to read the tags of albums it did not download)
- build the program using ```go build -o static .```
- run it using ```./static```

### spotify setup
> these instructions are also prompted during the spotify account connection process where you'll be entering the obtained client id and secret
- create a spotify developers account at [developer.spotify.com](https://developer.spotify.com)
- go to the dashboard and create an app
- make sure to add the redirect uri as http://127.0.0.1:9321
- obtain the client id and secret

## cli

you can skip the menu and run the commands directly

```sh
./static help
./static sync
./static sync --reconnect-if-disconnected --auto-open-browser-link
./static scan
./static explain https://open.spotify.com/album/0JGOiO34nwfUdDrD612dOp
./static rebuild-playlists
./static playlists --list
./static playlists 1 3 4
./static folder ~/Music/spotify
./static connect
./static reset-snapshots
./static open data
```

`./static help` lists every command and flag. the browser is only opened automatically when you pass `--auto-open-browser-link`, so the cli also works over ssh.

## contributing
first of all, thank you so much for using the script and deciding to contribute! i really appreciate it ^-^ \
please try to do the following before opening a pull request!
- lint and format the code using [ruff](https://docs.astral.sh/ruff/) (i use [ty](https://github.com/astral-sh/ty) for type check and lsp)
- keep code clean and minimal while only adding dependencies when absolutely necessary
- make sure that if a feature is added, it is kept inline with the projects aesthetic and goals

## feedback

if there are any features or bug fixes you'd like to suggest, please open a new issue!

## acknowledgments

<table>
    <tbody>
        <tr>
            <th>tech</th>
            <td><a href="https://go.dev/" target="_blank">go</a></td>
        </tr>
    </tbody>
</table>

<table>
    <tbody>
        <tr>
            <th>notable libs</th>
            <td><a href="https://github.com/charmbracelet/bubbletea" target="_blank">bubbletea</a></td>
            <td><a href="https://github.com/raitonoberu/ytsearch" target="_blank">ytsearch</a></td>
            <td><a href="https://github.com/yt-dlp/yt-dlp" target="_blank">yt-dlp</a></td>
        </tr>
    </tbody>
</table>

<table>
    <tbody>
        <tr>
            <th>apis</th>
            <td><a href="https://developer.spotify.com/documentation/web-api" target="_blank">spotify</a></td>
        </tr>
    </tbody>
</table>
