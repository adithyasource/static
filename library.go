package main

// The library is the source of truth and the playlists are derived from it.
//
//	sync folder/
//	  Library/<album artist>/<year> - <album>/<track number> - <title>.mp3
//	  Playlists/<playlist>.m3u8
//	  .static/tmp/...
//
// Nothing is indexed: a track is located by deriving its album folder from its
// own metadata and matching the files in that one folder. Dropping a properly
// tagged album into the right place is enough for static to pick it up.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

const (
	libraryFolderName   = "Library"
	playlistsFolderName = "Playlists"
	supportFolderName   = ".static"
	variousArtists      = "Various Artists"
	coverFileName       = "cover.jpg"
	maxSegmentBytes     = 120
)

var (
	discTrackPrefix = regexp.MustCompile(`^(\d{1,2})[-.](\d{1,3})[\s._-]+`)
	trackPrefix     = regexp.MustCompile(`^(\d{1,3})[\s._-]+`)
	yearPrefix      = regexp.MustCompile(`^\d{4}\s*[-._]\s*`)
	reservedNames   = map[string]bool{
		"con": true, "prn": true, "aux": true, "nul": true,
		"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
		"com6": true, "com7": true, "com8": true, "com9": true,
		"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
		"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
	}
)

// --- layout -----------------------------------------------------------------

func syncRoot() string      { return expandHome(cfg.SyncFolder) }
func libraryRoot() string   { return filepath.Join(syncRoot(), libraryFolderName) }
func playlistsRoot() string { return filepath.Join(syncRoot(), playlistsFolderName) }
func supportRoot() string   { return filepath.Join(syncRoot(), supportFolderName) }
func tempRoot() string      { return filepath.Join(supportRoot(), "tmp") }

