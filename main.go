package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	stdlog "log"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

const version = "v1.2.0"

const banner = "static " + version + "\n"

var (
	stdin     = bufio.NewReader(os.Stdin)
	appFolder string
	cfg       Config
	logger    *stdlog.Logger
	logFile   *os.File

	stderrLogger = stdlog.New(os.Stderr, "", stdlog.LstdFlags)

	autoReconnect bool // set by --reconnect-if-disconnected

	// the cli progress counter, cleared before anything else is printed
	progressVisible bool
	progressWidth   int
)

// Config is the same shape as the old python data.json.
type Config struct {
	SyncFolder        string                    `json:"syncFolder"`
	AccessToken       string                    `json:"accessToken"`
	UserName          string                    `json:"userName"`
	UserID            string                    `json:"userId,omitempty"`
	ClientID          string                    `json:"clientId"`
	ClientSecret      string                    `json:"clientSecret"`
	SelectedPlaylists []map[string]PlaylistMeta `json:"selectedPlaylists"`
}

type PlaylistMeta struct {
	Name       string `json:"name"`
	SnapshotID string `json:"snapshotId"`
}

func main() {
	appFolder = defaultAppFolder()
	if err := os.MkdirAll(appFolder, 0o755); err != nil {
		fmt.Println("could not create data folder:", err)
		return
	}
	initLog()
	if logFile != nil {
		defer logFile.Close()
	}

	cfg = loadConfig()

	if len(os.Args) > 1 {
		runCLI(os.Args[1:])
		return
	}

	logf("starting")
	if err := runTUI(); err != nil {
		fmt.Println("tui error:", err)
	}
}

// --- cli --------------------------------------------------------------------

func runCLI(args []string) {
	switch args[0] {
	case "help", "--help", "-h":
		printHelp()

	case "sync":
		fs := flag.NewFlagSet("sync", flag.ExitOnError)
		reconnect := fs.Bool("reconnect-if-disconnected", false, "reconnect automatically if the spotify token expired")
		openBrowser := fs.Bool("auto-open-browser-link", false, "open the spotify login link in your browser")
		fs.Parse(args[1:])
		autoReconnect = *reconnect
		syncPlaylists(*openBrowser)

	case "reset-snapshots", "reset":
		resetSnapshotIDs()

	case "scan":
		scanLibrary()

	case "explain":
		explainSpotify(args[1:])

	case "rebuild", "rebuild-playlists":
		rebuildPlaylists()

	case "playlists":
		fs := flag.NewFlagSet("playlists", flag.ExitOnError)
		listOnly := fs.Bool("list", false, "only list the playlists, don't change the selection")
		reconnect := fs.Bool("reconnect-if-disconnected", false, "reconnect automatically if the spotify token expired")
		openBrowser := fs.Bool("auto-open-browser-link", false, "open the spotify login link in your browser")
		fs.Parse(args[1:])
		autoReconnect = *reconnect
		selectPlaylists(*listOnly, fs.Args(), *openBrowser)

	case "folder":
		fs := flag.NewFlagSet("folder", flag.ExitOnError)
		fs.Parse(args[1:])
		if fs.NArg() > 0 {
			setSyncFolder(fs.Arg(0))
		} else {
			say("sync folder: %s", display(cfg.SyncFolder))
		}

	case "connect":
		fs := flag.NewFlagSet("connect", flag.ExitOnError)
		clientID := fs.String("client-id", "", "spotify client id")
		clientSecret := fs.String("client-secret", "", "spotify client secret")
		openBrowser := fs.Bool("auto-open-browser-link", false, "open the spotify login link in your browser")
		fs.Parse(args[1:])
		connectSpotify(*clientID, *clientSecret, *openBrowser)

	case "open":
		target := "sync"
		if len(args) > 1 {
			target = args[1]
		}
		openTarget(target)

	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", args[0])
		printHelp()
		os.Exit(1)
	}
}

