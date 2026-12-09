package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func withSyncFolder(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	previous := cfg.SyncFolder
	cfg.SyncFolder = root
	t.Cleanup(func() { cfg.SyncFolder = previous })
	return root
}

func testTrack() *Track {
	track := &Track{
		ID:          "spotify-track-id",
		Name:        "Breathe",
		TrackNumber: 2,
		DiscNumber:  1,
		DurationMs:  238000,
		Artists:     []Artist{{Name: "Pink Floyd"}},
	}
	track.Album = Album{
		ID:          "album-id",
		Name:        "The Dark Side of the Moon",
		Artists:     []Artist{{Name: "Pink Floyd"}},
		ReleaseDate: "1973-03-01",
		AlbumType:   "album",
		TotalTracks: 10,
	}
	track.ExternalIDs.ISRC = "GBN9Y1100022"
	return track
}

func TestAlbumFolder(t *testing.T) {
	root := withSyncFolder(t)
	track := testTrack()

	want := filepath.Join(root, "Library", "Pink Floyd", "1973 - The Dark Side of the Moon")
	if got := albumFolder(track); got != want {
		t.Fatalf("albumFolder() = %q, want %q", got, want)
	}

	track.TrackNumber = 4
	track.DiscNumber = 2
	if got, want := trackFileName(track), "2-04 - Breathe"; got != want {
		t.Fatalf("trackFileName() = %q, want %q", got, want)
	}

	track.DiscNumber = 1
	track.TrackNumber = 2
	if got, want := trackFileName(track), "02 - Breathe"; got != want {
		t.Fatalf("trackFileName() = %q, want %q", got, want)
	}
}

func TestCompilationGoesToVariousArtists(t *testing.T) {
	withSyncFolder(t)
	track := testTrack()
	track.Album.AlbumType = "compilation"
	if got := albumArtist(track); got != variousArtists {
		t.Fatalf("albumArtist() = %q, want %q", got, variousArtists)
	}
}

func TestSplitTrackName(t *testing.T) {
	cases := []struct {
		base        string
		disc, track int
		title       string
	}{
		{"02 - Breathe", 0, 2, "Breathe"},
		{"2. Breathe", 0, 2, "Breathe"},
		{"2 Breathe", 0, 2, "Breathe"},
		{"1-02 Breathe", 1, 2, "Breathe"},
		{"Breathe", 0, 0, "Breathe"},
		{"08 - Us and Them (2011 Remaster)", 0, 8, "Us and Them (2011 Remaster)"},
	}
	for _, c := range cases {
		disc, track, title := splitTrackName(c.base)
		if disc != c.disc || track != c.track || title != c.title {
			t.Errorf("splitTrackName(%q) = (%d, %d, %q), want (%d, %d, %q)",
				c.base, disc, track, title, c.disc, c.track, c.title)
		}
	}
}

func TestNormalizeAndCoreTitle(t *testing.T) {
	if got, want := normalizeText("Beyoncé — Halo!"), "beyonce halo"; got != want {
		t.Fatalf("normalizeText() = %q, want %q", got, want)
	}
	if got, want := coreTitle("Breathe (feat. Somebody) [2001 Remaster]"), "breathe"; got != want {
		t.Fatalf("coreTitle() = %q, want %q", got, want)
	}
}