// ensureLayout creates the folders static owns inside the sync folder.
func ensureLayout() error {
	for _, path := range []string{libraryRoot(), playlistsRoot(), tempRoot()} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// --- naming -----------------------------------------------------------------

// albumArtist returns the name the album is filed under. A track's featured
// artists never decide that, the album artist does.
func albumArtist(track *Track) string {
	name := ""
	if len(track.Album.Artists) > 0 {
		name = track.Album.Artists[0].Name
	} else if len(track.Artists) > 0 {
		name = track.Artists[0].Name
	}
	if track.Album.AlbumType == "compilation" || name == "" {
		return variousArtists
	}
	return sanitizeSegment(name)
}

// albumName returns the album name as spotify spells it.
func albumName(track *Track) string {
	if track.Album.Name == "" {
		return "Unknown Album"
	}
	return track.Album.Name
}

// albumFolderName returns the "<year> - <album>" folder of a track's album.
func albumFolderName(track *Track) string {
	if year := releaseYear(track.Album.ReleaseDate); year != "" {
		return sanitizeSegment(year + " - " + albumName(track))
	}
	return sanitizeSegment(albumName(track))
}

func albumFolder(track *Track) string {
	return filepath.Join(libraryRoot(), albumArtist(track), albumFolderName(track))
}

// resolveArtistFolder finds the album artist's folder even when it was renamed
// by hand (different case, punctuation or accents).
func resolveArtistFolder(track *Track) (string, bool) {
	name := albumArtist(track)
	exact := filepath.Join(libraryRoot(), name)
	if isDir(exact) {
		return exact, true
	}

	entries, err := os.ReadDir(libraryRoot())
	if err != nil {
		return "", false
	}
	want := normalizeText(name)
	for _, entry := range entries {
		if !entry.IsDir() || isJunkFile(entry.Name()) {
			continue
		}
		if normalizeText(entry.Name()) == want {
			return filepath.Join(libraryRoot(), entry.Name()), true
		}
	}
	return "", false
}

// candidateAlbumFolders returns every folder that could hold the track's
// album, the canonical one first. Albums get renamed, reissued and split across
// folders by hand, so more than one folder can be plausible: static searches all
// of them and never renames any.
func candidateAlbumFolders(track *Track) []string {
	var folders []string
	seen := map[string]bool{}
	add := func(path string) {
		key := strings.ToLower(path)
		if seen[key] {
			return
		}
		seen[key] = true
		folders = append(folders, path)
	}

	exact := albumFolder(track)
	if isDir(exact) {
		add(exact)
	}

	artistFolder, ok := resolveArtistFolder(track)
	if !ok {
		return folders
	}
	entries, err := os.ReadDir(artistFolder)
	if err != nil {
		return folders
	}

	want := normalizeText(albumName(track))
	wantCore := coreTitle(albumName(track))
	for _, entry := range entries {
		if !entry.IsDir() || isJunkFile(entry.Name()) {
			continue
		}
		name := stripYearPrefix(entry.Name())
		got := normalizeText(name)
		if got == want ||
			(wantCore != "" && coreTitle(name) == wantCore) ||
			containsWords(got, want) ||
			containsWords(want, got) {
			add(filepath.Join(artistFolder, entry.Name()))
		}
	}
	return folders
}

// resolveAlbumFolder returns the folder new downloads should land in: the
// canonical one, else the closest matching folder that already exists.
func resolveAlbumFolder(track *Track) (string, bool) {
	folders := candidateAlbumFolders(track)
	if len(folders) == 0 {
		return "", false
	}
	return folders[0], true
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func stripYearPrefix(name string) string {
	return yearPrefix.ReplaceAllString(name, "")
}

// containsWords reports whether needle appears in haystack as whole words, so
// "volume 1" does not match "volume 10".
func containsWords(haystack, needle string) bool {
	if needle == "" {
		return false
	}
	return strings.Contains(" "+haystack+" ", " "+needle+" ")
}

// trackFileName returns the canonical file name of a track without extension.
func trackFileName(track *Track) string {
	name := track.Name
	if name == "" {
		name = "Unknown Track"
	}
	if track.DiscNumber > 1 {
		return sanitizeSegment(fmt.Sprintf("%d-%02d - %s", track.DiscNumber, track.TrackNumber, name))
	}
	return sanitizeSegment(fmt.Sprintf("%02d - %s", track.TrackNumber, name))
}

func releaseYear(date string) string {
	if len(date) < 4 {
		return ""
	}
	year := date[:4]
	for _, r := range year {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return year
}

// sanitizeSegment turns arbitrary text into a single safe path segment.
func sanitizeSegment(name string) string {
	name = strings.Join(strings.Fields(sanitizeFilename(name)), " ")
	if reservedNames[strings.ToLower(name)] {
		name += "_"
	}
	return truncateBytes(name, maxSegmentBytes)
}

func truncateBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	var b strings.Builder
	for _, r := range text {
		if b.Len()+len(string(r)) > limit {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// --- matching ---------------------------------------------------------------

// normalizeText lowercases, folds accents and drops punctuation so titles from
// different sources compare equal.
func normalizeText(text string) string {
	text = strings.ToLower(text)
	if folded, _, err := transform.String(transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC), text); err == nil {
		text = folded
	}
	text = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return ' '
	}, text)
	return strings.Join(strings.Fields(text), " ")
}

// coreTitle drops bracketed decorations and trailing qualifiers, the parts that
// platforms disagree on ("(feat. x)", "- 2011 remastered").
func coreTitle(title string) string {
	out := title
	for {
		open := strings.IndexAny(out, "([{")
		if open < 0 {
			break
		}
		end := strings.IndexAny(out[open:], ")]}")
		if end < 0 {
			break
		}
		out = out[:open] + " " + out[open+end+1:]
	}
	return normalizeText(out)
}

func durationMatches(tags audioTags, track *Track) bool {
	if tags.Duration <= 0 || track.DurationMs <= 0 {
		return false
	}
	got := int(tags.Duration * 1000)
	diff := got - track.DurationMs
	if diff < 0 {
		diff = -diff
	}
	return diff <= 3000 || diff*100 <= track.DurationMs*2
}

// audioRank orders extensions by quality so the best copy wins when an album
// holds both a rip and a youtube download. Zero means "not audio".
func audioRank(ext string) int {
	switch ext {
	case ".flac":
		return 6
	case ".alac", ".m4a":
		return 5
	case ".opus", ".ogg":
		return 4
	case ".wav", ".aiff", ".aif":
		return 3
	case ".mp3":
		return 2
	}
	return 0
}

func isAudioFile(name string) bool {
	return audioRank(strings.ToLower(filepath.Ext(name))) > 0
}

type audioFile struct {
	path  string
	base  string
	ext   string
	disc  int
	track int
	title string
	rank  int
}

// readAudioFiles lists the audio files of a folder, without reading tags.
func readAudioFiles(folder string) ([]audioFile, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, err
	}
	var files []audioFile
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if isJunkFile(name) || !isAudioFile(name) {
			continue
		}
		ext := strings.ToLower(filepath.Ext(name))
		base := strings.TrimSuffix(name, filepath.Ext(name))
		disc, number, title := splitTrackName(base)
		files = append(files, audioFile{
			path:  filepath.Join(folder, name),
			base:  base,
			ext:   ext,
			disc:  disc,
			track: number,
			title: title,
			rank:  audioRank(ext),
		})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].disc != files[j].disc {
			return files[i].disc < files[j].disc
		}
		if files[i].track != files[j].track {
			return files[i].track < files[j].track
		}
		return files[i].rank > files[j].rank
	})
	return files, nil
}

