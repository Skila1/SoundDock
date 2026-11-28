package httpapi

import (
	"context"
	"errors"
	"html"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sounddock/sounddock/internal/auth"
	cryptox "github.com/sounddock/sounddock/internal/crypto"
	"github.com/sounddock/sounddock/internal/mediabusy"
)

// Share links let anyone with the link play a fixed list of songs in a
// restricted player, without an account. The list is copied when the link is
// made, so later edits to an album or playlist never widen what it reaches.
// Every public request re-checks the link and that its creator may still
// stream each song, so revoking, expiry, disabling the creator or removing
// their access all take effect at once.

const (
	maxShareTracks = 500
	maxShareExpiry = 10 * 365 * 24 * time.Hour
)

type shareRow struct {
	ID           uuid.UUID
	Token        string
	CreatedBy    uuid.UUID
	CreatorName  string
	Kind         string
	SourceID     *uuid.UUID
	Title        string
	ExpiresAt    *time.Time
	RevokedAt    *time.Time
	Views        int64
	Plays        int64
	LastViewedAt *time.Time
	LastPlayedAt *time.Time
	CreatedAt    time.Time
	TrackCount   int
}

const shareSelect = `
	SELECT l.id, l.token, l.created_by, coalesce(nullif(u.display_name,''), u.username), l.kind, l.source_id, l.title,
		l.expires_at, l.revoked_at, l.view_count, l.play_count, l.last_viewed_at, l.last_played_at, l.created_at,
		(SELECT count(*) FROM share_link_tracks st WHERE st.share_id=l.id)
	FROM share_links l JOIN users u ON u.id=l.created_by`

func scanShare(row pgx.Row) (shareRow, error) {
	var sh shareRow
	err := row.Scan(&sh.ID, &sh.Token, &sh.CreatedBy, &sh.CreatorName, &sh.Kind, &sh.SourceID, &sh.Title,
		&sh.ExpiresAt, &sh.RevokedAt, &sh.Views, &sh.Plays, &sh.LastViewedAt, &sh.LastPlayedAt, &sh.CreatedAt, &sh.TrackCount)
	return sh, err
}

func (sh shareRow) status(now time.Time) string {
	switch {
	case sh.RevokedAt != nil:
		return "revoked"
	case sh.ExpiresAt != nil && !now.Before(*sh.ExpiresAt):
		return "expired"
	}
	return "active"
}

func (sh shareRow) json() map[string]any {
	return map[string]any{
		"id": sh.ID, "token": sh.Token, "path": "/s/" + sh.Token, "kind": sh.Kind, "source_id": sh.SourceID,
		"title": sh.Title, "created_by": sh.CreatedBy, "created_by_name": sh.CreatorName,
		"expires_at": sh.ExpiresAt, "revoked_at": sh.RevokedAt, "status": sh.status(time.Now()),
		"view_count": sh.Views, "play_count": sh.Plays, "last_viewed_at": sh.LastViewedAt,
		"last_played_at": sh.LastPlayedAt, "created_at": sh.CreatedAt, "track_count": sh.TrackCount,
	}
}

// shareExpiry reads the expiry a request asks for. permanent wins; otherwise
// expires_at, or expires_in_seconds from now. ok is false for a bad value.
type shareExpiryBody struct {
	Permanent        bool       `json:"permanent"`
	ExpiresAt        *time.Time `json:"expires_at"`
	ExpiresInSeconds int64      `json:"expires_in_seconds"`
}

func (b shareExpiryBody) resolve(now time.Time) (exp *time.Time, set bool, ok bool) {
	switch {
	case b.Permanent:
		return nil, true, true
	case b.ExpiresAt != nil:
		t := b.ExpiresAt.UTC()
		if !t.After(now) || t.Sub(now) > maxShareExpiry {
			return nil, true, false
		}
		return &t, true, true
	case b.ExpiresInSeconds > 0:
		d := time.Duration(b.ExpiresInSeconds) * time.Second
		if d < time.Minute || d > maxShareExpiry {
			return nil, true, false
		}
		t := now.Add(d).UTC()
		return &t, true, true
	case b.ExpiresInSeconds < 0:
		return nil, true, false
	}
	return nil, false, true
}

