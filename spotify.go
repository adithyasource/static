package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bogem/id3v2/v2"
)

const (
	redirectURI  = "http://127.0.0.1:9321"
	spotifyScope = "user-read-private user-read-email playlist-read-private"
)

var (
	spotifyAPI = "https://api.spotify.com/v1"
	httpClient = &http.Client{Timeout: 60 * time.Second}

	// spotify limits requests over a rolling window, so requests are spaced out
	// instead of fired as fast as the code can, and a rate limited response is
	// waited out and retried rather than dropped on the floor.
	requestSpacing = 250 * time.Millisecond
	retryBaseDelay = time.Second
	maxAPIRetries  = 5

	paceMu   sync.Mutex
	nextSlot time.Time
)

// --- spotify api types ------------------------------------------------------

type Artist struct {
	Name string `json:"name"`
}

type Image struct {
	URL string `json:"url"`
}

type Album struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Artists     []Artist `json:"artists"`
	Images      []Image  `json:"images"`
	ReleaseDate string   `json:"release_date"`
	AlbumType   string   `json:"album_type"`
	TotalTracks int      `json:"total_tracks"`
}

type Track struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Artists     []Artist `json:"artists"`
	Album       Album    `json:"album"`
	Explicit    bool     `json:"explicit"`
	DiscNumber  int      `json:"disc_number"`
	TrackNumber int      `json:"track_number"`
	DurationMs  int      `json:"duration_ms"`
	ExternalIDs struct {
		ISRC string `json:"isrc"`
	} `json:"external_ids"`
}

type TrackTotal struct {
	Total int `json:"total"`
}

type Playlist struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	SnapshotID string     `json:"snapshot_id"`
	Images     []Image    `json:"images"`
	Items      TrackTotal `json:"items"`
	Tracks     TrackTotal `json:"tracks"`
}

func (p Playlist) Total() int {
	if p.Items.Total > 0 {
		return p.Items.Total
	}
	return p.Tracks.Total
}

type PlaylistsPage struct {
	Items []Playlist `json:"items"`
	Next  string     `json:"next"`
}

type PlaylistItem struct {
	Item  *Track `json:"item"`
	Track *Track `json:"track"`
}

func (pi PlaylistItem) track() *Track {
	if pi.Item != nil {
		return pi.Item
	}
	return pi.Track
}

type PlaylistItemsPage struct {
	Items []PlaylistItem `json:"items"`
	Next  string         `json:"next"`
}

// --- auth -------------------------------------------------------------------

func setupClient(preConfirm bool) bool {
	if !preConfirm {
		say("in order for static to access your spotify data, it needs a client id and secret associated to your account")
		say("")
		say("follow the given step to obtain them")
		say("- create a spotify developers account at https://developer.spotify.com")
		say("- go to the dashboard and create an app")
		say("- make sure to add the redirect uri as http://127.0.0.1:9321")
		say("")
		ask("press enter to continue")

		cfg.ClientID = ask("enter your spotify client id: ")
		cfg.ClientSecret = ask("enter your spotify client secret: ")
		saveConfig()
	}

	return cfg.ClientID != "" && cfg.ClientSecret != ""
}

func setupUser(preConfirm bool, openBrowser bool) {
	if !setupClient(preConfirm) {
		say("a spotify client id and secret are required")
		return
	}

	accessToken, err := createAccessToken(openBrowser)
	if err != nil {
		say("could not connect spotify: %v", err)
		return
	}
	cfg.AccessToken = accessToken

	var me struct {
		DisplayName string `json:"display_name"`
		ID          string `json:"id"`
	}
	if status, err := spotifyGet("/me", &me); err != nil {
		say("could not load your spotify profile (%d): %v", status, err)
		return
	}

	cfg.UserName = me.DisplayName
	cfg.UserID = me.ID
	saveConfig()

	say("connected as %s", display(cfg.UserName))
}