// splitTrackName pulls "1-03", "03" or "3." off the front of a file name.
func splitTrackName(base string) (disc, number int, title string) {
	if match := discTrackPrefix.FindStringSubmatch(base); match != nil {
		disc, _ = strconv.Atoi(match[1])
		number, _ = strconv.Atoi(match[2])
		return disc, number, strings.TrimSpace(base[len(match[0]):])
	}
	if match := trackPrefix.FindStringSubmatch(base); match != nil {
		number, _ = strconv.Atoi(match[1])
		return 0, number, strings.TrimSpace(base[len(match[0]):])
	}
	return 0, 0, strings.TrimSpace(base)
}

// locateTrack finds an already present file for a track. It only looks inside
// the folders that could hold the track's album, so it stays cheap on large
// libraries, and it never downloads anything.
func locateTrack(track *Track) (string, bool) {
	files := albumFiles(track)
	if len(files) == 0 {
		return "", false
	}
	if path, ok := matchByTitle(track, files); ok {
		return path, true
	}
	return matchByTags(track, files)
}

// albumFiles lists the audio files of every candidate album folder.
func albumFiles(track *Track) []audioFile {
	var files []audioFile
	for _, folder := range candidateAlbumFolders(track) {
		list, err := readAudioFiles(folder)
		if err != nil {
			continue
		}
		files = append(files, list...)
	}
	return files
}

// scoredFile is a file of the album compared against a track.
type scoredFile struct {
	file  audioFile
	base  int // how well the file name matches the title
	score int // what decides between candidates: quality first
}

// rankFiles scores every file of the album against the track, best first.
// Quality leads, so the flac you dropped in beats the mp3 static downloaded
// even when its file name is the messier one.
func rankFiles(track *Track, files []audioFile) []scoredFile {
	want := normalizeText(track.Name)
	wantCore := coreTitle(track.Name)

	wantVersions := versionsOf(track.Name)
	var ranked []scoredFile
	for _, file := range files {
		// "(live)", "(KETTAMA remix)" and friends are a different recording:
		// never let them stand in for the version spotify asked for
		if hasExtraVersions(versionsOf(file.title), wantVersions) {
			continue
		}
		base := titleScore(want, wantCore, file.title)
		if base < 50 {
			continue
		}
		score := file.rank*1000 + base*10
		if file.track == track.TrackNumber {
			score += 5
		}
		if file.disc == track.DiscNumber {
			score++
		}
		ranked = append(ranked, scoredFile{file: file, base: base, score: score})
	}

	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
	return ranked
}

// matchByTitle matches a track against the file names of its album folders.
func matchByTitle(track *Track, files []audioFile) (string, bool) {
	ranked := keepAtTrackPosition(track, rankFiles(track, files))
	if len(ranked) == 0 {
		return "", false
	}

	best := ranked[0]
	if best.base >= 90 || anyExact(ranked) {
		return best.file.path, true
	}
	// a loose match is only trusted when the album holds nothing else it
	// could be, otherwise it waits for the tags to settle it
	if len(ranked) == 1 {
		logf("matched by file name only: %s", best.file.base)
		return best.file.path, true
	}
	return "", false
}

