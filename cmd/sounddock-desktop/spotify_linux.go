package main

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

// On Linux, Spotify publishes what it plays over MPRIS; playerctl reads it.

type linuxReader struct {
	mu      sync.Mutex
	restore string
}

func newSpotifyReader() spotifyReader { return &linuxReader{} }

func playerctl(args ...string) (string, error) {
	out, err := exec.Command("playerctl", append([]string{"-p", "spotify"}, args...)...).Output()
	return strings.TrimSpace(string(out)), err
}

func (l *linuxReader) Read() spotifyState {
	if _, err := exec.LookPath("playerctl"); err != nil {
		return spotifyState{Err: "install playerctl so SoundDock Desktop can see what Spotify is playing"}
	}
	out, err := playerctl("metadata", "--format", "{{title}}\t{{artist}}\t{{album}}\t{{mpris:trackid}}\t{{mpris:length}}\t{{position}}\t{{status}}")
	if err != nil || out == "" {
		return spotifyState{}
	}
	f := strings.Split(out, "\t")
	if len(f) < 7 {
		return spotifyState{Err: "playerctl gave an answer SoundDock Desktop did not understand"}
	}
	length, _ := strconv.ParseInt(f[4], 10, 64)
	pos, _ := strconv.ParseInt(f[5], 10, 64)
	st := spotifyState{
		Running: true, Playing: f[6] == "Playing", Title: f[0], Artists: splitArtists(f[1]), Album: f[2],
		TrackKey: f[3], DurationMS: int(length / 1000), PositionMS: int(pos / 1000),
	}
	clampPosition(&st)
	return st
}

func (l *linuxReader) SetMuted(muted bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if muted {
		if l.restore == "" {
			if v, err := playerctl("volume"); err == nil && v != "" && v != "0.0" && v != "0" {
				l.restore = v
			}
		}
		_, err := playerctl("volume", "0")
		return err
	}
	v := l.restore
	if v == "" {
		v = "1.0"
	}
	l.restore = ""
	if _, err := playerctl("volume", v); err != nil {
		return fmt.Errorf("could not restore Spotify's volume: %v", err)
	}
	return nil
}

func (l *linuxReader) Close() {}
