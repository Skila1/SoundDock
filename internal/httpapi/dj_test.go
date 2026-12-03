package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sounddock/sounddock/internal/auth"
	"github.com/sounddock/sounddock/internal/playback"
)

func TestStampDesktop(t *testing.T) {
	slot := desktopStampMarker + strings.Repeat("#", desktopStampSize)
	bin := []byte("head" + slot + "middle" + slot + "tail")
	out, err := stampDesktop(bin, "https://music.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(bin) {
		t.Fatalf("size changed %d -> %d", len(bin), len(out))
	}
	want := desktopStampMarker + "https://music.example.com" + strings.Repeat("#", desktopStampSize-len("https://music.example.com"))
	if bytes.Count(out, []byte(want)) != 2 || bytes.Contains(out, []byte(slot)) {
		t.Fatal("every slot gets the address")
	}
	if _, err := stampDesktop([]byte("no slot here"), "https://x"); err == nil {
		t.Fatal("a build without a slot is refused")
	}
	if _, err := stampDesktop(bin, "https://"+strings.Repeat("a", desktopStampSize)); err == nil {
		t.Fatal("an address longer than the slot is refused")
	}
}

func TestDJSeatHigherGroupTakesOver(t *testing.T) {
	f := newHierFixture(t)
	f.s.Play = playback.New(f.s.Pool)
	ctx := context.Background()
	low := f.user("dj-low", "User")
	high := f.user("dj-high", "User", "Uploaders")
	peer := f.user("dj-peer", "User", "Uploaders")
	sid, err := f.s.Play.WebSession(ctx, low, "dj-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.claimDJ(ctx, sid, low); err != nil {
		t.Fatalf("first DJ: %v", err)
	}
	if _, err := f.s.claimDJ(ctx, sid, high); err != nil {
		t.Fatalf("a higher group takes over: %v", err)
	}
	if h, err := f.s.claimDJ(ctx, sid, low); err != errDJBusy || h == nil || h.UserID != high {
		t.Fatalf("a lower group waits: %v %v", h, err)
	}
	if _, err := f.s.claimDJ(ctx, sid, peer); err != errDJBusy {
		t.Fatalf("the same group waits: %v", err)
	}
	// A DJ who has gone quiet loses the seat.
	f.exec(`UPDATE dj_sessions SET heartbeat_at=now()-interval '1 minute' WHERE session_id=$1`, sid)
	if _, err := f.s.claimDJ(ctx, sid, low); err != nil {
		t.Fatalf("a quiet DJ's seat is free: %v", err)
	}
	if f.s.sessionDJ(ctx, sid)["name"] != f.tag+"-dj-low" {
		t.Fatalf("players see the DJ: %v", f.s.sessionDJ(ctx, sid))
	}
}

func TestDJNowPlayingPlaysLibrarySong(t *testing.T) {
	f := newHierFixture(t)
	f.s.Play = playback.New(f.s.Pool)
	ctx := context.Background()
	fix := seedGrantLibs(t, f.s.Pool)
	f.exec(`INSERT INTO library_grants (library_id, role_id, actions) SELECT $1, id, ARRAY['read','stream'] FROM roles WHERE name='User'`, fix.libA)
	title := "Follow Me " + f.tag
	track := uuid.New()
	artist := uuid.New()
	f.exec(`INSERT INTO artists (id, name, sort_name) VALUES ($1,$2,$2)`, artist, "DJ Artist "+f.tag)
	f.exec(`INSERT INTO tracks (id, library_id, title, duration_ms, acquisition) VALUES ($1,$2,$3,200000,'local')`, track, fix.libA, title)
	f.exec(`INSERT INTO track_artists (track_id, artist_id, role, position) VALUES ($1,$2,'primary',0)`, track, artist)
	t.Cleanup(func() {
		c := context.Background()
		_, _ = f.s.Pool.Exec(c, `DELETE FROM tracks WHERE id=$1`, track)
		_, _ = f.s.Pool.Exec(c, `DELETE FROM artists WHERE id=$1`, artist)
	})
	dj := f.user("dj-player", "User", "Uploaders")
	u, err := f.s.Auth.GetUser(ctx, dj)
	if err != nil {
		t.Fatal(err)
	}
	report := map[string]any{"playing": true, "title": title, "artists": []string{"DJ Artist " + f.tag}, "duration_ms": 200000, "position_ms": 30000, "track_key": "k1"}
	code, got := shareFixture{s: f.s}.do(t, u, f.s.djNowPlaying, http.MethodPost, "/api/v1/me/dj/now-playing", report)
	if code != 200 || got["status"] != "playing" || got["track_id"] != track.String() {
		t.Fatalf("now playing %d %v", code, got)
	}
	var sid uuid.UUID
	var cur *uuid.UUID
	var status string
	var pos int
	if err := f.s.Pool.QueryRow(ctx, `SELECT id, current_track_id, status, position_ms FROM playback_sessions WHERE user_id=$1 ORDER BY updated_at DESC LIMIT 1`, dj).Scan(&sid, &cur, &status, &pos); err != nil {
		t.Fatal(err)
	}
	if cur == nil || *cur != track || status != "playing" {
		t.Fatalf("session plays the song: %v %s", cur, status)
	}
	// Spotify pauses: SoundDock pauses where Spotify did.
	report["playing"], report["position_ms"] = false, 45000
	code, got = shareFixture{s: f.s}.do(t, u, f.s.djNowPlaying, http.MethodPost, "/api/v1/me/dj/now-playing", report)
	_ = f.s.Pool.QueryRow(ctx, `SELECT status, position_ms FROM playback_sessions WHERE id=$1`, sid).Scan(&status, &pos)
	if code != 200 || got["status"] != "paused" || status != "paused" || pos != 45000 {
		t.Fatalf("pause %d %v status=%s pos=%d", code, got, status, pos)
	}
	// Someone without the permission is turned away by the route.
	plain := f.user("dj-plain", "User")
	pu, _ := f.s.Auth.GetUser(ctx, plain)
	if pu.IsAdmin || hasPerm(pu, "party.dj") {
		t.Fatal("User has no DJ permission by default")
	}
	// Stopping frees the seat.
	code, _ = shareFixture{s: f.s}.do(t, u, f.s.djStop, http.MethodDelete, "/api/v1/me/dj", nil)
	if code != 200 || f.s.sessionDJ(ctx, sid) != nil {
		t.Fatal("stopping frees the seat")
	}
}

