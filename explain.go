package main

// `static explain` answers the question "why did static not use the copy I
// already have?". It prints, for each track of a spotify link, the album
// folders static considered and the files it matched.

import (
	"net/http"
	"regexp"
	"strings"
)

var (
	spotifyURI = regexp.MustCompile(`^spotify:(track|album|playlist):([A-Za-z0-9]+)$`)
	spotifyURL = regexp.MustCompile(`open\.spotify\.com/(?:intl-[a-z-]+/)?(track|album|playlist)/([A-Za-z0-9]+)`)
	bareID     = regexp.MustCompile(`^[A-Za-z0-9]{22}$`)
)

func explainSpotify(refs []string) {
	if len(refs) == 0 {
		say("usage: static explain <spotify track, album or playlist link>")
		return
	}

	for i, ref := range refs {
		if i > 0 {
			say("")
		}
		kind, id := parseSpotifyRef(ref)
		switch kind {
		case "album":
			explainAlbum(id)
		case "playlist":
			explainPlaylist(id)
		case "track":
			explainTrackID(id)
		default:
			say("not a spotify link: %s", ref)
		}
	}
}

// parseSpotifyRef accepts open.spotify.com links, spotify: uris and bare ids.
// A bare id is treated as a track, which is the most common case.
func parseSpotifyRef(ref string) (kind, id string) {
	ref = strings.TrimSpace(ref)
	if match := spotifyURI.FindStringSubmatch(ref); match != nil {
		return match[1], match[2]
	}
	if match := spotifyURL.FindStringSubmatch(ref); match != nil {
		return match[1], match[2]
	}
	if bareID.MatchString(ref) {
		return "track", ref
	}
	return "", ""
}

// spotifyGetAuthed is spotifyGet with the one reconnect retry every cli
// command needs.
func spotifyGetAuthed(pathOrURL string, out any) error {
	status, err := spotifyGet(pathOrURL, out)
	if status == http.StatusUnauthorized && maybeReconnect(false) {
		_, err = spotifyGet(pathOrURL, out)
	}
	return err
}

func explainTrackID(id string) {
	var track Track
	if err := spotifyGetAuthed("/tracks/"+id, &track); err != nil {
		say("could not load track %s: %v", id, err)
		return
	}

	var out strings.Builder
	explainTrack(&track, &out)
	say("%s", strings.TrimRight(out.String(), "\n"))
}

func explainAlbum(id string) {
	type albumPage struct {
		Album
		Tracks struct {
			Items []Track `json:"items"`
			Next  string  `json:"next"`
		} `json:"tracks"`
	}

	var out strings.Builder
	next := "/albums/" + id
	first := true

	for next != "" {
		var page albumPage
		if err := spotifyGetAuthed(next, &page); err != nil {
			say("could not load album %s: %v", id, err)
			return
		}
		if first {
			say("%s - %s (%d track(s))", joinArtists(page.Artists), page.Name, page.TotalTracks)
			say("")
			first = false
		}
		for _, item := range page.Tracks.Items {
			track := item
			track.Album = page.Album
			explainTrack(&track, &out)
		}
		next = page.Tracks.Next
	}

	say("%s", strings.TrimRight(out.String(), "\n"))
}

func explainPlaylist(id string) {
	var header Playlist
	if err := spotifyGetAuthed("/playlists/"+id, &header); err != nil {
		say("could not load playlist %s: %v", id, err)
		return
	}
	say("%s (%d track(s))", header.Name, header.Total())
	say("")

	var out strings.Builder
	next := "/playlists/" + id + "/items?limit=50"
	for next != "" {
		var page PlaylistItemsPage
		if err := spotifyGetAuthed(next, &page); err != nil {
			say("could not load playlist %s: %v", id, err)
			return
		}
		for _, item := range page.Items {
			track := item.track()
			if track == nil || track.ID == "" {
				continue
			}
			explainTrack(track, &out)
		}
		next = page.Next
	}

	say("%s", strings.TrimRight(out.String(), "\n"))
}
