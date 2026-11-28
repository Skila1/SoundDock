package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/sounddock/sounddock/internal/audit"
	"github.com/sounddock/sounddock/internal/auth"
)

// shareFixture is a normal user who may stream library `open` but not
// `closed`, with one song in each, and an outsider.
type shareFixture struct {
	s                     *Server
	user, other           *auth.User
	open, closed          uuid.UUID
	openTrack, openTrack2 uuid.UUID
	closedTrack           uuid.UUID
}

func newShareFixture(t *testing.T) shareFixture {
	pool := testPool(t)
	ctx := context.Background()
	tag := "sh-" + uuid.NewString()[:8]
	f := shareFixture{s: &Server{Pool: pool, Auth: auth.New(pool), Audit: audit.New(pool)},
		open: uuid.New(), closed: uuid.New(), openTrack: uuid.New(), openTrack2: uuid.New(), closedTrack: uuid.New()}
	uid, oid, stor := uuid.New(), uuid.New(), uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		c := context.Background()
		_, _ = pool.Exec(c, `DELETE FROM users WHERE id = ANY($1)`, []uuid.UUID{uid, oid})
		_, _ = pool.Exec(c, `DELETE FROM tracks WHERE id = ANY($1)`, []uuid.UUID{f.openTrack, f.openTrack2, f.closedTrack})
		_, _ = pool.Exec(c, `DELETE FROM libraries WHERE id = ANY($1)`, []uuid.UUID{f.open, f.closed})
		_, _ = pool.Exec(c, `DELETE FROM storage_providers WHERE id=$1`, stor)
	})
	exec(`INSERT INTO storage_providers (id, name, type, config_enc) VALUES ($1,$2,'local',$3)`, stor, tag, []byte("/tmp"))
	exec(`INSERT INTO libraries (id, name, kind, storage_provider_id) VALUES ($1,$2,'music',$4), ($3,$5,'music',$4)`, f.open, tag+"-o", f.closed, stor, tag+"-c")
	exec(`INSERT INTO tracks (id, library_id, title, duration_ms) VALUES ($1,$2,'First',1000), ($3,$2,'Second',2000), ($4,$5,'Closed',1000)`,
		f.openTrack, f.open, f.openTrack2, f.closedTrack, f.closed)
	exec(`INSERT INTO users (id, username, password_hash, display_name) VALUES ($1,$2,'x','Sharer'), ($3,$4,'x','Other')`, uid, tag, oid, tag+"o")
	exec(`INSERT INTO user_roles (user_id, role_id) SELECT u, id FROM roles, unnest($1::uuid[]) u WHERE name='User'`, []uuid.UUID{uid, oid})
	exec(`INSERT INTO library_grants (library_id, user_id) VALUES ($1,$2)`, f.open, uid)
	// A read-only grant: the user can browse the closed library but not play it.
	exec(`INSERT INTO library_grants (library_id, user_id, actions) VALUES ($1,$2,ARRAY['read'])`, f.closed, uid)
	var err error
	if f.user, err = f.s.Auth.GetUser(ctx, uid); err != nil {
		t.Fatal(err)
	}
	if f.other, err = f.s.Auth.GetUser(ctx, oid); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f shareFixture) do(t *testing.T, u *auth.User, h http.HandlerFunc, method, path string, body any, params ...string) (int, map[string]any) {
	t.Helper()
	var req *http.Request
	if u != nil {
		req = authedJSON(u, method, path, body)
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	rctx := chi.NewRouteContext()
	for i := 0; i+1 < len(params); i += 2 {
		rctx.URLParams.Add(params[i], params[i+1])
	}
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rec := httptest.NewRecorder()
	h(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (f shareFixture) create(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	code, got := f.do(t, f.user, f.s.createShare, http.MethodPost, "/api/v1/shares", body)
	if code != 201 {
		t.Fatalf("create %d %v", code, got)
	}
	return got
}

func (f shareFixture) public(t *testing.T, token string) (int, map[string]any) {
	return f.do(t, nil, f.s.publicShareGet, http.MethodGet, "/api/v1/public/shares/"+token, nil, "token", token)
}

func TestShareOnlyReachesSongsTheCreatorCanPlay(t *testing.T) {
	f := newShareFixture(t)
	got := f.create(t, map[string]any{"track_ids": []string{f.openTrack.String(), f.closedTrack.String(), f.openTrack2.String(), "yt:abc"}, "permanent": true})
	if got["kind"] != "tracks" || got["track_count"] != float64(2) || got["title"] != "2 songs" || got["expires_at"] != nil {
		t.Fatalf("created %v", got)
	}
	token := got["token"].(string)
	if len(token) < 20 || got["path"] != "/s/"+token {
		t.Fatalf("token %q path %v", token, got["path"])
	}

	code, pub := f.public(t, token)
	if code != 200 || pub["shared_by"] != "Sharer" {
		t.Fatalf("public %d %v", code, pub)
	}
	tracks := pub["tracks"].([]any)
	if len(tracks) != 2 || tracks[0].(map[string]any)["title"] != "First" || tracks[1].(map[string]any)["title"] != "Second" {
		t.Fatalf("tracks %v", tracks)
	}
	if _, ok := pub["token"]; ok {
		t.Fatal("the public view must not echo internal fields")
	}

	// Songs outside the link are refused, even ones the creator can play.
	code, _ = f.do(t, nil, f.s.publicSharePlay, http.MethodPost, "/", nil, "token", token, "trackID", f.closedTrack.String())
	if code != 404 {
		t.Fatalf("closed song play %d", code)
	}
	code, _ = f.do(t, nil, f.s.publicShareArtwork, http.MethodGet, "/", nil, "token", token, "trackID", uuid.NewString())
	if code != 404 {
		t.Fatalf("unknown song artwork %d", code)
	}

	// Counters.
	f.do(t, nil, f.s.publicShareView, http.MethodPost, "/", nil, "token", token)
	f.do(t, nil, f.s.publicShareView, http.MethodPost, "/", nil, "token", token)
	if code, _ := f.do(t, nil, f.s.publicSharePlay, http.MethodPost, "/", nil, "token", token, "trackID", f.openTrack2.String()); code != 204 {
		t.Fatalf("play %d", code)
	}
	code, mine := f.do(t, f.user, f.s.myShares, http.MethodGet, "/api/v1/shares", nil)
	items := mine["items"].([]any)
	if code != 200 || len(items) != 1 {
		t.Fatalf("mine %d %v", code, mine)
	}
	it := items[0].(map[string]any)
	if it["view_count"] != float64(2) || it["play_count"] != float64(1) || it["status"] != "active" {
		t.Fatalf("counts %v", it)
	}
	var trackPlays int
	_ = f.s.Pool.QueryRow(context.Background(), `SELECT play_count FROM share_link_tracks WHERE track_id=$1`, f.openTrack2).Scan(&trackPlays)
	if trackPlays != 1 {
		t.Fatalf("per-song plays %d", trackPlays)
	}
}

func TestShareCreateRefusesNothingPlayable(t *testing.T) {
	f := newShareFixture(t)
	code, got := f.do(t, f.user, f.s.createShare, http.MethodPost, "/api/v1/shares", map[string]any{"track_ids": []string{f.closedTrack.String()}})
	if code != 400 || got["code"] != "no_tracks" {
		t.Fatalf("closed only %d %v", code, got)
	}
	for _, body := range []map[string]any{
		{"track_ids": []string{f.openTrack.String()}, "expires_in_seconds": -5},
		{"track_ids": []string{f.openTrack.String()}, "expires_in_seconds": 10},
		{"track_ids": []string{f.openTrack.String()}, "expires_at": "2001-01-01T00:00:00Z"},
	} {
		if code, got := f.do(t, f.user, f.s.createShare, http.MethodPost, "/api/v1/shares", body); code != 400 {
			t.Fatalf("expiry %v got %d %v", body, code, got)
		}
	}
}

func TestShareStopsWorking(t *testing.T) {
	f := newShareFixture(t)
	ctx := context.Background()
	cases := []struct {
		name string
		kill func(id string)
	}{
		{"expired", func(id string) {
			_, _ = f.s.Pool.Exec(ctx, `UPDATE share_links SET expires_at=now()-interval '1 second' WHERE id=$1`, id)
		}},
		{"revoked", func(id string) {
			if code, got := f.do(t, f.user, f.s.revokeShare, http.MethodDelete, "/", nil, "id", id); code != 200 || got["status"] != "revoked" {
				t.Fatalf("revoke %d %v", code, got)
			}
		}},
		{"creator disabled", func(string) {
			_, _ = f.s.Pool.Exec(ctx, `UPDATE users SET disabled=true WHERE id=$1`, f.user.ID)
		}},
		{"creator lost access", func(string) {
			_, _ = f.s.Pool.Exec(ctx, `DELETE FROM library_grants WHERE user_id=$1 AND library_id=$2`, f.user.ID, f.open)
		}},
	}
	for _, c := range cases {
		got := f.create(t, map[string]any{"track_ids": []string{f.openTrack.String()}, "expires_in_seconds": 3600})
		token, id := got["token"].(string), got["id"].(string)
		if got["kind"] != "track" || got["title"] != "First" || got["expires_at"] == nil {
			t.Fatalf("%s: created %v", c.name, got)
		}
		if code, _ := f.public(t, token); code != 200 {
			t.Fatalf("%s: live link %d", c.name, code)
		}
		c.kill(id)
		if code, got := f.public(t, token); code != 404 || got["code"] != "share_unavailable" {
			t.Fatalf("%s: dead link %d %v", c.name, code, got)
		}
		if code, _ := f.do(t, nil, f.s.publicShareStream, http.MethodGet, "/", nil, "token", token, "trackID", f.openTrack.String()); code != 404 {
			t.Fatalf("%s: stream on a dead link %d", c.name, code)
		}
		_, _ = f.s.Pool.Exec(ctx, `UPDATE users SET disabled=false WHERE id=$1`, f.user.ID)
		_, _ = f.s.Pool.Exec(ctx, `INSERT INTO library_grants (library_id, user_id) SELECT $1,$2 WHERE NOT EXISTS (SELECT 1 FROM library_grants WHERE library_id=$1 AND user_id=$2)`, f.open, f.user.ID)
	}
}

func TestSharePatchOwnerOrAdminOnly(t *testing.T) {
	f := newShareFixture(t)
	got := f.create(t, map[string]any{"track_ids": []string{f.openTrack.String()}, "permanent": true})
	id := got["id"].(string)
	if code, _ := f.do(t, f.other, f.s.patchShare, http.MethodPatch, "/", map[string]any{"permanent": true}, "id", id); code != 404 {
		t.Fatalf("other user patch %d", code)
	}
	if code, _ := f.do(t, f.other, f.s.revokeShare, http.MethodDelete, "/", nil, "id", id); code != 404 {
		t.Fatalf("other user revoke %d", code)
	}
	code, got := f.do(t, f.user, f.s.patchShare, http.MethodPatch, "/", map[string]any{"expires_in_seconds": 86400, "title": "For you"}, "id", id)
	if code != 200 || got["expires_at"] == nil || got["title"] != "For you" {
		t.Fatalf("owner patch %d %v", code, got)
	}
	admin := &auth.User{ID: f.other.ID, IsAdmin: true}
	code, got = f.do(t, admin, f.s.patchShare, http.MethodPatch, "/", map[string]any{"permanent": true}, "id", id)
	if code != 200 || got["expires_at"] != nil {
		t.Fatalf("admin patch %d %v", code, got)
	}
	code, all := f.do(t, admin, f.s.adminShares, http.MethodGet, "/", nil)
	if code != 200 || len(all["items"].([]any)) == 0 {
		t.Fatalf("admin list %d", code)
	}
}

func TestSharePagePreviewTags(t *testing.T) {
	f := newShareFixture(t)
	f.s.Web = fstest.MapFS{"index.html": {Data: []byte("<html><head><title>SoundDock</title></head><body></body></html>")}}
	got := f.create(t, map[string]any{"track_ids": []string{f.openTrack.String()}, "title": `Tom & "Jerry"`})
	token := got["token"].(string)

	rec := httptest.NewRecorder()
	f.s.spa().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/s/"+token, nil))
	body := rec.Body.String()
	for _, want := range []string{`<title>Tom &amp; &#34;Jerry&#34;</title>`, `og:title" content="Tom &amp; &#34;Jerry&#34;"`, `Shared by Sharer`, "/api/v1/public/shares/" + token + "/tracks/" + f.openTrack.String() + "/artwork", `name="robots" content="noindex"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in %s", want, body)
		}
	}
	if rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("share pages must not leak the link in Referer")
	}
	rec = httptest.NewRecorder()
	f.s.spa().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/s/not-a-real-link", nil))
	if b := rec.Body.String(); strings.Contains(b, "og:title") || !strings.Contains(b, "<title>SoundDock</title>") {
		t.Fatalf("unknown link page %s", b)
	}
	var views int
	_ = f.s.Pool.QueryRow(context.Background(), `SELECT view_count FROM share_links WHERE token=$1`, token).Scan(&views)
	if views != 0 {
		t.Fatal("a link preview must not count as a view")
	}
}

func TestRedactSharePath(t *testing.T) {
	cases := map[string]string{
		"/s/abcDEF123": "/s/[token]",
		"/api/v1/public/shares/abc/tracks/x/stream": "/api/v1/public/shares/[token]/tracks/x/stream",
		"/api/v1/public/shares/abc":                 "/api/v1/public/shares/[token]",
		"/api/v1/tracks/1/stream":                   "/api/v1/tracks/1/stream",
	}
	for in, want := range cases {
		if got := redactSharePath(in); got != want {
			t.Errorf("%s: %s want %s", in, got, want)
		}
	}
	if shareTokenFromPath("/s/abc") != "abc" || shareTokenFromPath("/s/abc/") != "abc" || shareTokenFromPath("/s/") != "" || shareTokenFromPath("/s/a/b") != "" || shareTokenFromPath("/search") != "" {
		t.Fatal("shareTokenFromPath")
	}
}