func TestLocateTrackFindsCanonicalFile(t *testing.T) {
	withSyncFolder(t)
	track := testTrack()

	folder := albumFolder(track)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(folder, trackFileName(track)+".mp3")
	if err := os.WriteFile(target, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, ok := locateTrack(track)
	if !ok || got != target {
		t.Fatalf("locateTrack() = %q, %v; want %q, true", got, ok, target)
	}
}

func TestLocateTrackToleratesOtherNaming(t *testing.T) {
	withSyncFolder(t)
	track := testTrack()
	folder := albumFolder(track)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}

	// a rip that named things its own way
	for _, name := range []string{"01 - Speak to Me.flac", "Breathe.flac", "cover.jpg"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got, ok := locateTrack(track)
	if !ok || filepath.Base(got) != "Breathe.flac" {
		t.Fatalf("locateTrack() = %q, %v; want Breathe.flac", got, ok)
	}
}

func TestLocateTrackPrefersLossless(t *testing.T) {
	withSyncFolder(t)
	track := testTrack()
	folder := albumFolder(track)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"02 - Breathe.mp3", "02 - Breathe.flac"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got, ok := locateTrack(track)
	if !ok || filepath.Ext(got) != ".flac" {
		t.Fatalf("locateTrack() = %q, %v; want the flac", got, ok)
	}
}

func TestLocateTrackMissesDifferentAlbum(t *testing.T) {
	withSyncFolder(t)
	track := testTrack()
	folder := filepath.Join(libraryRoot(), "Pink Floyd", "1995 - Pulse")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "02 - Breathe.mp3"), []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got, ok := locateTrack(track); ok {
		t.Fatalf("locateTrack() = %q, true; want a miss", got)
	}
}

func TestWritePlaylistFile(t *testing.T) {
	root := withSyncFolder(t)
	if err := ensureLayout(); err != nil {
		t.Fatal(err)
	}

	playlist := Playlist{ID: "playlist-id", Name: "chill/evening"}
	songPath := filepath.Join(libraryRoot(), "Pink Floyd", "1973 - The Dark Side of the Moon", "02 - Breathe.flac")
	entries := []m3u8Entry{
		{path: songPath, duration: 238, label: "Pink Floyd - Breathe"},
	}
	if err := writePlaylistFile(playlist, "chill evening.m3u8", entries); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(root, "Playlists", "chill evening.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"#EXTM3U",
		"#PLAYLIST:chill/evening",
		"#EXTINF:238,Pink Floyd - Breathe",
		"../Library/Pink Floyd/1973 - The Dark Side of the Moon/02 - Breathe.flac",
		"",
	}, "\n")
	if string(data) != want {
		t.Fatalf("playlist =\n%s\nwant\n%s", data, want)
	}
}

func TestPlaylistFileNamesDisambiguates(t *testing.T) {
	names := playlistFileNames([]Playlist{
		{ID: "aaaaaa1111", Name: "gym"},
		{ID: "bbbbbb2222", Name: "gym"},
		{ID: "cccccc3333", Name: "focus"},
	})
	if got, want := names["cccccc3333"], "focus.m3u8"; got != want {
		t.Fatalf("names[focus] = %q, want %q", got, want)
	}
	if got, want := names["aaaaaa1111"], "gym [aaaaaa].m3u8"; got != want {
		t.Fatalf("names[gym 1] = %q, want %q", got, want)
	}
	if names["aaaaaa1111"] == names["bbbbbb2222"] {
		t.Fatal("colliding playlists got the same file name")
	}
}

