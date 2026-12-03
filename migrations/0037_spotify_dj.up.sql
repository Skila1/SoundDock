-- SoundDock Desktop: follow what Spotify plays and DJ it into SoundDock.
INSERT INTO permissions (name, description)
VALUES ('party.dj', 'DJ from Spotify with SoundDock Desktop')
ON CONFLICT (name) DO NOTHING;

INSERT INTO role_permissions (role_id, permission_id, allowed)
SELECT r.id, p.id, TRUE FROM roles r, permissions p
WHERE r.name = 'Uploaders' AND p.name = 'party.dj'
ON CONFLICT (role_id, permission_id) DO NOTHING;

-- Who is DJing each playback session from Spotify, and what they last played.
CREATE TABLE IF NOT EXISTS dj_sessions (
    session_id UUID PRIMARY KEY REFERENCES playback_sessions(id) ON DELETE CASCADE,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source TEXT NOT NULL DEFAULT 'spotify',
    track_key TEXT NOT NULL DEFAULT '',
    track_id UUID REFERENCES tracks(id) ON DELETE SET NULL,
    title TEXT NOT NULL DEFAULT '',
    artist TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'idle',
    started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    heartbeat_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS dj_sessions_user ON dj_sessions (user_id);

-- Signing in SoundDock Desktop: the app shows a code, the person approves it
-- in the browser, and the app collects a token with its poll secret.
CREATE TABLE IF NOT EXISTS desktop_pairings (
    code TEXT PRIMARY KEY,
    poll_hash TEXT NOT NULL UNIQUE,
    device_name TEXT NOT NULL DEFAULT '',
    user_id UUID REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL
);
