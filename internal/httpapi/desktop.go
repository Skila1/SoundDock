package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	cryptox "github.com/sounddock/sounddock/internal/crypto"
)

// SoundDock Desktop: a small app built into the server image for each system.
// Each download carries this server's address, stamped in at download time,
// and signs in by showing a code the person approves in their browser.

// desktopStampMarker is followed by desktopStampSize filler bytes in every
// desktop build; the server overwrites them with its own address.
const (
	desktopStampMarker = "SDDESKTOP-SERVER:"
	desktopStampSize   = 512
)

// desktopScopes is what a desktop sign-in token may do, on top of the
// person's own permissions.
var desktopScopes = []string{"party.dj", "tracks.read", "tracks.stream"}

type desktopBuild struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	File     string `json:"-"`
	Download string `json:"filename"`
	Kind     string `json:"-"` // exe, app, bin
}

var desktopBuilds = []desktopBuild{
	{ID: "windows-amd64", Label: "Windows", File: "sounddock-desktop-windows-amd64.exe", Download: "SoundDock Desktop.exe", Kind: "exe"},
	{ID: "darwin-arm64", Label: "Mac (Apple silicon)", File: "sounddock-desktop-darwin-arm64", Download: "SoundDock Desktop (Apple silicon).zip", Kind: "app"},
	{ID: "darwin-amd64", Label: "Mac (Intel)", File: "sounddock-desktop-darwin-amd64", Download: "SoundDock Desktop (Intel Mac).zip", Kind: "app"},
	{ID: "linux-amd64", Label: "Linux", File: "sounddock-desktop-linux-amd64", Download: "sounddock-desktop-linux.zip", Kind: "bin"},
}

func (s *Server) desktopDir() string {
	if d := os.Getenv("SD_DESKTOP_DIR"); d != "" {
		return d
	}
	return "/usr/local/share/sounddock/desktop"
}

func canDJ(r *http.Request) bool {
	u := currentUser(r)
	return u != nil && (u.IsAdmin || slices.Contains(u.Permissions, "party.dj"))
}

// desktopDownloads lists the builds this server has.
func (s *Server) desktopDownloads(w http.ResponseWriter, r *http.Request) {
	out := []desktopBuild{}
	for _, b := range desktopBuilds {
		if _, err := os.Stat(filepath.Join(s.desktopDir(), b.File)); err == nil {
			out = append(out, b)
		}
	}
	writeJSON(w, 200, map[string]any{"builds": out, "allowed": canDJ(r), "server": s.absURL(r)})
}

// stampDesktop writes the server address into a desktop build.
func stampDesktop(bin []byte, server string) ([]byte, error) {
	if len(server) > desktopStampSize {
		return nil, errors.New("server address is too long")
	}
	marker := []byte(desktopStampMarker)
	fill := bytes.Repeat([]byte("#"), desktopStampSize)
	slot := append(append([]byte{}, marker...), fill...)
	if !bytes.Contains(bin, slot) {
		return nil, errors.New("desktop build has no address slot")
	}
	stamp := append(append(append([]byte{}, marker...), server...), bytes.Repeat([]byte("#"), desktopStampSize-len(server))...)
	return bytes.ReplaceAll(bin, slot, stamp), nil
}