func printHelp() {
	fmt.Printf(`static %s - a local copy of your spotify, statically stored

usage:
  static                          open the interactive menu
  static help                     show this help
  static sync [flags]             sync all selected playlists
  static scan                     report what the library holds
  static explain <spotify link>   show why a track did or did not match
  static rebuild-playlists        re-point every playlist at the library
  static reset-snapshots          force every playlist to sync again
  static playlists [flags] [n...] choose playlists (numbers from the list)
  static folder [path]            show or set the sync folder
  static connect [flags]          connect your spotify account
  static open [sync|data]         open the sync folder or the data folder

flags:
  sync, playlists
    --reconnect-if-disconnected   reconnect automatically when the token expired
    --auto-open-browser-link      open the spotify login link in your browser
  playlists
    --list                        only list playlists, don't change the selection
  connect
    --client-id <id>              spotify client id
    --client-secret <secret>      spotify client secret
    --auto-open-browser-link      open the spotify login link in your browser

examples:
  static sync
  static sync --reconnect-if-disconnected --auto-open-browser-link
  static scan
  static explain https://open.spotify.com/album/0JGOiO34nwfUdDrD612dOp
  static rebuild-playlists
  static playlists --list
  static playlists 1 3 4
  static folder ~/Music/spotify
  static connect --auto-open-browser-link

config: %s
log:    %s
`, version, filepath.Join(appFolder, "data.json"), filepath.Join(appFolder, "static.log"))
}

func connectSpotify(clientID, clientSecret string, openBrowser bool) {
	if (clientID == "") != (clientSecret == "") {
		say("provide both --client-id and --client-secret")
		return
	}

	if clientID != "" {
		cfg.ClientID = clientID
		cfg.ClientSecret = clientSecret
		saveConfig()
	}

	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		if !setupClient(false) {
			return
		}
	}

	setupUser(true, openBrowser)
}

func setSyncFolder(path string) {
	path = expandHome(path)
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		say("not an existing directory: %s", path)
		return
	}

	cfg.SyncFolder = path
	saveConfig()
	say("sync folder set to %s", path)
}

func openTarget(target string) {
	switch target {
	case "sync":
		if cfg.SyncFolder == "" {
			say("no sync folder is set")
			return
		}
		openFolder(cfg.SyncFolder)
	case "data":
		openFolder(appFolder)
	default:
		say("unknown target %q (use sync or data)", target)
	}
}

// --- config -----------------------------------------------------------------

func loadConfig() Config {
	var c Config
	data, err := os.ReadFile(filepath.Join(appFolder, "data.json"))
	if err != nil {
		c.SelectedPlaylists = []map[string]PlaylistMeta{}
		writeConfig(c)
		return c
	}
	if err := json.Unmarshal(data, &c); err != nil {
		logf("could not parse data.json: %v", err)
	}
	if c.SelectedPlaylists == nil {
		c.SelectedPlaylists = []map[string]PlaylistMeta{}
	}
	return c
}

func saveConfig() {
	writeConfig(cfg)
}

func writeConfig(c Config) {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		logf("could not encode config: %v", err)
		return
	}
	if err := os.WriteFile(filepath.Join(appFolder, "data.json"), append(data, '\n'), 0o644); err != nil {
		logf("could not write data.json: %v", err)
	}
}

func resetSnapshotIDs() {
	for _, playlist := range cfg.SelectedPlaylists {
		for id, meta := range playlist {
			meta.SnapshotID = ""
			playlist[id] = meta
		}
	}
	saveConfig()
	say("snapshot ids reset, the next sync will check every playlist again")
}

// --- small helpers ----------------------------------------------------------

func defaultAppFolder() string {
	switch runtime.GOOS {
	case "darwin":
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Application Support", "static")
	case "windows":
		return filepath.Join(os.Getenv("APPDATA"), "static")
	default:
		if dir := os.Getenv("XDG_DATA_HOME"); dir != "" {
			return filepath.Join(dir, "static")
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".local", "share", "static")
	}
}

