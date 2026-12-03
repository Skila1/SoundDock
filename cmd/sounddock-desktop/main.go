// Command sounddock-desktop is SoundDock Desktop: it watches what Spotify is
// playing on this computer and DJs the same songs into SoundDock, muting
// Spotify while it does. Each download is stamped with the address of the
// SoundDock server it came from (see stamp.go).
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

//go:embed ui.html
var uiHTML []byte

//go:embed icon.png
var iconPNG []byte

type config struct {
	Server   string `json:"server"`
	Token    string `json:"token,omitempty"`
	Username string `json:"username,omitempty"`
	DJ       bool   `json:"dj"`
}

type pairing struct {
	Code       string `json:"code"`
	ApproveURL string `json:"approve_url"`
	Error      string `json:"error,omitempty"`
}

type app struct {
	server  string
	dir     string
	secret  string
	spotify spotifyReader
	client  *http.Client

	mu       sync.Mutex
	cfg      config
	now      spotifyState
	status   string
	message  string
	target   string
	muted    bool
	inflight bool
	pair     *pairing
	lastSent time.Time
	sent     spotifyState
	closing  *time.Timer
	quit     chan struct{}
	noWindow bool
}

func main() {
	devServer := flag.String("server", "", "SoundDock address (development builds only)")
	noWindow := flag.Bool("no-window", false, "do not open a window; print its address instead (for testing)")
	flag.Parse()
	server := stampedServer()
	if server == "" {
		server = strings.TrimRight(*devServer, "/")
	}
	if server == "" {
		server = strings.TrimRight(os.Getenv("SD_DESKTOP_SERVER"), "/")
	}
	if server == "" {
		fmt.Fprintln(os.Stderr, "This copy of SoundDock Desktop has no server address. Download it from your SoundDock server.")
		os.Exit(2)
	}
	base, _ := os.UserConfigDir()
	dir := filepath.Join(base, "SoundDock Desktop")
	_ = os.MkdirAll(dir, 0o700)
	if f, err := os.OpenFile(filepath.Join(dir, "desktop.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); err == nil {
		log.SetOutput(f)
	}

	// One copy at a time: a second launch just shows the first one's window.
	if url, err := os.ReadFile(filepath.Join(dir, "window.url")); err == nil {
		c := http.Client{Timeout: time.Second}
		if resp, err := c.Get(strings.TrimSpace(string(url)) + "api/ping"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				openWindow(strings.TrimSpace(string(url)))
				return
			}
		}
	}

	a := &app{server: server, dir: dir, client: &http.Client{Timeout: 100 * time.Second}, quit: make(chan struct{}), status: "off"}
	a.noWindow = *noWindow
	a.load()
	// DJ starts off each launch, so private listening is never shared by surprise.
	a.cfg.DJ = false
	a.secret = randomHex(16)
	a.spotify = newSpotifyReader()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	url := fmt.Sprintf("http://%s/%s/", ln.Addr().String(), a.secret)
	_ = os.WriteFile(filepath.Join(dir, "window.url"), []byte(url), 0o600)
	go func() { _ = http.Serve(ln, a.routes()) }()
	go a.loop()
	if *noWindow {
		fmt.Println(url)
	} else {
		openWindow(url)
	}
	log.Printf("SoundDock Desktop for %s is running", server)
	<-a.quit
	a.shutdown()
	_ = os.Remove(filepath.Join(dir, "window.url"))
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// --- Settings, kept per server so a copy from another server starts fresh ---

func (a *app) cfgPath() string { return filepath.Join(a.dir, "settings.json") }

func (a *app) load() {
	var c config
	if b, err := os.ReadFile(a.cfgPath()); err == nil && json.Unmarshal(b, &c) == nil && c.Server == a.server {
		a.cfg = c
	}
	a.cfg.Server = a.server
}

func (a *app) saveLocked() {
	b, _ := json.MarshalIndent(a.cfg, "", "  ")
	_ = os.WriteFile(a.cfgPath(), b, 0o600)
}

// --- Talking to SoundDock ---

func (a *app) api(ctx context.Context, method, path string, body any) (int, map[string]any, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.server+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "SoundDock-Desktop/1")
	a.mu.Lock()
	tok := a.cfg.Token
	a.mu.Unlock()
	if tok != "" && !strings.HasPrefix(path, "/api/v1/public/") {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
	return resp.StatusCode, out, nil
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

// startPairing asks SoundDock for a code and opens the page to approve it.
func (a *app) startPairing() {
	host, _ := os.Hostname()
	code, out, err := a.api(context.Background(), "POST", "/api/v1/public/desktop/pair", map[string]any{"device_name": host})
	if err != nil || code != 201 {
		a.mu.Lock()
		a.pair = &pairing{Error: "Could not reach SoundDock to sign in."}
		a.mu.Unlock()
		return
	}
	p := &pairing{Code: str(out, "code"), ApproveURL: str(out, "approve_url")}
	secret := str(out, "poll_secret")
	a.mu.Lock()
	a.pair = p
	a.mu.Unlock()
	if !a.noWindow {
		openURL(p.ApproveURL)
	}
	deadline := time.Now().Add(10 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(2 * time.Second)
		a.mu.Lock()
		current := a.pair == p
		a.mu.Unlock()
		if !current {
			return
		}
		code, out, err := a.api(context.Background(), "POST", "/api/v1/public/desktop/pair/poll", map[string]any{"poll_secret": secret})
		if err != nil || code == 202 {
			continue
		}
		a.mu.Lock()
		if code == 200 && str(out, "token") != "" {
			a.cfg.Token, a.cfg.Username = str(out, "token"), str(out, "username")
			a.pair = nil
			a.saveLocked()
		} else {
			a.pair = &pairing{Error: "That sign-in was turned down or ran out of time. Try again."}
		}
		a.mu.Unlock()
		return
	}
	a.mu.Lock()
	if a.pair == p {
		a.pair = &pairing{Error: "Sign-in ran out of time. Try again."}
	}
	a.mu.Unlock()
}

// --- Following Spotify ---

func (a *app) loop() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-a.quit:
			return
		case <-t.C:
		}
		st := a.spotify.Read()
		a.mu.Lock()
		a.now = st
		on := a.cfg.DJ && a.cfg.Token != ""
		send := on && !a.inflight && a.shouldSendLocked(st)
		if send {
			a.inflight = true
			a.lastSent, a.sent = time.Now(), st
		}
		if on && !send && !st.Running && !a.inflight && a.status == "starting" {
			// Spotify isn't open, so there is nothing to report yet.
			a.status, a.message = "idle", ""
		}
		a.mu.Unlock()
		if !on {
			a.setMuted(false)
			continue
		}
		if send {
			go a.report(st)
		}
	}
}