// keepAtTrackPosition drops the files that sit at a different position on the
// album, which is what separates "solo" from "solo (KETTAMA remix)". Files
// without a number are kept, and a reissue that renumbers everything falls back
// to the untouched ranking.
func keepAtTrackPosition(track *Track, ranked []scoredFile) []scoredFile {
	if track.TrackNumber == 0 {
		return ranked
	}
	var atPosition []scoredFile
	for _, candidate := range ranked {
		if candidate.file.track == 0 || candidate.file.track == track.TrackNumber {
			atPosition = append(atPosition, candidate)
		}
	}
	if len(atPosition) == 0 {
		return ranked
	}
	return atPosition
}

func anyExact(ranked []scoredFile) bool {
	for _, candidate := range ranked {
		if candidate.base >= 90 {
			return true
		}
	}
	return false
}

// versionMarkers are the words that turn a title into a different recording.
var versionMarkers = []string{
	"live", "remix", "rmx", "instrumental", "acoustic", "sped up", "slowed",
	"demo", "cover", "karaoke", "acapella", "a cappella", "extended", "radio edit",
}

// versionsOf returns the version markers found in a title's bracketed parts.
func versionsOf(title string) map[string]bool {
	found := map[string]bool{}
	for _, segment := range bracketedSegments(title) {
		text := normalizeText(segment)
		for _, marker := range versionMarkers {
			if containsWords(text, marker) {
				found[marker] = true
			}
		}
	}
	return found
}

// hasExtraVersions reports whether the file is a version the track is not,
// which is what keeps "31. solo (KETTAMA remix).flac" out of "solo"'s way.
func hasExtraVersions(file, track map[string]bool) bool {
	for marker := range file {
		if !track[marker] {
			return true
		}
	}
	return false
}

func bracketedSegments(title string) []string {
	var segments []string
	for {
		open := strings.IndexAny(title, "([{")
		if open < 0 {
			return segments
		}
		end := strings.IndexAny(title[open:], ")]}")
		if end < 0 {
			return segments
		}
		segments = append(segments, title[open+1:open+end])
		title = title[open+end+1:]
	}
}

// titleScore rates how well a file name matches the track title.
func titleScore(want, wantCore, title string) int {
	got := normalizeText(title)
	gotCore := coreTitle(title)
	switch {
	case want != "" && got == want:
		return 100
	case wantCore != "" && gotCore != "" && gotCore == wantCore:
		return 90
	case containsWords(got, want):
		return 60
	case containsWords(gotCore, wantCore):
		return 50
	}
	return 0
}

// matchByTags settles the cases a file name can't: a rip that numbered its
// files differently, or two tracks sharing a title. This is the only path that
// reads tags while syncing, and it only runs when the names did not settle it.
func matchByTags(track *Track, files []audioFile) (string, bool) {
	wantTitle := normalizeText(track.Name)
	isrc := strings.TrimSpace(track.ExternalIDs.ISRC)

	best, bestRank := "", -1
	consider := func(file audioFile) {
		if file.rank > bestRank {
			best, bestRank = file.path, file.rank
		}
	}

	for _, file := range files {
		tags, err := probeTags(file.path)
		if err != nil {
			continue
		}
		switch {
		case isrc != "" && strings.EqualFold(tags.ISRC, isrc):
			consider(file)
		case tags.SpotifyID != "" && tags.SpotifyID == track.ID:
			consider(file)
		case wantTitle != "" && normalizeText(tags.Title) == wantTitle && durationMatches(tags, track):
			consider(file)
		}
	}
	return best, best != ""
}

// --- explaining -------------------------------------------------------------