func initLog() {
	f, err := os.OpenFile(filepath.Join(appFolder, "static.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	logFile = f
	logger = stdlog.New(f, "", stdlog.LstdFlags)
}

func sendToTUI(msg string) bool {
	if tuiProgram == nil {
		return false
	}
	tuiProgram.Send(tuiLogMsg(msg))
	return true
}

func logf(format string, args ...any) {
	msg := cleanText(fmt.Sprintf(format, args...))
	if logger != nil {
		logger.Print(msg)
	}
	if !sendToTUI(msg) {
		clearProgress()
		stderrLogger.Print(msg)
	}
}

func say(format string, args ...any) {
	msg := cleanText(fmt.Sprintf(format, args...))
	if !sendToTUI(msg) {
		clearProgress()
		fmt.Println(msg)
	}
}

// stepWidth is the column the content of a step line starts at.
const stepWidth = 14

// step logs a labelled line with the label padded to a fixed column, so that
// consecutive steps line up instead of drifting with tab stops.
func step(label, format string, args ...any) {
	content := fmt.Sprintf(format, args...)
	if len(label)+1 >= stepWidth {
		logf("%s %s", label, content)
		return
	}
	logf("%-*s %s", stepWidth, label, content)
}

// ansiEscape matches the colour codes yt-dlp and friends can leave in their
// output.
var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

// cleanText strips the control characters that captured command output carries
// (yt-dlp draws its progress with carriage returns) before they reach the log
// or the tui.
func cleanText(text string) string {
	text = ansiEscape.ReplaceAllString(text, "")
	return strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\t':
			return r
		}
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, text)
}

func display(value string) string {
	if value == "" {
		return "None"
	}
	return value
}

func ask(question string) string {
	answer, _ := askOK(question)
	return answer
}

func askOK(question string) (string, bool) {
	fmt.Print(question)
	return readLine()
}

func readLine() (string, bool) {
	line, err := stdin.ReadString('\n')
	if err != nil && line == "" {
		return "", false
	}
	return strings.TrimSpace(line), true
}

func expandHome(path string) string {
	path = strings.TrimSpace(path)
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, path[1:])
	}
	return path
}

func randomString() string {
	const chars = "abcdefghijklmnopqrstuvwxyz0123456789"
	out := make([]byte, 10)
	for i := range out {
		out[i] = chars[rand.IntN(len(chars))]
	}
	return string(out)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// cookieFile returns the first cookies.txt found in the data folder or cwd.
func cookieFile() string {
	for _, path := range []string{filepath.Join(appFolder, "cookies.txt"), "cookies.txt"} {
		if fileExists(path) {
			return path
		}
	}
	return ""
}

func sanitizeFilename(name string) string {
	replacer := strings.NewReplacer(
		"<", "", ">", "", ":", "", `"`, "", "/", "", `\`, "", "|", "", "?", "", "*", "",
	)
	name = replacer.Replace(name)
	name = strings.Map(func(r rune) rune {
		if r < 32 {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	name = strings.Trim(name, ".")
	if len(name) > 200 {
		name = name[:200]
	}
	if name == "" {
		name = "unknown"
	}
	return name
}

func isJunkFile(name string) bool {
	return name == ".DS_Store" ||
		strings.HasSuffix(name, ".part") ||
		strings.HasSuffix(name, ".ytdl") ||
		strings.HasSuffix(name, ".jpg")
}

func openFolder(path string) {
	path = expandHome(path)
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", "-R", path)
	case "windows":
		cmd = exec.Command("explorer", path)
	default:
		cmd = exec.Command("xdg-open", path)
	}
	if err := cmd.Start(); err != nil {
		logf("could not open %s: %v", path, err)
	}
}

func openURL(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		logf("could not open %s: %v", url, err)
	}
}

func tail(text string, lines int) string {
	// progress bars are separated by carriage returns, treat them as lines too
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")

	var parts []string
	for _, line := range strings.Split(text, "\n") {
		if line = cleanText(strings.TrimSpace(line)); line != "" {
			parts = append(parts, line)
		}
	}
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return strings.Join(parts, "\n")
}

func showProgress(done, total int) {
	if tuiProgram != nil {
		tuiProgram.Send(tuiProgressMsg{done: done, total: total})
		return
	}

	line := fmt.Sprintf("(%d)", done)
	if total > 0 {
		line = fmt.Sprintf("(%d/%d)", done, total)
	}
	fmt.Printf("\r%s", line)
	if short := progressWidth - len(line); short > 0 {
		fmt.Print(strings.Repeat(" ", short))
	}
	progressVisible, progressWidth = true, len(line)
}

func progressDone() {
	if tuiProgram != nil {
		return
	}
	clearProgress()
	fmt.Println()
}

// clearProgress erases the line the progress counter sits on, so a log line
// never lands on top of it and leaves half a counter behind.
func clearProgress() {
	if tuiProgram != nil || !progressVisible {
		return
	}
	fmt.Printf("\r%s\r", strings.Repeat(" ", progressWidth))
	progressVisible, progressWidth = false, 0
}