// shouldSendLocked sends on any change Spotify makes, and every 8 seconds
// so SoundDock knows the DJ is still there.
func (a *app) shouldSendLocked(st spotifyState) bool {
	prev := a.sent
	since := time.Since(a.lastSent)
	if since > 8*time.Second {
		return st.Running || prev.Running
	}
	if st.TrackKey != prev.TrackKey || st.Playing != prev.Playing || st.Running != prev.Running {
		return true
	}
	expect := prev.PositionMS
	if prev.Playing {
		expect += int(since / time.Millisecond)
	}
	d := st.PositionMS - expect
	return d > 3000 || d < -3000
}

func (a *app) report(st spotifyState) {
	defer func() {
		a.mu.Lock()
		a.inflight = false
		a.mu.Unlock()
	}()
	body := map[string]any{
		"source": "spotify", "playing": st.Playing && st.Running, "title": st.Title, "artists": st.Artists,
		"album": st.Album, "duration_ms": st.DurationMS, "position_ms": st.PositionMS, "track_key": st.TrackKey,
	}
	if !st.Running {
		body["title"] = ""
	}
	code, out, err := a.api(context.Background(), "POST", "/api/v1/me/dj/now-playing", body)
	status, msg := str(out, "status"), str(out, "message")
	switch {
	case err != nil:
		status, msg = "offline", "Can't reach SoundDock right now."
	case code == 401:
		a.mu.Lock()
		a.cfg.Token, a.cfg.Username, a.cfg.DJ = "", "", false
		a.saveLocked()
		a.mu.Unlock()
		status, msg = "signed_out", "You were signed out. Sign in again to DJ."
	case code == 403:
		status, msg = "blocked", "Your SoundDock groups don't include DJ from Spotify."
	case status == "":
		status = "error"
		if msg == "" {
			msg = fmt.Sprintf("SoundDock answered %d.", code)
		}
	}
	target := ""
	if t, ok := out["target"].(map[string]any); ok {
		target = str(t, "name")
	}
	if h, ok := out["holder"].(map[string]any); ok && status == "busy" {
		msg = str(h, "name") + " is DJing here, and their group is the same as or higher than yours."
	}
	a.mu.Lock()
	a.status, a.message = status, msg
	if target != "" {
		a.target = target
	}
	if status == "not_found" || status == "busy" || status == "blocked" || status == "error" {
		// Let the next report try again soon instead of waiting for a song change.
		a.sent.TrackKey = ""
	}
	a.mu.Unlock()
	switch status {
	case "playing", "paused", "working":
		a.setMuted(true)
	default:
		a.setMuted(false)
	}
}

