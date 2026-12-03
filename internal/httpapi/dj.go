package httpapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Spotify DJ: SoundDock Desktop reports what Spotify is playing on the DJ's
// computer, and the server plays the same song in the DJ's SoundDock session
// (their party, the Discord channel they are in, or their own player).
//
// One person DJs a session at a time. Someone in a higher group can take over;
// anyone else waits until the current DJ stops or goes quiet for djStaleAfter.

const djStaleAfter = 30 * time.Second

// djDriftMS is how far SoundDock may drift from Spotify before it seeks.
const djDriftMS = 4000

type djReport struct {
	SessionID  *uuid.UUID `json:"session_id"`
	Source     string     `json:"source"`
	Playing    bool       `json:"playing"`
	Title      string     `json:"title"`
	Artists    []string   `json:"artists"`
	Album      string     `json:"album"`
	DurationMS int        `json:"duration_ms"`
	PositionMS int        `json:"position_ms"`
	TrackKey   string     `json:"track_key"`
}

type djTarget struct {
	SessionID uuid.UUID `json:"session_id"`
	Kind      string    `json:"kind"` // party, discord, own
	Name      string    `json:"name"`
}

var errDJBusy = errors.New("someone else is DJing")

// djLocks stops two reports for the same session resolving songs at once.
var djLocks sync.Map