func hasPerm(u *auth.User, p string) bool {
	for _, x := range u.Permissions {
		if x == p {
			return true
		}
	}
	return false
}

func TestDesktopPairing(t *testing.T) {
	f := newHierFixture(t)
	ctx := context.Background()
	sf := shareFixture{s: f.s}
	code, got := publicCall(t, f.s.desktopPairStart, map[string]any{"device_name": "Test PC"})
	pairCode, _ := got["code"].(string)
	secret, _ := got["poll_secret"].(string)
	if code != 201 || len(pairCode) != 9 || secret == "" || !strings.HasSuffix(got["approve_url"].(string), "/desktop?code="+pairCode) {
		t.Fatalf("start %d %v", code, got)
	}
	poll := func() (int, map[string]any) {
		return publicCall(t, f.s.desktopPairPoll, map[string]any{"poll_secret": secret})
	}
	if code, got := poll(); code != 202 || got["status"] != "waiting" {
		t.Fatalf("before approval %d %v", code, got)
	}
	// Someone without the DJ permission cannot approve.
	plain := f.user("pair-plain", "User")
	pu, _ := f.s.Auth.GetUser(ctx, plain)
	if code, _ := sf.do(t, pu, f.s.desktopPairApprove, http.MethodPost, "/", nil, "code", pairCode); code != 403 {
		t.Fatalf("approve without permission got %d", code)
	}
	dj := f.user("pair-dj", "User", "Uploaders")
	du, _ := f.s.Auth.GetUser(ctx, dj)
	if code, got := sf.do(t, du, f.s.desktopPairGet, http.MethodGet, "/", nil, "code", strings.ToLower(pairCode)); code != 200 || got["device_name"] != "Test PC" {
		t.Fatalf("get %d %v", code, got)
	}
	if code, _ := sf.do(t, du, f.s.desktopPairApprove, http.MethodPost, "/", nil, "code", pairCode); code != 200 {
		t.Fatalf("approve %d", code)
	}
	code, got = poll()
	token, _ := got["token"].(string)
	if code != 200 || token == "" || got["username"] != f.tag+"-pair-dj" {
		t.Fatalf("collect %d %v", code, got)
	}
	// The token is the person, limited to what the desktop needs.
	tu, err := f.s.apiKeyUser(ctx, token)
	if err != nil || tu.ID != dj || !hasPerm(tu, "party.dj") || hasPerm(tu, "library.upload") {
		t.Fatalf("token user %v %v", tu, err)
	}
	// A code works once.
	if code, _ := poll(); code != 410 {
		t.Fatalf("second collect got %d", code)
	}
}

func publicCall(t *testing.T, h http.HandlerFunc, body any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(b))
	rec := httptest.NewRecorder()
	h(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestDesktopZips(t *testing.T) {
	for name, build := range map[string]func([]byte) ([]byte, error){
		"mac":   func(b []byte) ([]byte, error) { return zipMacApp(b, []byte("icns")) },
		"linux": func(b []byte) ([]byte, error) { return zipSingle("sounddock-desktop", b) },
	} {
		out, err := build([]byte("binary"))
		if err != nil {
			t.Fatal(err)
		}
		zr, err := zip.NewReader(bytes.NewReader(out), int64(len(out)))
		if err != nil {
			t.Fatalf("%s zip unreadable: %v", name, err)
		}
		exec := false
		for _, f := range zr.File {
			if f.Mode()&0o111 != 0 {
				exec = true
			}
		}
		if !exec {
			t.Fatalf("%s zip has no executable", name)
		}
	}
}
