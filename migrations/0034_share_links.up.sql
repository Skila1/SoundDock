-- Public share links: anyone with the link can play a fixed list of songs
-- in a restricted player, with no account.
CREATE TABLE share_links (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    token TEXT NOT NULL UNIQUE,
    created_by UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('track', 'tracks', 'album', 'playlist')),
    source_id UUID,
    title TEXT NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ,
    view_count BIGINT NOT NULL DEFAULT 0,
    play_count BIGINT NOT NULL DEFAULT 0,
    last_viewed_at TIMESTAMPTZ,
    last_played_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX share_links_created_by_idx ON share_links (created_by, created_at DESC);

CREATE TABLE share_link_tracks (
    share_id UUID NOT NULL REFERENCES share_links(id) ON DELETE CASCADE,
    track_id UUID NOT NULL REFERENCES tracks(id) ON DELETE CASCADE,
    position INT NOT NULL,
    play_count BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (share_id, track_id)
);

INSERT INTO permissions (name, description) VALUES
    ('share.create', 'Create public share links to songs')
ON CONFLICT (name) DO NOTHING;

INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id FROM roles r, permissions p
WHERE r.name IN ('Administrator', 'User') AND p.name = 'share.create'
ON CONFLICT DO NOTHING;