func djLock(sid uuid.UUID) *sync.Mutex {
	m, _ := djLocks.LoadOrStore(sid, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// djTargetFor picks the session a DJ drives: an explicit one they may use, the
// party they are in, the server queue of the Discord channel they are in, or
// their most recently used SoundDock player.
func (s *Server) djTargetFor(r *http.Request, explicit *uuid.UUID) (djTarget, error) {
	ctx := r.Context()
	u := currentUser(r)
	if explicit != nil && *explicit != uuid.Nil {
		if !s.partyVisibleTo(ctx, *explicit, u.ID) {
			return djTarget{}, errors.New("that session is not yours or a party you are in")
		}
		return s.describeDJTarget(ctx, *explicit, u.ID), nil
	}
	if sid, ok, err := s.Play.FindPartyForUser(ctx, u.ID); err == nil && ok {
		return s.describeDJTarget(ctx, sid, u.ID), nil
	}
	if sid, ok := s.attachedBoundSession(r); ok {
		t := s.describeDJTarget(ctx, sid, u.ID)
		t.Kind = "discord"
		return t, nil
	}
	var sid uuid.UUID
	err := s.Pool.QueryRow(ctx, `
		SELECT id FROM playback_sessions WHERE user_id=$1 AND kind='web_device'
		ORDER BY updated_at DESC LIMIT 1`, u.ID).Scan(&sid)
	if errors.Is(err, pgx.ErrNoRows) {
		sid, err = s.Play.WebSession(ctx, u.ID, "desktop-dj")
	}
	if err != nil {
		return djTarget{}, err
	}
	return djTarget{SessionID: sid, Kind: "own", Name: "Your player"}, nil
}

func (s *Server) describeDJTarget(ctx context.Context, sid, userID uuid.UUID) djTarget {
	var party bool
	var host *string
	_ = s.Pool.QueryRow(ctx, `
		SELECT s.party_enabled, coalesce(nullif(u.display_name,''), u.username)
		FROM playback_sessions s LEFT JOIN users u ON u.id = coalesce(s.party_host_user_id, s.user_id)
		WHERE s.id=$1`, sid).Scan(&party, &host)
	t := djTarget{SessionID: sid, Kind: "own", Name: "Your player"}
	if party {
		t.Kind = "party"
		t.Name = "Party"
		if host != nil {
			t.Name = *host + "'s party"
		}
	}
	return t
}

// mayDJSession reports whether the person can drive this session: their own,
// or a party where they are the host or a DJ.
func (s *Server) mayDJSession(ctx context.Context, sid, userID uuid.UUID) bool {
	var ok bool
	_ = s.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM playback_sessions s WHERE s.id=$1 AND (
				(s.user_id=$2 AND NOT (s.party_enabled AND s.party_host_user_id IS NOT NULL AND s.party_host_user_id<>$2))
				OR s.party_host_user_id=$2
				OR EXISTS (SELECT 1 FROM party_members m WHERE m.session_id=s.id AND m.user_id=$2 AND m.role IN ('dj','host'))
				OR s.kind <> 'web_device'
			)
		)`, sid, userID).Scan(&ok)
	return ok
}

// groupRank is the position of a person's highest group.
func groupRank(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, userID uuid.UUID) int {
	var rank int
	_ = db.QueryRow(ctx, `SELECT coalesce(max(r.position), -1) FROM user_roles ur JOIN roles r ON r.id=ur.role_id WHERE ur.user_id=$1`, userID).Scan(&rank)
	return rank
}

type djHolder struct {
	UserID uuid.UUID `json:"user_id"`
	Name   string    `json:"name"`
}

// claimDJ takes or keeps the DJ seat for a session. It fails with errDJBusy
// when someone active holds it and the caller's highest group is not higher.
func (s *Server) claimDJ(ctx context.Context, sid, userID uuid.UUID) (*djHolder, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var holder uuid.UUID
	var beat time.Time
	var name string
	err = tx.QueryRow(ctx, `
		SELECT d.user_id, d.heartbeat_at, coalesce(nullif(u.display_name,''), u.username)
		FROM dj_sessions d JOIN users u ON u.id=d.user_id
		WHERE d.session_id=$1 FOR UPDATE OF d`, sid).Scan(&holder, &beat, &name)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if _, err := tx.Exec(ctx, `INSERT INTO dj_sessions (session_id, user_id) VALUES ($1,$2) ON CONFLICT (session_id) DO NOTHING`, sid, userID); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	case holder == userID:
		_, _ = tx.Exec(ctx, `UPDATE dj_sessions SET heartbeat_at=now() WHERE session_id=$1`, sid)
	default:
		active := time.Since(beat) < djStaleAfter
		if active && groupRank(ctx, tx, userID) <= groupRank(ctx, tx, holder) {
			return &djHolder{UserID: holder, Name: name}, errDJBusy
		}
		if _, err := tx.Exec(ctx, `
			UPDATE dj_sessions SET user_id=$2, track_key='', track_id=NULL, title='', artist='', status='idle', started_at=now(), heartbeat_at=now()
			WHERE session_id=$1`, sid, userID); err != nil {
			return nil, err
		}
	}
	return nil, tx.Commit(ctx)
}

type djRow struct {
	TrackKey string
	TrackID  *uuid.UUID
	Title    string
	Artist   string
	Status   string
}

func (s *Server) djRow(ctx context.Context, sid uuid.UUID) djRow {
	var d djRow
	_ = s.Pool.QueryRow(ctx, `SELECT track_key, track_id, title, artist, status FROM dj_sessions WHERE session_id=$1`, sid).
		Scan(&d.TrackKey, &d.TrackID, &d.Title, &d.Artist, &d.Status)
	return d
}

func djTrackKey(rep djReport) string {
	if k := strings.TrimSpace(rep.TrackKey); k != "" {
		return k
	}
	return strings.ToLower(strings.TrimSpace(rep.Title) + "|" + strings.Join(rep.Artists, ","))
}

// djNowPlaying is what SoundDock Desktop sends whenever Spotify changes song,
// pauses, resumes or seeks, and every few seconds while it plays.
func (s *Server) djNowPlaying(w http.ResponseWriter, r *http.Request) {
	var rep djReport
	if err := decodeJSON(r, &rep); err != nil {
		writeErr(w, 400, "invalid", err.Error())
		return
	}
	u := currentUser(r)
	target, err := s.djTargetFor(r, rep.SessionID)
	if err != nil {
		writeErr(w, 400, "dj_target", err.Error())
		return
	}
	ctx := r.Context()
	if !s.mayDJSession(ctx, target.SessionID, u.ID) {
		writeJSON(w, 409, map[string]any{"code": "party_forbidden", "message": "ask the party host to make you a DJ", "status": "blocked", "target": target})
		return
	}
	holder, err := s.claimDJ(ctx, target.SessionID, u.ID)
	if errors.Is(err, errDJBusy) {
		writeJSON(w, 409, map[string]any{"code": "dj_busy", "message": holder.Name + " is DJing and is in a higher or equal group", "status": "busy", "holder": holder, "target": target})
		return
	}
	if err != nil {
		writeErr(w, 500, "dj", err.Error())
		return
	}
	mu := djLock(target.SessionID)
	if !mu.TryLock() {
		writeJSON(w, 202, map[string]any{"status": "working", "target": target})
		return
	}
	defer mu.Unlock()

	reply := func(status string, row djRow) {
		out := map[string]any{"status": status, "target": target, "title": row.Title, "artist": row.Artist}
		if row.TrackID != nil {
			out["track_id"] = row.TrackID.String()
		}
		writeJSON(w, 200, out)
	}
	sid := target.SessionID
	row := s.djRow(ctx, sid)
	title := strings.TrimSpace(rep.Title)
	if title == "" {
		reply("idle", row)
		return
	}
	key := djTrackKey(rep)
	if key != row.TrackKey {
		row = s.djStartTrack(r, sid, key, rep)
		if row.Status != "playing" {
			reply(row.Status, row)
			return
		}
	} else if row.TrackID == nil {
		reply(row.Status, row)
		return
	}
	s.djSync(r, sid, *row.TrackID, rep)
	status := "playing"
	if !rep.Playing {
		status = "paused"
	}
	reply(status, row)
}

// djStartTrack finds the song (library first, then the normal search and
// download) and plays it now in the session.
func (s *Server) djStartTrack(r *http.Request, sid uuid.UUID, key string, rep djReport) djRow {
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	u := currentUser(r)
	artist := strings.Join(rep.Artists, ", ")
	row := djRow{TrackKey: key, Title: rep.Title, Artist: artist}
	save := func() {
		_, _ = s.Pool.Exec(context.WithoutCancel(ctx), `
			UPDATE dj_sessions SET track_key=$2, track_id=$3, title=$4, artist=$5, status=$6, heartbeat_at=now()
			WHERE session_id=$1`, sid, row.TrackKey, row.TrackID, row.Title, row.Artist, row.Status)
	}
	libs := s.libraryIDsFor(ctx, u, "stream")
	found := s.resolveOne(ctx, libs, resolveIn{Title: rep.Title, Artists: rep.Artists, Album: rep.Album, DurationMS: rep.DurationMS})
	if found.Ref == "" {
		row.Status = "not_found"
		save()
		return row
	}
	hints := []queueTrackHint{{ID: found.Ref, Title: rep.Title, Artist: artist, DurationMS: rep.DurationMS}}
	actx, refs := s.acquirePlayCtx(r.WithContext(ctx), []string{found.Ref}, hints)
	ids, err := s.resolvePlayTracks(actx, refs)
	if err != nil || len(ids) == 0 {
		row.Status = "not_found"
		save()
		return row
	}
	pctx := s.withQueueRequester(r.WithContext(ctx))
	if err := s.djPlayNow(pctx, sid, ids[0]); err != nil {
		row.Status = "error"
		save()
		return row
	}
	row.TrackID = &ids[0]
	row.Status = "playing"
	save()
	return row
}

// djPlayNow puts the song right after the current one and jumps to it, so
// the rest of the queue stays as it was.
func (s *Server) djPlayNow(ctx context.Context, sid, track uuid.UUID) error {
	if err := s.Play.Add(ctx, sid, []uuid.UUID{track}, true); err != nil {
		return err
	}
	q, err := s.Play.Get(ctx, sid)
	if err != nil {
		return err
	}
	idx := -1
	items, _ := q["items"].([]map[string]any)
	cur, _ := q["current_index"].(int)
	for i := len(items) - 1; i >= 0; i-- {
		if id, _ := items[i]["track_id"].(uuid.UUID); id == track && (idx < 0 || i == cur+1) {
			idx = i
		}
	}
	if idx < 0 {
		return errors.New("song did not reach the queue")
	}
	if err := s.Play.Control(ctx, sid, "index", map[string]any{"index": idx}); err != nil {
		return err
	}
	return s.Play.Control(ctx, sid, "resume", nil)
}

// djSync mirrors pause, resume and big position jumps from Spotify.
func (s *Server) djSync(r *http.Request, sid, track uuid.UUID, rep djReport) {
	ctx := s.withQueueRequester(r)
	var status string
	var cur *uuid.UUID
	var pos int
	err := s.Pool.QueryRow(ctx, `
		SELECT status, current_track_id,
			position_ms + CASE WHEN status='playing' AND checkpoint_at IS NOT NULL
				THEN (extract(epoch FROM now()-checkpoint_at)*1000)::int ELSE 0 END
		FROM playback_sessions WHERE id=$1`, sid).Scan(&status, &cur, &pos)
	if err != nil || cur == nil || *cur != track {
		// Someone moved on in SoundDock; follow Spotify again on its next song.
		return
	}
	switch {
	case rep.Playing && status != "playing":
		_ = s.Play.Control(ctx, sid, "seek", map[string]any{"position_ms": rep.PositionMS})
		_ = s.Play.Control(ctx, sid, "resume", nil)
	case !rep.Playing && status == "playing":
		_ = s.Play.Control(ctx, sid, "pause", map[string]any{"position_ms": rep.PositionMS})
	case rep.Playing && abs(pos-rep.PositionMS) > djDriftMS:
		_ = s.Play.Control(ctx, sid, "seek", map[string]any{"position_ms": rep.PositionMS})
	}
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// djStop gives up the DJ seat wherever the caller holds it.
func (s *Server) djStop(w http.ResponseWriter, r *http.Request) {
	_, err := s.Pool.Exec(r.Context(), `DELETE FROM dj_sessions WHERE user_id=$1`, currentUser(r).ID)
	if err != nil {
		writeErr(w, 500, "dj", err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// djStatus says where the caller would DJ and who is DJing there now.
func (s *Server) djStatus(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	out := map[string]any{"allowed": u.IsAdmin || slices.Contains(u.Permissions, "party.dj")}
	target, err := s.djTargetFor(r, nil)
	if err == nil {
		out["target"] = target
		var holder uuid.UUID
		var name, title, artist, status string
		var beat time.Time
		err := s.Pool.QueryRow(r.Context(), `
			SELECT d.user_id, coalesce(nullif(u.display_name,''), u.username), d.title, d.artist, d.status, d.heartbeat_at
			FROM dj_sessions d JOIN users u ON u.id=d.user_id WHERE d.session_id=$1`, target.SessionID).
			Scan(&holder, &name, &title, &artist, &status, &beat)
		if err == nil && time.Since(beat) < djStaleAfter {
			out["dj"] = map[string]any{"user_id": holder, "name": name, "title": title, "artist": artist, "status": status, "you": holder == u.ID}
		}
	}
	writeJSON(w, 200, out)
}

// sessionDJ is the active Spotify DJ of a session, for players to show.
func (s *Server) sessionDJ(ctx context.Context, sid uuid.UUID) map[string]any {
	var name, title, artist string
	var beat time.Time
	err := s.Pool.QueryRow(ctx, `
		SELECT coalesce(nullif(u.display_name,''), u.username), d.title, d.artist, d.heartbeat_at
		FROM dj_sessions d JOIN users u ON u.id=d.user_id WHERE d.session_id=$1`, sid).Scan(&name, &title, &artist, &beat)
	if err != nil || time.Since(beat) >= djStaleAfter {
		return nil
	}
	return map[string]any{"name": name, "title": title, "artist": artist, "source": "spotify"}
}