func createAccessToken(openBrowser bool) (string, error) {
	codeCh := make(chan string, 1)
	var server *http.Server

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		fmt.Fprintln(w, "you can close this window and head back to static!")

		if code := query.Get("code"); code != "" {
			select {
			case codeCh <- code:
			default:
			}
			if server != nil {
				go server.Shutdown(context.Background())
			}
			return
		}
		if query.Get("error") != "" {
			select {
			case codeCh <- "":
			default:
			}
			if server != nil {
				go server.Shutdown(context.Background())
			}
		}
	})

	listener, err := net.Listen("tcp", "127.0.0.1:9321")
	if err != nil {
		return "", fmt.Errorf("could not start login listener: %w", err)
	}
	server = &http.Server{Handler: handler}
	go server.Serve(listener)

	params := url.Values{}
	params.Set("response_type", "code")
	params.Set("client_id", cfg.ClientID)
	params.Set("scope", spotifyScope)
	params.Set("redirect_uri", redirectURI)
	params.Set("state", randomString())
	authURL := "https://accounts.spotify.com/authorize?" + params.Encode()

	say("open this link to connect spotify:")
	say("")
	say("%s", authURL)
	say("")
	if openBrowser {
		openURL(authURL)
	}

	var code string
	select {
	case code = <-codeCh:
	case <-time.After(5 * time.Minute):
		server.Shutdown(context.Background())
		return "", errors.New("timed out waiting for the spotify login")
	}
	server.Shutdown(context.Background())

	if code == "" {
		return "", errors.New("spotify login was cancelled")
	}

	form := url.Values{}
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("grant_type", "authorization_code")
	form.Set("client_id", cfg.ClientID)
	form.Set("client_secret", cfg.ClientSecret)

	response, err := httpClient.PostForm("https://accounts.spotify.com/api/token", form)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()

	var token struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := json.NewDecoder(response.Body).Decode(&token); err != nil {
		return "", err
	}
	if token.AccessToken == "" {
		return "", fmt.Errorf("no access token returned (%s %s)", token.Error, token.Description)
	}
	return token.AccessToken, nil
}

// --- api helpers ------------------------------------------------------------

// pace waits until the next spotify request is allowed to leave. The limit is
// a rolling window, so spacing requests out is what keeps a long sync from
// walking into it in the first place.
func pace() {
	paceMu.Lock()
	defer paceMu.Unlock()
	if wait := time.Until(nextSlot); wait > 0 {
		time.Sleep(wait)
	}
	nextSlot = time.Now().Add(requestSpacing)
}

// retryAfterDelay reads the delay spotify asks for when it rate limits us.
func retryAfterDelay(response *http.Response) time.Duration {
	value := strings.TrimSpace(response.Header.Get("Retry-After"))
	if value == "" {
		return 0
	}
	seconds, err := strconv.ParseFloat(value, 64)
	if err != nil || seconds <= 0 {
		return 0
	}
	delay := time.Duration(seconds * float64(time.Second))
	if delay > 5*time.Minute {
		delay = 5 * time.Minute
	}
	return delay
}

// spotifyGet performs one api call, waiting out rate limits and retrying
// transient failures. It only returns an error once the request has genuinely
// failed, so callers never mistake a throttle for an empty result.
func spotifyGet(pathOrURL string, out any) (int, error) {
	requestURL := pathOrURL
	if !strings.HasPrefix(requestURL, "http://") && !strings.HasPrefix(requestURL, "https://") {
		requestURL = spotifyAPI + requestURL
	}

	for attempt := 0; ; attempt++ {
		pace()
		status, retryAfter, retry, err := spotifyRequest(requestURL, out)
		if err == nil || !retry || attempt >= maxAPIRetries {
			return status, err
		}

		delay := retryAfter
		if delay <= 0 {
			delay = retryBaseDelay << min(attempt, 4)
		}
		if status == http.StatusTooManyRequests {
			logf("spotify rate limit reached, waiting %s before retrying", delay.Round(time.Second))
		} else {
			logf("spotify request failed (%v), retrying in %s", err, delay.Round(time.Second))
		}
		time.Sleep(delay)
	}
}

