package main

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

// On a Mac, the Spotify app answers AppleScript. The first time, macOS asks
// whether SoundDock Desktop may control Spotify.

const readAppleScript = `
if application "Spotify" is running then
	tell application "Spotify"
		set st to player state as string
		if st is "stopped" then return "stopped"
		set t to current track
		return (name of t) & tab & (artist of t) & tab & (album of t) & tab & (id of t) & tab & ((duration of t) as integer) & tab & (((player position) * 1000) as integer) & tab & st
	end tell
else
	return "none"
end if
`

type macReader struct {
	mu      sync.Mutex
	restore int // Spotify's volume before muting, or -1
}

func newSpotifyReader() spotifyReader { return &macReader{restore: -1} }

func osascript(script string) (string, error) {
	out, err := exec.Command("osascript", "-e", script).Output()
	return strings.TrimSpace(string(out)), err
}

func (m *macReader) Read() spotifyState {
	out, err := osascript(readAppleScript)
	if err != nil {
		return spotifyState{Err: "could not ask Spotify what is playing. Allow SoundDock Desktop to control Spotify in System Settings, Privacy and Security, Automation."}
	}
	if out == "none" || out == "stopped" || out == "" {
		return spotifyState{Running: out == "stopped"}
	}
	f := strings.Split(out, "\t")
	if len(f) < 7 {
		return spotifyState{Err: "Spotify gave an answer SoundDock Desktop did not understand"}
	}
	dur, _ := strconv.Atoi(f[4])
	pos, _ := strconv.Atoi(f[5])
	st := spotifyState{
		Running: true, Playing: f[6] == "playing", Title: f[0], Artists: splitArtists(f[1]), Album: f[2],
		TrackKey: f[3], DurationMS: dur, PositionMS: pos,
	}
	clampPosition(&st)
	return st
}

func (m *macReader) SetMuted(muted bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if muted {
		if m.restore < 0 {
			out, err := osascript(`if application "Spotify" is running then tell application "Spotify" to return sound volume`)
			if err != nil {
				return fmt.Errorf("could not read Spotify's volume: %v", err)
			}
			if v, err := strconv.Atoi(out); err == nil && v > 0 {
				m.restore = v
			}
		}
		_, err := osascript(`if application "Spotify" is running then tell application "Spotify" to set sound volume to 0`)
		return err
	}
	v := m.restore
	if v < 0 {
		v = 100
	}
	m.restore = -1
	_, err := osascript(fmt.Sprintf(`if application "Spotify" is running then tell application "Spotify" to set sound volume to %d`, v))
	return err
}

func (m *macReader) Close() {}