// explainTrack writes down why a track resolves to a file, or why it does not.
// This is the only place that shows the matching internals.
func explainTrack(track *Track, out *strings.Builder) {
	fmt.Fprintf(out, "%s - %s\n", joinArtists(track.Artists), track.Name)

	folders := candidateAlbumFolders(track)
	if len(folders) == 0 {
		fmt.Fprintf(out, "  no folder for %q under %s\n", albumName(track), fromLibraryRoot(filepath.Join(libraryRoot(), albumArtist(track))))
		fmt.Fprintf(out, "  -> nothing to match, the track would be downloaded\n\n")
		return
	}

	canonical := albumFolder(track)
	for _, folder := range folders {
		files, _ := readAudioFiles(folder)
		label := ""
		if strings.EqualFold(folder, canonical) {
			label = ", canonical"
		}
		fmt.Fprintf(out, "  folder  %s (%d file%s%s)\n", fromLibraryRoot(folder), len(files), plural(len(files)), label)
	}

	ranked := rankFiles(track, albumFiles(track))
	if len(ranked) == 0 {
		fmt.Fprintf(out, "  no file name matched %q\n", track.Name)
	}
	for i, candidate := range ranked {
		if i == 5 {
			fmt.Fprintf(out, "  ... %d more\n", len(ranked)-5)
			break
		}
		fmt.Fprintf(out, "  %-6s name %3d  #%-3d %s\n", candidate.file.ext, candidate.base, candidate.file.track, candidate.file.base)
	}

	if path, ok := locateTrack(track); ok {
		fmt.Fprintf(out, "  -> %s\n\n", fromLibraryRoot(path))
	} else {
		fmt.Fprintf(out, "  -> no match, the track would be downloaded\n\n")
	}
}