// spotifyRequest does a single attempt. It reports whether the failure is the
// kind that is worth retrying (a throttle, a server error or a network blip).
func spotifyRequest(requestURL string, out any) (int, time.Duration, bool, error) {
	req, err := http.NewRequest(http.MethodGet, requestURL, nil)
	if err != nil {
		return 0, 0, false, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.AccessToken)

	response, err := httpClient.Do(req)
	if err != nil {
		return 0, 0, true, err
	}
	defer response.Body.Close()

	retryAfter := retryAfterDelay(response)
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return response.StatusCode, retryAfter, true, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		retry := response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500
		return response.StatusCode, retryAfter, retry, fmt.Errorf("spotify returned %s: %s", response.Status, tail(string(body), 2))
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return response.StatusCode, retryAfter, false, err
		}
	}
	return response.StatusCode, retryAfter, false, nil
}

func fetchBytes(url string) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(retryBaseDelay << min(attempt-1, 2))
		}

		response, err := httpClient.Get(url)
		if err != nil {
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(response.Body)
		response.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500 {
			lastErr = fmt.Errorf("http %s", response.Status)
			continue
		}
		if response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("http %s", response.Status)
		}
		return body, nil
	}
	return nil, lastErr
}

// --- playlists --------------------------------------------------------------

func getPlaylists() ([]Playlist, int, error) {
	var (
		all    []Playlist
		status int
	)
	next := "/me/playlists?limit=50"
	for next != "" {
		var page PlaylistsPage
		var err error
		status, err = spotifyGet(next, &page)
		if err != nil {
			return all, status, err
		}
		all = append(all, page.Items...)
		next = page.Next
	}
	return all, status, nil
}

// maybeReconnect offers to reconnect when the token has expired. It returns
// true if a reconnect was attempted.
func maybeReconnect(openBrowser bool) bool {
	say("looks like your spotify account got disconnected (token expired)")

	if !autoReconnect {
		say("run 'static connect' to reconnect, or pass --reconnect-if-disconnected")
		return false
	}

	setupUser(true, openBrowser)
	return true
}

func selectPlaylists(listOnly bool, picks []string, openBrowser bool) {
	playlists, status, err := getPlaylists()
	if status == http.StatusUnauthorized {
		if !maybeReconnect(openBrowser) {
			return
		}
		playlists, status, err = getPlaylists()
	}
	if err != nil {
		say("could not load playlists: %v", err)
		return
	}
	if len(playlists) == 0 {
		say("no playlists found on this account")
		return
	}

	selected := map[string]PlaylistMeta{}
	for _, entry := range cfg.SelectedPlaylists {
		for id, meta := range entry {
			selected[id] = meta
		}
	}

	for i, playlist := range playlists {
		mark := " "
		if _, ok := selected[playlist.ID]; ok {
			mark = "x"
		}
		fmt.Printf("[%s] %2d. %s [%d]\n", mark, i+1, playlist.Name, playlist.Total())
	}
	say("")

	if listOnly {
		return
	}

	answer := strings.Join(picks, " ")
	if answer == "" {
		var ok bool
		answer, ok = askOK("select the playlists you want to sync (numbers separated by spaces or commas, enter keeps current, q cancels): ")
		if !ok {
			return
		}
	}
	if answer == "" || strings.EqualFold(answer, "q") {
		return
	}

	var picked []Playlist
	seen := map[int]bool{}
	for _, field := range strings.FieldsFunc(answer, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	}) {
		n, err := strconv.Atoi(field)
		if err != nil || n < 1 || n > len(playlists) || seen[n] {
			continue
		}
		seen[n] = true
		picked = append(picked, playlists[n-1])
	}
	if len(picked) == 0 {
		say("no valid playlists selected")
		return
	}

	storePlaylistSelection(picked)
	say("saved %d playlist(s)", len(picked))
}

func selectedPlaylist(entry map[string]PlaylistMeta) (string, PlaylistMeta) {
	for id, meta := range entry {
		return id, meta
	}
	return "", PlaylistMeta{}
}

