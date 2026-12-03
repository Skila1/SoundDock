package main

import "strings"

// spotifyState is what Spotify is doing on this computer right now.
type spotifyState struct {
	Running    bool     `json:"running"`
	Playing    bool     `json:"playing"`
	Title      string   `json:"title"`
	Artists    []string `json:"artists"`
	Album      string   `json:"album"`
	TrackKey   string   `json:"track_key"`
	DurationMS int      `json:"duration_ms"`
	PositionMS int      `json:"position_ms"`
	Err        string   `json:"error,omitempty"`
}

// spotifyReader reads Spotify's state and mutes or unmutes it. Each system
// has its own (see spotify_windows.go, spotify_darwin.go, spotify_linux.go).
type spotifyReader interface {
	Read() spotifyState
	SetMuted(muted bool) error
	Close()
}

func splitArtists(s string) []string {
	var out []string
	for _, a := range strings.Split(s, ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

func clampPosition(st *spotifyState) {
	if st.PositionMS < 0 {
		st.PositionMS = 0
	}
	if st.DurationMS > 0 && st.PositionMS > st.DurationMS {
		st.PositionMS = st.DurationMS
	}
}