func TestSanitizeSegment(t *testing.T) {
	cases := map[string]string{
		"AC/DC":                       "ACDC",
		"  spaced   out  ":            "spaced out",
		"trailing.":                   "trailing",
		"con":                         "con_",
		"a:b*c?d":                     "abcd",
		"The Dark Side of the Moon":   "The Dark Side of the Moon",
		"a very long name":            "a very long name",
		"AC/DC: Back in Black *live*": "ACDC Back in Black live",
	}
	for in, want := range cases {
		if got := sanitizeSegment(in); got != want {
			t.Errorf("sanitizeSegment(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMatchByTagsUsesISRC(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	withSyncFolder(t)
	track := testTrack()

	folder := albumFolder(track)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	// the file name says nothing, only the tags identify it
	target := filepath.Join(folder, "track2.flac")
	cmd := exec.Command("ffmpeg", "-v", "quiet", "-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-metadata", "title=Something Else Entirely",
		"-metadata", "ISRC=GBN9Y1100022",
		target, "-y")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("could not create the test file: %v %s", err, output)
	}

	got, ok := locateTrack(track)
	if !ok || got != target {
		t.Fatalf("locateTrack() = %q, %v; want %q, true", got, ok, target)
	}
}

func TestLocateTrackPrefersUnnumberedFlacOverNumberedMp3(t *testing.T) {
	withSyncFolder(t)
	track := testTrack()
	folder := albumFolder(track)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	// static's own download, and a rip that did not number its files
	for _, name := range []string{"02 - Breathe.mp3", "Breathe.flac"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got, ok := locateTrack(track)
	if !ok || filepath.Ext(got) != ".flac" {
		t.Fatalf("locateTrack() = %q, %v; want the flac", got, ok)
	}
}

func TestPlaylistHealth(t *testing.T) {
	withSyncFolder(t)
	if err := ensureLayout(); err != nil {
		t.Fatal(err)
	}

	folder := filepath.Join(libraryRoot(), "Pink Floyd", "1973 - The Dark Side of the Moon")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(folder, "01 - Speak to Me.mp3")
	second := filepath.Join(folder, "02 - Breathe.mp3")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	playlist := Playlist{ID: "id", Name: "chill"}
	entries := []m3u8Entry{
		{path: first, duration: 68, label: "Pink Floyd - Speak to Me"},
		{path: second, duration: 238, label: "Pink Floyd - Breathe"},
	}
	if err := writePlaylistFile(playlist, "chill.m3u8", entries); err != nil {
		t.Fatal(err)
	}

	if missing, total := playlistHealth("chill.m3u8"); missing != 0 || total != 2 {
		t.Fatalf("playlistHealth() = %d, %d; want 0, 2", missing, total)
	}

	// the user replaced one downloaded track with their own flac
	if err := os.Remove(second); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "02 - Breathe.flac"), []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	if missing, total := playlistHealth("chill.m3u8"); missing != 1 || total != 2 {
		t.Fatalf("playlistHealth() = %d, %d; want 1, 2", missing, total)
	}

	if missing, total := playlistHealth("nope.m3u8"); missing != 0 || total != 0 {
		t.Fatalf("playlistHealth(missing file) = %d, %d; want 0, 0", missing, total)
	}
}

func TestLocateTrackFindsRenamedAlbumFolder(t *testing.T) {
	withSyncFolder(t)
	track := testTrack()

	// the folder was renamed by hand: wrong year, slightly different album name
	folder := filepath.Join(libraryRoot(), "Pink Floyd", "1999 - the dark side of the moon!")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(folder, "02 - Breathe.flac")
	if err := os.WriteFile(target, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, ok := locateTrack(track)
	if !ok || got != target {
		t.Fatalf("locateTrack() = %q, %v; want %q", got, ok, target)
	}
}

func TestLocateTrackFindsRenamedArtistFolder(t *testing.T) {
	withSyncFolder(t)
	track := testTrack()

	folder := filepath.Join(libraryRoot(), "PINK FLOYD", "1973 - The Dark Side of the Moon")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(folder, "02 - Breathe.flac")
	if err := os.WriteFile(target, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, ok := locateTrack(track)
	if !ok || !sameFile(t, got, target) {
		t.Fatalf("locateTrack() = %q, %v; want %q", got, ok, target)
	}
}

// sameFile compares paths by what they are on disk: windows and macos resolve
// "PINK FLOYD" and "Pink Floyd" to the same folder, linux does not.
func sameFile(t *testing.T, a, b string) bool {
	t.Helper()
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

func TestLocateTrackSceneFileNames(t *testing.T) {
	withSyncFolder(t)
	track := testTrack()
	track.Name = "Lil Krazy"
	track.TrackNumber = 1
	track.Album.Name = "Luh Leakyz Vol. 1"
	track.Album.ReleaseDate = "2026-01-09"
	track.Album.Artists = []Artist{{Name: "Yeat"}}
	track.Artists = []Artist{{Name: "Yeat"}}

	folder := albumFolder(track)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	// scene naming, and no readable tags at all
	target := filepath.Join(folder, "01-yeat-lil_krazy-5b1608f7.flac")
	if err := os.WriteFile(target, []byte("not really audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"02-yeat-time_passed-530c27cf.flac", "03-yeat-liv_dis_lyfe-413fb3e9.flac"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("not really audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got, ok := locateTrack(track)
	if !ok || got != target {
		t.Fatalf("locateTrack() = %q, %v; want %q", got, ok, target)
	}
}

func TestLocateTrackIgnoresAmbiguousSceneNames(t *testing.T) {
	withSyncFolder(t)
	track := testTrack()
	track.TrackNumber = 5

	folder := albumFolder(track)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	// both contain "breathe", and neither carries the right track number
	for _, name := range []string{"01-someone-breathe_live-aaaa.flac", "02-someone-breathe_remix-bbbb.flac"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("not really audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if got, ok := locateTrack(track); ok {
		t.Fatalf("locateTrack() = %q, true; want a miss", got)
	}
}

func TestAlbumFolderToleratesDecorationAndVolumeNumbers(t *testing.T) {
	withSyncFolder(t)
	track := testTrack()
	track.Album.Name = "Vol. 1"

	root := libraryRoot()
	for _, name := range []string{"Pink Floyd/2024 - Vol. 10", "Pink Floyd/1999 - vol 1 (deluxe)"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(name)), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	got, ok := resolveAlbumFolder(track)
	want := filepath.Join(root, "Pink Floyd", "1999 - vol 1 (deluxe)")
	if !ok || got != want {
		t.Fatalf("resolveAlbumFolder() = %q, %v; want %q", got, ok, want)
	}
}

func TestLocateTrackPrefersFlacFromSiblingFolder(t *testing.T) {
	withSyncFolder(t)
	track := testTrack()

	// static's own download, exact album name
	canonical := albumFolder(track)
	if err := os.MkdirAll(canonical, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(canonical, "02 - Breathe.mp3"), []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	// the user's reissue, filed next to it under a longer name and with the
	// artist list spelled out in every file name
	sibling := filepath.Join(filepath.Dir(canonical), "1973 - The Dark Side of the Moon (Reissue)")
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	flac := filepath.Join(sibling, "02. Pink Floyd, David Gilmour & Nick Mason - Breathe.flac")
	if err := os.WriteFile(flac, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	if folders := candidateAlbumFolders(track); len(folders) != 2 {
		t.Fatalf("candidateAlbumFolders() = %d folders, want 2", len(folders))
	}

	got, ok := locateTrack(track)
	if !ok || got != flac {
		t.Fatalf("locateTrack() = %q, %v; want the flac %q", got, ok, flac)
	}
}

func TestExplainTrackShowsFoldersAndCandidates(t *testing.T) {
	withSyncFolder(t)
	track := testTrack()

	canonical := albumFolder(track)
	if err := os.MkdirAll(canonical, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(canonical, "02 - Breathe.mp3"), []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(filepath.Dir(canonical), "1973 - The Dark Side of the Moon (Reissue)")
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sibling, "02. Pink Floyd - Breathe.flac"), []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	explainTrack(track, &out)
	report := out.String()

	for _, want := range []string{
		"1973 - The Dark Side of the Moon (1 file, canonical)",
		"1973 - The Dark Side of the Moon (Reissue)",
		"-> Pink Floyd/1973 - The Dark Side of the Moon (Reissue)/02. Pink Floyd - Breathe.flac",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report does not contain %q:\n%s", want, report)
		}
	}
}

func TestParseSpotifyRef(t *testing.T) {
	cases := []struct{ ref, kind, id string }{
		{"https://open.spotify.com/album/0JGOiO34nwfUdDrD612dOp?si=abc123", "album", "0JGOiO34nwfUdDrD612dOp"},
		{"https://open.spotify.com/intl-de/track/4uLU6hMCjMI75M1A2tKUQC", "track", "4uLU6hMCjMI75M1A2tKUQC"},
		{"https://open.spotify.com/playlist/37i9dQZF1DXcBWIGoYBM5M", "playlist", "37i9dQZF1DXcBWIGoYBM5M"},
		{"spotify:album:0JGOiO34nwfUdDrD612dOp", "album", "0JGOiO34nwfUdDrD612dOp"},
		{"4uLU6hMCjMI75M1A2tKUQC", "track", "4uLU6hMCjMI75M1A2tKUQC"},
		{"https://example.com/album/whatever", "", ""},
	}
	for _, c := range cases {
		kind, id := parseSpotifyRef(c.ref)
		if kind != c.kind || id != c.id {
			t.Errorf("parseSpotifyRef(%q) = %q, %q; want %q, %q", c.ref, kind, id, c.kind, c.id)
		}
	}
}

func TestLocateTrackKeepsOriginalOverRemix(t *testing.T) {
	withSyncFolder(t)
	track := testTrack()
	track.Name = "solo"
	track.TrackNumber = 4

	folder := albumFolder(track)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(folder, "04. Fred again.. & BLANCO - solo.flac")
	remix := filepath.Join(folder, "31. solo (KETTAMA remix).flac")
	for _, path := range []string{original, remix} {
		if err := os.WriteFile(path, []byte("audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got, ok := locateTrack(track)
	if !ok || got != original {
		t.Fatalf("locateTrack() = %q, %v; want the original %q", got, ok, original)
	}
}

func TestPlaylistCoverName(t *testing.T) {
	if got, want := playlistCoverName("chill evening.m3u8"), "chill evening.jpg"; got != want {
		t.Fatalf("playlistCoverName() = %q, want %q", got, want)
	}
}

func TestWritePlaylistCover(t *testing.T) {
	root := withSyncFolder(t)
	if err := ensureLayout(); err != nil {
		t.Fatal(err)
	}

	coverA := []byte("cover-a")
	coverB := []byte("cover-b")
	current := coverA

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(current) //nolint:errcheck
	}))
	defer server.Close()

	playlist := Playlist{
		ID:     "id",
		Name:   "chill",
		Images: []Image{{URL: server.URL + "/cover.jpg"}},
	}
	if err := writePlaylistFile(playlist, "chill.m3u8", nil); err != nil {
		t.Fatal(err)
	}
	writePlaylistCover(playlist, "chill.m3u8")

	path := filepath.Join(root, "Playlists", "chill.jpg")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("no cover written: %v", err)
	}
	if data, _ := os.ReadFile(path); !bytes.Equal(data, coverA) {
		t.Fatalf("cover = %q, want %q", data, coverA)
	}

	// an unchanged cover is not rewritten: navidrome busts its artwork cache on
	// the file's mtime, so touching it for nothing would be visible
	writePlaylistCover(playlist, "chill.m3u8")
	if again, err := os.Stat(path); err != nil || !again.ModTime().Equal(info.ModTime()) {
		t.Fatalf("unchanged cover was rewritten")
	}

	// a new cover replaces the old one
	current = coverB
	writePlaylistCover(playlist, "chill.m3u8")
	if data, _ := os.ReadFile(path); !bytes.Equal(data, coverB) {
		t.Fatalf("cover = %q, want %q", data, coverB)
	}

	// a playlist without artwork leaves the folder alone
	writePlaylistCover(Playlist{ID: "x", Name: "noart"}, "noart.m3u8")
	if _, err := os.Stat(filepath.Join(root, "Playlists", "noart.jpg")); !os.IsNotExist(err) {
		t.Fatalf("wrote a cover for a playlist without artwork")
	}
}