// storePlaylistSelection saves the chosen playlists, keeping the snapshot id of
// playlists that were already selected.
func storePlaylistSelection(picked []Playlist) {
	existing := map[string]PlaylistMeta{}
	for _, entry := range cfg.SelectedPlaylists {
		for id, meta := range entry {
			existing[id] = meta
		}
	}

	var newSelection []map[string]PlaylistMeta
	for _, playlist := range picked {
		meta := PlaylistMeta{Name: playlist.Name}
		if old, ok := existing[playlist.ID]; ok {
			meta.SnapshotID = old.SnapshotID
		}
		newSelection = append(newSelection, map[string]PlaylistMeta{playlist.ID: meta})
	}

	cfg.SelectedPlaylists = newSelection
	saveConfig()
}

func getUnsyncedPlaylists(openBrowser bool) ([]Playlist, []Playlist) {
	if len(cfg.SelectedPlaylists) == 0 {
		return nil, nil
	}

	say("checking for unsynced playlists")
	say("")

	// one paginated listing carries the snapshot id of every playlist, so a
	// sync does not spend a request per playlist just to check them
	listed, status, err := getPlaylists()
	if status == http.StatusUnauthorized {
		if !maybeReconnect(openBrowser) {
			return nil, nil
		}
		listed, _, err = getPlaylists()
	}
	if err != nil {
		logf("could not check playlists: %v", err)
		say("could not check every playlist, sync aborted")
		return nil, nil
	}

	byID := make(map[string]Playlist, len(listed))
	for _, playlist := range listed {
		byID[playlist.ID] = playlist
	}

	var unsynced []Playlist
	var synced []Playlist
	for i, entry := range cfg.SelectedPlaylists {
		id, meta := selectedPlaylist(entry)
		playlist, ok := byID[id]
		if !ok {
			logf("playlist %s is no longer in your spotify library", id)
			// don't continue with an incomplete picture, we'd delete folders
			say("could not check every playlist, sync aborted")
			return nil, nil
		}

		if meta.SnapshotID == playlist.SnapshotID {
			synced = append(synced, playlist)
		} else {
			unsynced = append(unsynced, playlist)
		}
		showProgress(i+1, len(cfg.SelectedPlaylists))
	}
	progressDone()

	return unsynced, synced
}

func syncPlaylists(openBrowser bool) error {
	if cfg.SyncFolder == "" {
		say("choose a sync folder first")
		return nil
	}
	if len(cfg.SelectedPlaylists) == 0 {
		say("choose some playlists to sync first")
		return nil
	}
	if _, err := exec.LookPath("yt-dlp"); err != nil {
		say("yt-dlp was not found in your PATH, install it first (https://github.com/yt-dlp/yt-dlp)")
		return nil
	}
	// yt-dlp needs ffmpeg for the mp3 conversion, and static needs ffprobe to
	// read the tags of albums it did not download itself
	if _, err := exec.LookPath("ffprobe"); err != nil {
		say("ffprobe was not found in your PATH, install ffmpeg first")
		return nil
	}

	syncFolder := expandHome(cfg.SyncFolder)
	if err := os.MkdirAll(syncFolder, 0o755); err != nil {
		say("could not create the sync folder: %v", err)
		return nil
	}
	if err := ensureLayout(); err != nil {
		say("could not prepare the sync folder: %v", err)
		return nil
	}
	// leftovers of an interrupted download never belong in the library
	os.RemoveAll(tempRoot())
	if err := os.MkdirAll(tempRoot(), 0o755); err != nil {
		say("could not prepare the sync folder: %v", err)
		return nil
	}

	unsynced, synced := getUnsyncedPlaylists(openBrowser)
	if unsynced == nil && synced == nil {
		say("sync cancelled")
		return nil
	}

	all := append(append([]Playlist{}, unsynced...), synced...)
	names := playlistFileNames(all)

	// every selected playlist keeps its file and its cover, even if its sync
	// fails
	kept := map[string]bool{}
	for _, playlist := range all {
		kept[names[playlist.ID]] = true
		kept[playlistCoverName(names[playlist.ID])] = true
	}

	failed := 0
	for _, playlist := range unsynced {
		step("syncing:", "%s", playlist.Name)
		if !syncPlaylist(playlist, names[playlist.ID]) {
			failed++
		}
	}
	for _, playlist := range synced {
		name := names[playlist.ID]
		// the artwork can change without a single track changing, so it is
		// refreshed on every sync; the file is only rewritten when it differs
		writePlaylistCover(playlist, name)

		missing, total := playlistHealth(name)
		switch {
		case total == 0:
			// the playlist file was deleted, rebuild it from the library
			if !syncPlaylist(playlist, name) {
				failed++
			}
		case missing > 0 && missing < total:
			// files were replaced by hand (a flac album instead of the
			// downloaded mp3s), so point the playlist at what is there now
			logf("%s points at %d missing file(s), rebuilding it", playlist.Name, missing)
			if !syncPlaylist(playlist, name) {
				failed++
			}
		}
	}

	// only playlist files are stale, library files are never deleted by a sync
	entries, err := os.ReadDir(playlistsRoot())
	if err != nil {
		say("could not read the playlists folder: %v", err)
		return nil
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || kept[name] || name == ".DS_Store" {
			continue
		}
		path := filepath.Join(playlistsRoot(), name)
		if err := os.Remove(path); err != nil {
			logf("could not remove %s: %v", path, err)
		}
	}

	if failed > 0 {
		say("sync finished with %d playlist(s) incomplete, run sync again to finish them", failed)
		return fmt.Errorf("%d playlist(s) could not be finished", failed)
	}
	say("sync complete")
	return nil
}