func (a *app) setMuted(m bool) {
	a.mu.Lock()
	same := a.muted == m
	a.mu.Unlock()
	if same {
		return
	}
	if err := a.spotify.SetMuted(m); err != nil {
		log.Print(err)
		return
	}
	a.mu.Lock()
	a.muted = m
	a.mu.Unlock()
}

func (a *app) stopDJ() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, _ = a.api(ctx, "DELETE", "/api/v1/me/dj", nil)
	a.setMuted(false)
	a.mu.Lock()
	a.status, a.message, a.sent = "off", "", spotifyState{}
	a.mu.Unlock()
}

func (a *app) shutdown() {
	a.mu.Lock()
	dj := a.cfg.DJ && a.cfg.Token != ""
	a.mu.Unlock()
	if dj {
		a.stopDJ()
	}
	a.setMuted(false)
	a.spotify.Close()
}

// --- The window: a small page served only to this computer ---

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	p := "/" + a.secret + "/"
	mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != p {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(uiHTML)
	})
	mux.HandleFunc(p+"icon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "max-age=86400")
		_, _ = w.Write(iconPNG)
	})
	mux.HandleFunc(p+"api/ping", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc(p+"api/state", a.handleState)
	mux.HandleFunc(p+"api/action", a.handleAction)
	return mux
}

func (a *app) handleState(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	if a.closing != nil {
		a.closing.Stop()
		a.closing = nil
	}
	out := map[string]any{
		"server": a.server, "signed_in": a.cfg.Token != "", "username": a.cfg.Username, "dj": a.cfg.DJ,
		"spotify": a.now, "status": a.status, "message": a.message, "target": a.target, "muted": a.muted, "pairing": a.pair,
	}
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (a *app) handleAction(w http.ResponseWriter, r *http.Request) {
	// Only this page may act: it sends a header other sites cannot set
	// without a preflight this server never answers.
	if r.Method != http.MethodPost || r.Header.Get("X-SoundDock-Desktop") != "1" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var body struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	switch body.Action {
	case "sign_in":
		go a.startPairing()
	case "cancel_sign_in":
		a.mu.Lock()
		a.pair = nil
		a.mu.Unlock()
	case "sign_out":
		a.stopDJ()
		a.mu.Lock()
		a.cfg.Token, a.cfg.Username, a.cfg.DJ = "", "", false
		a.saveLocked()
		a.mu.Unlock()
	case "dj_on", "dj_off":
		a.mu.Lock()
		a.cfg.DJ = body.Action == "dj_on"
		a.sent, a.lastSent = spotifyState{}, time.Time{}
		a.status = "starting"
		a.saveLocked()
		a.mu.Unlock()
		if body.Action == "dj_off" {
			a.stopDJ()
		}
	case "open_sounddock":
		openWindow(a.server)
	case "closing":
		// The window is closing or reloading: quit unless it comes back.
		a.mu.Lock()
		if a.closing == nil {
			a.closing = time.AfterFunc(6*time.Second, func() { a.quitOnce() })
		}
		a.mu.Unlock()
	case "quit":
		go a.quitOnce()
	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

var quitOnce sync.Once

func (a *app) quitOnce() { quitOnce.Do(func() { close(a.quit) }) }