func (s *Server) createShare(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var body struct {
		TrackIDs   []string   `json:"track_ids"`
		AlbumID    *uuid.UUID `json:"album_id"`
		PlaylistID *uuid.UUID `json:"playlist_id"`
		Title      string     `json:"title"`
		shareExpiryBody
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, 400, "invalid", "invalid body")
		return
	}
	exp, _, ok := body.resolve(time.Now())
	if !ok {
		writeErr(w, 400, "invalid_expiry", "the expiry must be between a minute and ten years from now")
		return
	}
	ctx := r.Context()
	kind, title := "tracks", ""
	var source *uuid.UUID
	var ids []uuid.UUID
	switch {
	case body.AlbumID != nil:
		if !s.requireAlbumLibrary(w, r, *body.AlbumID, "read") {
			return
		}
		kind, source = "album", body.AlbumID
		_ = s.Pool.QueryRow(ctx, `SELECT title FROM albums WHERE id=$1`, *body.AlbumID).Scan(&title)
		ids = s.queryIDs(ctx, `SELECT id FROM tracks WHERE album_id=$1 AND archived_at IS NULL ORDER BY disc_number, track_number, title`, *body.AlbumID)
	case body.PlaylistID != nil:
		a, ok := s.requirePlaylistSee(w, r, *body.PlaylistID)
		if !ok {
			return
		}
		kind, source, title = "playlist", body.PlaylistID, a.Name
		ids = s.queryIDs(ctx, `SELECT e.track_id FROM playlist_entries e JOIN tracks t ON t.id=e.track_id WHERE e.playlist_id=$1 AND t.archived_at IS NULL ORDER BY e.position`, *body.PlaylistID)
	default:
		seen := map[uuid.UUID]bool{}
		for _, ref := range body.TrackIDs {
			if id, err := uuid.Parse(strings.TrimSpace(ref)); err == nil && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		if len(ids) == 1 {
			kind = "track"
		}
	}
	ids = s.streamableBy(ctx, u, dedupeIDs(ids))
	if len(ids) == 0 {
		writeErr(w, 400, "no_tracks", "there are no library songs you can play to share")
		return
	}
	if len(ids) > maxShareTracks {
		ids = ids[:maxShareTracks]
	}
	if t := strings.TrimSpace(body.Title); t != "" {
		title = t
	}
	if title == "" {
		if kind == "track" {
			_ = s.Pool.QueryRow(ctx, `SELECT title FROM tracks WHERE id=$1`, ids[0]).Scan(&title)
		} else {
			title = plural(len(ids), "song")
		}
	}
	if len([]rune(title)) > 200 {
		title = string([]rune(title)[:200])
	}
	token, err := cryptox.RandomToken(18)
	if err != nil {
		writeErr(w, 500, "token", "could not create link")
		return
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		writeErr(w, 500, "db", "could not create link")
		return
	}
	defer tx.Rollback(ctx)
	var id uuid.UUID
	if err := tx.QueryRow(ctx, `INSERT INTO share_links (token, created_by, kind, source_id, title, expires_at) VALUES ($1,$2,$3,$4,$5,$6) RETURNING id`,
		token, u.ID, kind, source, title, exp).Scan(&id); err != nil {
		writeErr(w, 500, "db", "could not create link")
		return
	}
	if _, err := tx.Exec(ctx, `INSERT INTO share_link_tracks (share_id, track_id, position) SELECT $1, t, n FROM unnest($2::uuid[]) WITH ORDINALITY AS x(t, n)`, id, ids); err != nil {
		writeErr(w, 500, "db", "could not create link")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeErr(w, 500, "db", "could not create link")
		return
	}
	s.Audit.Event(ctx, &u.ID, "share.create", "share_link:"+id.String(), r.RemoteAddr, map[string]any{"kind": kind, "tracks": len(ids), "permanent": exp == nil})
	sh, err := s.loadShareByID(ctx, id)
	if err != nil {
		writeErr(w, 500, "db", "could not load link")
		return
	}
	writeJSON(w, 201, sh.json())
}