// rebuildPlaylists re-derives every selected playlist from the library,
// whether or not the playlist changed on spotify. This is what to run after
// replacing downloaded files with your own.
func rebuildPlaylists() error {
	if cfg.SyncFolder == "" {
		say("choose a sync folder first")
		return nil
	}
	if len(cfg.SelectedPlaylists) == 0 {
		say("choose some playlists to sync first")
		return nil
	}
	if err := ensureLayout(); err != nil {
		say("could not prepare the sync folder: %v", err)
		return nil
	}

	listed, status, err := getPlaylists()
	if status == http.StatusUnauthorized && maybeReconnect(false) {
		listed, _, err = getPlaylists()
	}
	if err != nil {
		say("could not load playlists: %v", err)
		return err
	}
	byID := make(map[string]Playlist, len(listed))
	for _, playlist := range listed {
		byID[playlist.ID] = playlist
	}

	var selected []Playlist
	for _, entry := range cfg.SelectedPlaylists {
		for id, meta := range entry {
			playlist, ok := byID[id]
			if !ok {
				logf("could not load playlist %s: not in your spotify library", id)
				continue
			}
			if playlist.Name == "" {
				playlist.Name = meta.Name
			}
			selected = append(selected, playlist)
		}
	}

	if len(selected) == 0 {
		say("no playlist could be loaded")
		return nil
	}

	names := playlistFileNames(selected)
	failed := 0
	for _, playlist := range selected {
		step("rebuilding:", "%s", playlist.Name)
		if !syncPlaylist(playlist, names[playlist.ID]) {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d playlist(s) could not be rebuilt", failed)
	}
	say("playlists rebuilt")
	return nil
}

// syncPlaylist resolves every track into the library and rewrites the playlist
// file from whatever it found there. It returns false when the playlist could
// not be read completely, so the snapshot is not marked as synced and the next
// run picks it up again.
func syncPlaylist(playlist Playlist, fileName string) bool {
	var entries []m3u8Entry
	missing := 0

	next := "/playlists/" + playlist.ID + "/items?limit=50"
	done := 0

	for next != "" {
		var page PlaylistItemsPage
		if _, err := spotifyGet(next, &page); err != nil {
			logf("could not load items for %s: %v", playlist.Name, err)
			say("could not load the whole playlist, stopping here (it will be retried next sync)")
			return false
		}

		// tracks already on disk are resolved right away; the rest need their
		// full metadata (isrc, album art) before they can be downloaded, which
		// is fetched in one batch for the whole page instead of one call per song
		var pending []*Track
		for _, item := range page.Items {
			track := item.track()
			if track == nil || track.ID == "" {
				done++
				showProgress(done, playlist.Total())
				continue
			}

			if path, ok := locateTrack(track); ok {
				step("in library:", "%s", path)
				entries = append(entries, m3u8Entry{
					path:     path,
					duration: track.DurationMs / 1000,
					label:    joinArtists(track.Artists) + " - " + track.Name,
				})
				done++
				showProgress(done, playlist.Total())
				continue
			}
			pending = append(pending, track)
		}

		if len(pending) > 0 {
			details, err := fetchTracks(pending)
			if err != nil {
				progressDone()
				logf("could not load track details for %s: %v", playlist.Name, err)
				say("could not load the whole playlist, stopping here (it will be retried next sync)")
				return false
			}

			for _, track := range pending {
				full := details[track.ID]
				if full == nil {
					// local or unavailable track, not something we can download
					done++
					showProgress(done, playlist.Total())
					continue
				}

				path, ok := ensureTrack(full)
				if !ok {
					missing++
				} else {
					entries = append(entries, m3u8Entry{
						path:     path,
						duration: full.DurationMs / 1000,
						label:    joinArtists(full.Artists) + " - " + full.Name,
					})
				}
				done++
				showProgress(done, playlist.Total())
			}
		}

		next = page.Next
	}
	progressDone()

	if err := writePlaylistFile(playlist, fileName, entries); err != nil {
		logf("could not write playlist %s: %v", playlist.Name, err)
		return false
	}
	writePlaylistCover(playlist, fileName)

	// only mark the playlist as synced after everything is done
	cfg = loadConfig()
	for _, entry := range cfg.SelectedPlaylists {
		if meta, ok := entry[playlist.ID]; ok {
			meta.SnapshotID = playlist.SnapshotID
			entry[playlist.ID] = meta
			break
		}
	}
	saveConfig()

	if missing > 0 {
		logf("%d track(s) could not be found for %s", missing, playlist.Name)
	}
	step("finished:", "%s", playlist.Name)
	return true
}

// fetchTracks loads the full metadata of several tracks at once. The tracks
// endpoint takes up to 50 ids per request, which keeps a long sync from sending
// one request per song. Unavailable or local tracks come back as null and are
// simply absent from the result.
func fetchTracks(tracks []*Track) (map[string]*Track, error) {
	out := make(map[string]*Track, len(tracks))
	for start := 0; start < len(tracks); start += 50 {
		end := min(start+50, len(tracks))
		var ids []string
		seen := map[string]bool{}
		for _, track := range tracks[start:end] {
			if track == nil || track.ID == "" || seen[track.ID] {
				continue
			}
			seen[track.ID] = true
			ids = append(ids, track.ID)
		}
		if len(ids) == 0 {
			continue
		}

		var response struct {
			Tracks []*Track `json:"tracks"`
		}
		if _, err := spotifyGet("/tracks?ids="+strings.Join(ids, ","), &response); err != nil {
			return out, err
		}
		for _, track := range response.Tracks {
			if track != nil && track.ID != "" {
				out[track.ID] = track
			}
		}
	}
	return out, nil
}

// --- songs and tagging ------------------------------------------------------

// ensureTrack downloads a track whose full metadata was already loaded.
func ensureTrack(track *Track) (string, bool) {
	songID := track.ID

	// download into the folder the album already lives in, even when it was
	// renamed by hand, so an album never ends up split in two
	folder, ok := resolveAlbumFolder(track)
	if !ok {
		folder = albumFolder(track)
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		logf("could not create %s: %v", folder, err)
		return "", false
	}

	cover := fetchCover(track)

	title := track.Name + " - " + joinArtists(track.Artists)
	step("searching:", "%s", title)

	video, err := searchVideo(title)
	if err != nil {
		logf("no youtube result for %s: %v", title, err)
		return "", false
	}

	step("downloading:", "%s (%s)", video.Title, video.ID)

	basePath := filepath.Join(tempRoot(), songID)
	if err := ytdlpDownload(video.ID, basePath); err != nil {
		logf("download failed: %s (%v)", title, err)
		return "", false
	}

	downloaded := basePath + ".mp3"
	if !fileExists(downloaded) {
		logf("downloaded file is missing: %s", title)
		return "", false
	}

	if cover != nil {
		if err := writeCover(downloaded, cover); err != nil {
			logf("tagging image failed: %s (%v)", title, err)
		}
	}
	if err := writeTags(downloaded, track, video.ID); err != nil {
		logf("tagging failed: %s (%v)", title, err)
		os.Remove(downloaded)
		return "", false
	}

	// only a complete, tagged file is moved into the library
	target := filepath.Join(folder, trackFileName(track)+".mp3")
	if err := os.Rename(downloaded, target); err != nil {
		logf("could not move %s into the library: %v", downloaded, err)
		os.Remove(downloaded)
		return "", false
	}

	if cover != nil {
		writeCoverFile(folder, cover)
	}

	step("tagged:", "%s", target)
	return target, true
}

// fetchCover downloads the album art, preferring the largest image spotify has.
func fetchCover(track *Track) []byte {
	if len(track.Album.Images) == 0 {
		return nil
	}
	cover, err := fetchBytes(track.Album.Images[0].URL)
	if err != nil {
		logf("could not fetch cover for %s: %v", track.Name, err)
		return nil
	}
	return cover
}

// writeCoverFile keeps one cover per album folder, leaving an existing one
// alone: a rip usually has better art than spotify's jpeg.
func writeCoverFile(folder string, cover []byte) {
	if hasCover(folder) {
		return
	}
	path := filepath.Join(folder, coverFileName)
	if err := os.WriteFile(path, cover, 0o644); err != nil {
		logf("could not write %s: %v", path, err)
	}
}

// hasCover reports whether the folder already carries album art in any form,
// scene releases ship it as "00-artist-album-year.jpg".
func hasCover(folder string) bool {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		switch strings.ToLower(filepath.Ext(entry.Name())) {
		case ".jpg", ".jpeg", ".png", ".webp":
			return true
		}
	}
	return false
}