// fromSyncRoot shortens a path inside the sync folder for display.
func fromSyncRoot(path string) string {
	relative, err := filepath.Rel(syncRoot(), path)
	if err != nil {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(relative)
}

// fromLibraryRoot shortens a path for display.
func fromLibraryRoot(path string) string {
	relative, err := filepath.Rel(libraryRoot(), path)
	if err != nil {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(relative)
}

func plural(count int) string {
	if count == 1 {
		return ""
	}
	return "s"
}

// --- tags -------------------------------------------------------------------

type audioTags struct {
	Title       string
	Artist      string
	Album       string
	AlbumArtist string
	ISRC        string
	SpotifyID   string
	Track       int
	Disc        int
	Duration    float64 // seconds
}

// probeTags reads the metadata of any audio format through ffprobe, which is
// already required for yt-dlp to produce mp3s.
func probeTags(path string) (audioTags, error) {
	out, err := exec.Command("ffprobe", "-v", "quiet", "-print_format", "json", "-show_format", path).Output()
	if err != nil {
		return audioTags{}, err
	}

	var probe struct {
		Format struct {
			Duration string            `json:"duration"`
			Tags     map[string]string `json:"tags"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		return audioTags{}, err
	}

	raw := map[string]string{}
	for key, value := range probe.Format.Tags {
		raw[strings.ToLower(key)] = value
	}
	first := func(keys ...string) string {
		for _, key := range keys {
			if value := strings.TrimSpace(raw[key]); value != "" {
				return value
			}
		}
		return ""
	}

	duration, _ := strconv.ParseFloat(probe.Format.Duration, 64)

	return audioTags{
		Title:       first("title"),
		Artist:      first("artist"),
		Album:       first("album"),
		AlbumArtist: first("album_artist", "albumartist", "album artist"),
		ISRC:        first("isrc", "tsrc"),
		SpotifyID:   first("static_spotify_id", "static spotify id"),
		Track:       leadingNumber(first("track")),
		Disc:        leadingNumber(first("disc")),
		Duration:    duration,
	}, nil
}

func leadingNumber(value string) int {
	number, _ := strconv.Atoi(strings.TrimSpace(strings.SplitN(value, "/", 2)[0]))
	return number
}

// --- playlists --------------------------------------------------------------

type m3u8Entry struct {
	path     string
	duration int
	label    string
}

// playlistFileNames gives every selected playlist a file name, keeping names
// clean unless two playlists actually collide.
func playlistFileNames(playlists []Playlist) map[string]string {
	base := make(map[string]string, len(playlists))
	count := map[string]int{}
	for _, playlist := range playlists {
		name := sanitizeSegment(playlist.Name)
		base[playlist.ID] = name
		count[name]++
	}

	names := make(map[string]string, len(playlists))
	for _, playlist := range playlists {
		name := base[playlist.ID]
		if count[name] > 1 {
			name += " [" + shortID(playlist.ID) + "]"
		}
		names[playlist.ID] = name + ".m3u8"
	}
	return names
}

func shortID(id string) string {
	if len(id) > 6 {
		return id[:6]
	}
	return id
}

// relativePlaylistPath writes paths relative to the playlist file so the whole
// sync folder can be moved or synced without breaking anything.
func relativePlaylistPath(path string) string {
	relative, err := filepath.Rel(playlistsRoot(), path)
	if err != nil {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(relative)
}

func writePlaylistFile(playlist Playlist, fileName string, entries []m3u8Entry) error {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	b.WriteString("#PLAYLIST:" + playlist.Name + "\n")
	for _, entry := range entries {
		fmt.Fprintf(&b, "#EXTINF:%d,%s\n", entry.duration, entry.label)
		b.WriteString(relativePlaylistPath(entry.path) + "\n")
	}

	if err := os.MkdirAll(playlistsRoot(), 0o755); err != nil {
		return err
	}
	target := filepath.Join(playlistsRoot(), fileName)
	temporary := target + ".tmp"
	if err := os.WriteFile(temporary, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(temporary, target)
}

// playlistCoverName is the sidecar image navidrome (and most players) pick up
// next to a playlist file: same base name, next to the m3u8.
func playlistCoverName(fileName string) string {
	return strings.TrimSuffix(fileName, ".m3u8") + ".jpg"
}

// writePlaylistCover stores spotify's playlist artwork beside the playlist file.
// The image is only rewritten when it actually changed, so navidrome's artwork
// cache is not busted for nothing.
func writePlaylistCover(playlist Playlist, fileName string) {
	if len(playlist.Images) == 0 || playlist.Images[0].URL == "" {
		return
	}
	cover, err := fetchBytes(playlist.Images[0].URL)
	if err != nil {
		logf("could not fetch cover for %s: %v", playlist.Name, err)
		return
	}

	path := filepath.Join(playlistsRoot(), playlistCoverName(fileName))
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, cover) {
		return
	}
	if err := os.WriteFile(path, cover, 0o644); err != nil {
		logf("could not write %s: %v", path, err)
		return
	}
	step("cover:", "%s", fromSyncRoot(path))
}

// playlistHealth reports how many of the paths a playlist file points at no
// longer exist. A playlist whose files were replaced by hand is stale even
// though its spotify snapshot did not change.
func playlistHealth(fileName string) (missing, total int) {
	data, err := os.ReadFile(filepath.Join(playlistsRoot(), fileName))
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		total++
		path := line
		if !filepath.IsAbs(path) {
			path = filepath.Join(playlistsRoot(), filepath.FromSlash(path))
		}
		if !fileExists(path) {
			missing++
		}
	}
	return missing, total
}

// --- scanning ---------------------------------------------------------------

// scanLibrary walks the whole library and reports what static can identify.
// It is the only operation that touches every file, which is why it is not part
// of a normal sync: use it after dropping albums in by hand.
func scanLibrary() {
	root := libraryRoot()
	artists, err := os.ReadDir(root)
	if err != nil {
		say("no library at %s yet, run a sync first", root)
		return
	}

	albums, tracks, unidentified := 0, 0, 0
	for _, artist := range artists {
		if !artist.IsDir() || isJunkFile(artist.Name()) {
			continue
		}
		artistFolder := filepath.Join(root, artist.Name())
		entries, err := os.ReadDir(artistFolder)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() || isJunkFile(entry.Name()) {
				continue
			}
			albums++
			folder := filepath.Join(artistFolder, entry.Name())
			files, _ := readAudioFiles(folder)
			if len(files) == 0 {
				say("%s/%s: no audio files", artist.Name(), entry.Name())
				continue
			}
			say("%s/%s", artist.Name(), entry.Name())
			for _, file := range files {
				tracks++
				tags, err := probeTags(file.path)
				if err != nil || (tags.Title == "" && tags.ISRC == "" && tags.SpotifyID == "") {
					unidentified++
					say("  ?  %s", file.base)
					continue
				}
				detail := strings.Join(nonEmpty(
					"title="+tags.Title,
					"isrc="+tags.ISRC,
					"spotify="+shortID(tags.SpotifyID),
				), " ")
				say("  ✓  %s  (%s)", file.base, detail)
			}
		}
	}

	say("")
	say("%d album folder(s), %d track(s), %d not identified by tags", albums, tracks, unidentified)
}

func nonEmpty(values ...string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if !strings.HasSuffix(value, "=") {
			out = append(out, value)
		}
	}
	return out
}