func (s *Server) queryIDs(ctx context.Context, sql string, args ...any) []uuid.UUID {
	rows, err := s.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

func dedupeIDs(ids []uuid.UUID) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	out := ids[:0:0]
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

// streamableBy keeps the songs u may stream, in order: active library songs
// in a library u has stream access to.
func (s *Server) streamableBy(ctx context.Context, u *auth.User, ids []uuid.UUID) []uuid.UUID {
	if u == nil || len(ids) == 0 || !auth.HasPerm(u, "tracks.stream") {
		return nil
	}
	libs := s.libraryIDsFor(ctx, u, "stream")
	rows, err := s.Pool.Query(ctx, `SELECT id FROM tracks WHERE id = ANY($1) AND library_id = ANY($2) AND archived_at IS NULL`, ids, libs)
	if err != nil {
		return nil
	}
	ok := map[uuid.UUID]bool{}
	for rows.Next() {
		var id uuid.UUID
		if rows.Scan(&id) == nil {
			ok[id] = true
		}
	}
	rows.Close()
	out := ids[:0:0]
	for _, id := range ids {
		if ok[id] {
			out = append(out, id)
		}
	}
	return out
}

func (s *Server) loadShareByID(ctx context.Context, id uuid.UUID) (shareRow, error) {
	return scanShare(s.Pool.QueryRow(ctx, shareSelect+` WHERE l.id=$1`, id))
}

func (s *Server) listShares(ctx context.Context, where string, args ...any) ([]map[string]any, error) {
	rows, err := s.Pool.Query(ctx, shareSelect+where+` ORDER BY l.created_at DESC LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		sh, err := scanShare(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sh.json())
	}
	return out, rows.Err()
}

func (s *Server) myShares(w http.ResponseWriter, r *http.Request) {
	out, err := s.listShares(r.Context(), ` WHERE l.created_by=$1`, currentUser(r).ID)
	if err != nil {
		writeErr(w, 500, "db", "could not list links")
		return
	}
	writeJSON(w, 200, map[string]any{"items": out})
}

func (s *Server) adminShares(w http.ResponseWriter, r *http.Request) {
	out, err := s.listShares(r.Context(), ``)
	if err != nil {
		writeErr(w, 500, "db", "could not list links")
		return
	}
	writeJSON(w, 200, map[string]any{"items": out})
}

// shareForEdit loads a link its creator or an admin may change.
func (s *Server) shareForEdit(w http.ResponseWriter, r *http.Request) (shareRow, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, 404, "not_found", "share link not found")
		return shareRow{}, false
	}
	sh, err := s.loadShareByID(r.Context(), id)
	u := currentUser(r)
	if err != nil || (sh.CreatedBy != u.ID && !u.IsAdmin) {
		writeErr(w, 404, "not_found", "share link not found")
		return shareRow{}, false
	}
	return sh, true
}

func (s *Server) patchShare(w http.ResponseWriter, r *http.Request) {
	sh, ok := s.shareForEdit(w, r)
	if !ok {
		return
	}
	var body struct {
		Title *string `json:"title"`
		shareExpiryBody
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, 400, "invalid", "invalid body")
		return
	}
	ctx := r.Context()
	exp, setExp, ok := body.resolve(time.Now())
	if !ok {
		writeErr(w, 400, "invalid_expiry", "the expiry must be between a minute and ten years from now")
		return
	}
	if sh.RevokedAt != nil {
		writeErr(w, 409, "revoked", "this link has been turned off")
		return
	}
	meta := map[string]any{}
	if setExp {
		if _, err := s.Pool.Exec(ctx, `UPDATE share_links SET expires_at=$2 WHERE id=$1`, sh.ID, exp); err != nil {
			writeErr(w, 500, "db", "could not save")
			return
		}
		meta["permanent"] = exp == nil
		if exp != nil {
			meta["expires_at"] = exp
		}
	}
	if body.Title != nil {
		t := strings.TrimSpace(*body.Title)
		if t == "" || len([]rune(t)) > 200 {
			writeErr(w, 400, "invalid_title", "give a title of up to 200 characters")
			return
		}
		if _, err := s.Pool.Exec(ctx, `UPDATE share_links SET title=$2 WHERE id=$1`, sh.ID, t); err != nil {
			writeErr(w, 500, "db", "could not save")
			return
		}
		meta["title"] = t
	}
	if len(meta) > 0 {
		s.Audit.Event(ctx, &currentUser(r).ID, "share.update", "share_link:"+sh.ID.String(), r.RemoteAddr, meta)
	}
	sh, _ = s.loadShareByID(ctx, sh.ID)
	writeJSON(w, 200, sh.json())
}

func (s *Server) revokeShare(w http.ResponseWriter, r *http.Request) {
	sh, ok := s.shareForEdit(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if _, err := s.Pool.Exec(ctx, `UPDATE share_links SET revoked_at=coalesce(revoked_at, now()) WHERE id=$1`, sh.ID); err != nil {
		writeErr(w, 500, "db", "could not turn off link")
		return
	}
	s.Audit.Event(ctx, &currentUser(r).ID, "share.revoke", "share_link:"+sh.ID.String(), r.RemoteAddr, map[string]any{"created_by": sh.CreatedBy})
	sh, _ = s.loadShareByID(ctx, sh.ID)
	writeJSON(w, 200, sh.json())
}

// --- Public, no account ---

var errShareGone = errors.New("share link unavailable")

// publicShare is a link anyone may use right now, with the songs its creator
// can still stream. A missing, revoked or expired link, or one whose creator
// lost access, is the same 404 so links cannot be probed.
type publicShare struct {
	shareRow
	tracks []uuid.UUID
}

func (s *Server) openShare(ctx context.Context, token string) (publicShare, error) {
	var ps publicShare
	token = strings.TrimSpace(token)
	if token == "" || len(token) > 64 {
		return ps, errShareGone
	}
	sh, err := scanShare(s.Pool.QueryRow(ctx, shareSelect+` WHERE l.token=$1`, token))
	if err != nil || sh.status(time.Now()) != "active" {
		return ps, errShareGone
	}
	creator := s.loadStreamUser(ctx, sh.CreatedBy)
	if creator == nil || creator.Disabled || !auth.HasPerm(creator, "share.create") {
		return ps, errShareGone
	}
	ids := s.queryIDs(ctx, `SELECT track_id FROM share_link_tracks WHERE share_id=$1 ORDER BY position`, sh.ID)
	ps.shareRow, ps.tracks = sh, s.streamableBy(ctx, creator, ids)
	if len(ps.tracks) == 0 {
		return ps, errShareGone
	}
	return ps, nil
}

func (ps publicShare) has(id uuid.UUID) bool {
	for _, t := range ps.tracks {
		if t == id {
			return true
		}
	}
	return false
}

func writeShareGone(w http.ResponseWriter) {
	writeErr(w, 404, "share_unavailable", "this link has expired or been turned off")
}

// publicShareTrack opens the link and the song named in the path, or writes
// the error.
func (s *Server) publicShareTrack(w http.ResponseWriter, r *http.Request) (publicShare, uuid.UUID, bool) {
	ps, err := s.openShare(r.Context(), chi.URLParam(r, "token"))
	if err != nil {
		writeShareGone(w)
		return ps, uuid.Nil, false
	}
	id, err := uuid.Parse(chi.URLParam(r, "trackID"))
	if err != nil || !ps.has(id) {
		writeErr(w, 404, "not_found", "song not in this link")
		return ps, uuid.Nil, false
	}
	return ps, id, true
}

func (s *Server) publicShareGet(w http.ResponseWriter, r *http.Request) {
	ps, err := s.openShare(r.Context(), chi.URLParam(r, "token"))
	if err != nil {
		writeShareGone(w)
		return
	}
	rows, err := s.Pool.Query(r.Context(), `
		SELECT t.id, t.title, coalesce((SELECT string_agg(ar.name, ', ' ORDER BY ta.position)
			FROM track_artists ta JOIN artists ar ON ar.id=ta.artist_id
			WHERE ta.track_id=t.id AND ta.role='primary'),''),
			coalesce(al.title,''), coalesce(t.duration_ms,0), coalesce(t.explicit,false)
		FROM unnest($1::uuid[]) WITH ORDINALITY AS x(id, n)
		JOIN tracks t ON t.id=x.id LEFT JOIN albums al ON al.id=t.album_id
		ORDER BY x.n`, ps.tracks)
	if err != nil {
		writeErr(w, 500, "db", "could not load link")
		return
	}
	defer rows.Close()
	tracks := []map[string]any{}
	for rows.Next() {
		var id uuid.UUID
		var title, artist, album string
		var dur int64
		var explicit bool
		if rows.Scan(&id, &title, &artist, &album, &dur, &explicit) == nil {
			tracks = append(tracks, map[string]any{"id": id, "title": title, "artist": artist, "album": album, "duration_ms": dur, "explicit": explicit})
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	writeJSON(w, 200, map[string]any{
		"title": ps.Title, "kind": ps.Kind, "shared_by": ps.CreatorName, "expires_at": ps.ExpiresAt,
		"created_at": ps.CreatedAt, "tracks": tracks,
	})
}

func (s *Server) publicShareView(w http.ResponseWriter, r *http.Request) {
	ps, err := s.openShare(r.Context(), chi.URLParam(r, "token"))
	if err != nil {
		writeShareGone(w)
		return
	}
	_, _ = s.Pool.Exec(r.Context(), `UPDATE share_links SET view_count=view_count+1, last_viewed_at=now() WHERE id=$1`, ps.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) publicSharePlay(w http.ResponseWriter, r *http.Request) {
	ps, id, ok := s.publicShareTrack(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	_, _ = s.Pool.Exec(ctx, `UPDATE share_links SET play_count=play_count+1, last_played_at=now() WHERE id=$1`, ps.ID)
	_, _ = s.Pool.Exec(ctx, `UPDATE share_link_tracks SET play_count=play_count+1 WHERE share_id=$1 AND track_id=$2`, ps.ID, id)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) publicShareStream(w http.ResponseWriter, r *http.Request) {
	_, id, ok := s.publicShareTrack(w, r)
	if !ok {
		return
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	s.serveTrackMedia(w, r, id, s.CapStreamQuality(r, "original"), mediabusy.KindHTTPStream)
}

func (s *Server) publicShareArtwork(w http.ResponseWriter, r *http.Request) {
	_, id, ok := s.publicShareTrack(w, r)
	if !ok {
		return
	}
	s.writeTrackArtwork(w, r, id)
}

// shareTokenFromPath is the token of a /s/{token} page, or "".
func shareTokenFromPath(p string) string {
	rest, ok := strings.CutPrefix(p, "/s/")
	if !ok {
		return ""
	}
	rest = strings.Trim(rest, "/")
	if rest == "" || strings.Contains(rest, "/") {
		return ""
	}
	return rest
}

// redactSharePath hides share tokens before a path is written to a log.
func redactSharePath(p string) string {
	if strings.HasPrefix(p, "/s/") {
		return "/s/[token]"
	}
	if rest, ok := strings.CutPrefix(p, "/api/v1/public/shares/"); ok {
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			return "/api/v1/public/shares/[token]" + rest[i:]
		}
		return "/api/v1/public/shares/[token]"
	}
	return p
}

// serveSharePage is the app shell for /s/{token}, with link-preview tags so
// chat apps show the song and cover. Previews never count as views: views
// are counted by the page itself once it runs.
func (s *Server) serveSharePage(w http.ResponseWriter, r *http.Request, token string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex")
	page, err := fs.ReadFile(s.Web, "index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	tags := `<meta name="robots" content="noindex"><meta name="referrer" content="no-referrer">`
	title := "SoundDock"
	if ps, err := s.openShare(r.Context(), token); err == nil {
		title = ps.Title
		desc := "Shared by " + ps.CreatorName
		if len(ps.tracks) > 1 {
			desc += ", " + plural(len(ps.tracks), "song")
		}
		img := s.absURL(r) + "/api/v1/public/shares/" + token + "/tracks/" + ps.tracks[0].String() + "/artwork"
		e := html.EscapeString
		tags += `<meta property="og:type" content="music.song"><meta property="og:site_name" content="SoundDock">` +
			`<meta property="og:title" content="` + e(title) + `"><meta property="og:description" content="` + e(desc) + `">` +
			`<meta property="og:image" content="` + e(img) + `"><meta name="twitter:card" content="summary">`
	}
	out := string(page)
	if i := strings.Index(out, "<title>"); i >= 0 {
		if j := strings.Index(out[i:], "</title>"); j >= 0 {
			out = out[:i] + "<title>" + html.EscapeString(title) + "</title>" + out[i+j+len("</title>"):]
		}
	}
	out = strings.Replace(out, "</head>", tags+"</head>", 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(out))
}