func writeCover(mp3Path string, cover []byte) error {
	tag, err := id3v2.Open(mp3Path, id3v2.Options{Parse: true})
	if err != nil {
		return err
	}
	defer tag.Close()

	tag.SetVersion(4)
	tag.DeleteAllFrames()
	tag.AddAttachedPicture(id3v2.PictureFrame{
		Encoding:    id3v2.EncodingUTF8,
		MimeType:    "image/jpeg",
		PictureType: id3v2.PTFrontCover,
		Description: "Cover",
		Picture:     cover,
	})

	return tag.Save()
}

func writeTags(mp3Path string, track *Track, youtubeID string) error {
	tag, err := id3v2.Open(mp3Path, id3v2.Options{Parse: true})
	if err != nil {
		return err
	}
	defer tag.Close()

	tag.SetVersion(4)

	addText := func(id, value string) {
		if value == "" {
			return
		}
		tag.AddTextFrame(id, id3v2.EncodingUTF8, value)
	}
	addUserText := func(description, value string) {
		tag.AddUserDefinedTextFrame(id3v2.UserDefinedTextFrame{
			Encoding:    id3v2.EncodingUTF8,
			Description: description,
			Value:       value,
		})
	}

	addUserText("STATIC_SPOTIFY_ID", track.ID)
	addUserText("STATIC_YOUTUBE_ID", youtubeID)
	advisory := "0"
	if track.Explicit {
		advisory = "1"
	}
	addUserText("ITUNESADVISORY", advisory)

	addText("TPE1", joinArtists(track.Artists))
	addText("TPE2", joinArtists(track.Album.Artists))
	addText("TIT2", track.Name)
	addText("TPOS", strconv.Itoa(track.DiscNumber))
	addText("TRCK", strconv.Itoa(track.TrackNumber))
	addText("TDRC", track.Album.ReleaseDate)
	addText("TALB", track.Album.Name)
	addText("TSRC", track.ExternalIDs.ISRC)

	return tag.Save()
}

func joinArtists(artists []Artist) string {
	names := make([]string, 0, len(artists))
	for _, artist := range artists {
		names = append(names, artist.Name)
	}
	return strings.Join(names, ", ")
}