func (s *Server) desktopDownload(w http.ResponseWriter, r *http.Request) {
	if !canDJ(r) {
		writeErr(w, 403, "forbidden", "your groups do not include DJ from Spotify")
		return
	}
	id := chi.URLParam(r, "build")
	var build *desktopBuild
	for i := range desktopBuilds {
		if desktopBuilds[i].ID == id {
			build = &desktopBuilds[i]
		}
	}
	if build == nil {
		writeErr(w, 404, "not_found", "no such desktop build")
		return
	}
	bin, err := os.ReadFile(filepath.Join(s.desktopDir(), build.File))
	if err != nil {
		writeErr(w, 404, "not_found", "this server was built without SoundDock Desktop for "+build.Label)
		return
	}
	stamped, err := stampDesktop(bin, s.absURL(r))
	if err != nil {
		writeErr(w, 500, "desktop", err.Error())
		return
	}
	body := stamped
	ctype := "application/octet-stream"
	switch build.Kind {
	case "app":
		// The logo for the .app, made by the image build; the bundle works without it.
		icns, _ := os.ReadFile(filepath.Join(s.desktopDir(), "SoundDock.icns"))
		if body, err = zipMacApp(stamped, icns); err != nil {
			writeErr(w, 500, "desktop", err.Error())
			return
		}
		ctype = "application/zip"
	case "bin":
		if body, err = zipSingle("sounddock-desktop", stamped); err != nil {
			writeErr(w, 500, "desktop", err.Error())
			return
		}
		ctype = "application/zip"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", build.Download))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

func zipSingle(name string, bin []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	h := &zip.FileHeader{Name: name, Method: zip.Deflate}
	h.SetMode(0o755)
	f, err := zw.CreateHeader(h)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(bin); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

const macInfoPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleName</key><string>SoundDock Desktop</string>
<key>CFBundleIdentifier</key><string>app.sounddock.desktop</string>
<key>CFBundleExecutable</key><string>sounddock-desktop</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleIconFile</key><string>SoundDock</string>
<key>CFBundleShortVersionString</key><string>1.0</string>
<key>LSUIElement</key><true/>
<key>NSAppleEventsUsageDescription</key><string>SoundDock Desktop reads what Spotify is playing and mutes it while you DJ.</string>
</dict></plist>
`

// zipMacApp wraps a Mac build in a minimal .app bundle, with its icon if there is one.
func zipMacApp(bin, icns []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, mode os.FileMode, data []byte) error {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(mode)
		f, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		return err
	}
	if err := add("SoundDock Desktop.app/Contents/Info.plist", 0o644, []byte(macInfoPlist)); err != nil {
		return nil, err
	}
	if err := add("SoundDock Desktop.app/Contents/MacOS/sounddock-desktop", 0o755, bin); err != nil {
		return nil, err
	}
	if len(icns) > 0 {
		if err := add("SoundDock Desktop.app/Contents/Resources/SoundDock.icns", 0o644, icns); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// --- Signing in ---

const pairAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func pairCode() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, 0, 9)
	for i, c := range b {
		if i == 4 {
			out = append(out, '-')
		}
		out = append(out, pairAlphabet[int(c)%len(pairAlphabet)])
	}
	return string(out), nil
}

// desktopPairStart is called by the app: it gets a code to show and a secret
// to collect its token with.
func (s *Server) desktopPairStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DeviceName string `json:"device_name"`
	}
	_ = decodeJSON(r, &body)
	name := strings.TrimSpace(body.DeviceName)
	if len([]rune(name)) > 64 {
		name = string([]rune(name)[:64])
	}
	code, err := pairCode()
	if err != nil {
		writeErr(w, 500, "pair", err.Error())
		return
	}
	secret, err := cryptox.RandomToken(32)
	if err != nil {
		writeErr(w, 500, "pair", err.Error())
		return
	}
	ctx := r.Context()
	_, _ = s.Pool.Exec(ctx, `DELETE FROM desktop_pairings WHERE expires_at < now()`)
	if _, err := s.Pool.Exec(ctx, `
		INSERT INTO desktop_pairings (code, poll_hash, device_name, expires_at) VALUES ($1,$2,$3, now() + interval '10 minutes')`,
		code, cryptox.HashToken(secret), name); err != nil {
		writeErr(w, 500, "pair", err.Error())
		return
	}
	writeJSON(w, 201, map[string]any{
		"code": code, "poll_secret": secret, "expires_in": 600,
		"approve_url": s.absURL(r) + "/desktop?code=" + code,
	})
}

// desktopPairPoll hands the app its token once the code is approved.
func (s *Server) desktopPairPoll(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PollSecret string `json:"poll_secret"`
	}
	if err := decodeJSON(r, &body); err != nil || body.PollSecret == "" {
		writeErr(w, 400, "invalid", "poll_secret required")
		return
	}
	ctx := r.Context()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	defer tx.Rollback(ctx)
	var code, device string
	var userID *uuid.UUID
	var expires time.Time
	err = tx.QueryRow(ctx, `SELECT code, device_name, user_id, expires_at FROM desktop_pairings WHERE poll_hash=$1 FOR UPDATE`,
		cryptox.HashToken(body.PollSecret)).Scan(&code, &device, &userID, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, 410, map[string]any{"status": "gone", "message": "that code was turned down or has expired"})
		return
	}
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	if time.Now().After(expires) {
		_, _ = tx.Exec(ctx, `DELETE FROM desktop_pairings WHERE code=$1`, code)
		_ = tx.Commit(ctx)
		writeJSON(w, 410, map[string]any{"status": "gone", "message": "that code has expired"})
		return
	}
	if userID == nil {
		writeJSON(w, 202, map[string]any{"status": "waiting"})
		return
	}
	token, err := s.issueDesktopToken(ctx, tx, *userID, device)
	if err != nil {
		writeErr(w, 500, "pair", err.Error())
		return
	}
	_, _ = tx.Exec(ctx, `DELETE FROM desktop_pairings WHERE code=$1`, code)
	var username string
	_ = tx.QueryRow(ctx, `SELECT username FROM users WHERE id=$1`, *userID).Scan(&username)
	if err := tx.Commit(ctx); err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	s.Audit.Event(ctx, userID, "desktop.signin", device, r.RemoteAddr, nil)
	writeJSON(w, 200, map[string]any{"status": "approved", "token": token, "username": username})
}

func (s *Server) issueDesktopToken(ctx context.Context, tx pgx.Tx, userID uuid.UUID, device string) (string, error) {
	secret, err := cryptox.RandomToken(32)
	if err != nil {
		return "", err
	}
	plain := patTokenPrefix + secret
	name := "SoundDock Desktop"
	if device != "" {
		name += " (" + device + ")"
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO personal_access_tokens (user_id, name, prefix, secret_hash, scopes) VALUES ($1,$2,$3,$4,$5)`,
		userID, name, patPrefix(plain), cryptox.HashToken(plain), desktopScopes)
	return plain, err
}

// desktopPairGet shows the signed-in person which device a code belongs to.
func (s *Server) desktopPairGet(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(chi.URLParam(r, "code")))
	var device string
	var approved bool
	err := s.Pool.QueryRow(r.Context(), `
		SELECT device_name, user_id IS NOT NULL FROM desktop_pairings WHERE code=$1 AND expires_at > now()`, code).Scan(&device, &approved)
	if err != nil {
		writeErr(w, 404, "not_found", "that code has expired or was already used")
		return
	}
	writeJSON(w, 200, map[string]any{"code": code, "device_name": device, "approved": approved, "allowed": canDJ(r)})
}

func (s *Server) desktopPairApprove(w http.ResponseWriter, r *http.Request) {
	if !canDJ(r) {
		writeErr(w, 403, "forbidden", "your groups do not include DJ from Spotify")
		return
	}
	code := strings.ToUpper(strings.TrimSpace(chi.URLParam(r, "code")))
	u := currentUser(r)
	tag, err := s.Pool.Exec(r.Context(), `
		UPDATE desktop_pairings SET user_id=$2 WHERE code=$1 AND user_id IS NULL AND expires_at > now()`, code, u.ID)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		writeErr(w, 404, "not_found", "that code has expired or was already used")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) desktopPairDeny(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(chi.URLParam(r, "code")))
	_, _ = s.Pool.Exec(r.Context(), `DELETE FROM desktop_pairings WHERE code=$1 AND user_id IS NULL`, code)
	writeJSON(w, 200, map[string]bool{"ok": true})
}
