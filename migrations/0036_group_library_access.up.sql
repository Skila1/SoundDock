-- Library access joins the group order. A group's row in library_grants
-- allows the actions in `actions` and denies those in `denied`; anything in
-- neither is inherited from the groups below. A person's access is decided by
-- their highest group. Rows for a single person still add access on top.
ALTER TABLE library_grants ADD COLUMN IF NOT EXISTS denied TEXT[] NOT NULL DEFAULT '{}';

-- Rows with no catalogue action used to mean "browse and play" unless strict
-- mode was on. Make that explicit so every row now means what it lists.
UPDATE library_grants
SET actions = actions || ARRAY['read', 'stream']
WHERE NOT (actions && ARRAY['read', 'stream', 'write'])
  AND coalesce((SELECT value::text FROM server_settings WHERE key = 'library_grants_strict'), 'false') <> 'true';

INSERT INTO server_settings (key, value) VALUES ('library_grants_strict', 'true'::jsonb)
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value;

CREATE OR REPLACE VIEW role_library_access AS
SELECT r.id AS role_id, l.id AS library_id, a.action,
    CASE WHEN r.name = 'Administrator' THEN TRUE ELSE coalesce(src.allowed, FALSE) END AS allowed,
    CASE WHEN r.name = 'Administrator' THEN r.id ELSE src.role_id END AS source_role_id
FROM roles r
CROSS JOIN libraries l
CROSS JOIN (VALUES ('read'), ('stream'), ('write')) AS a(action)
LEFT JOIN LATERAL (
    SELECT (a.action = ANY (g.actions)) AS allowed, r2.id AS role_id
    FROM library_grants g
    JOIN roles r2 ON r2.id = g.role_id
    WHERE g.library_id = l.id
      AND r2.position <= r.position
      AND r2.name <> 'Administrator'
      AND (a.action = ANY (g.actions) OR a.action = ANY (g.denied))
    ORDER BY r2.position DESC, r2.name
    LIMIT 1
) src ON r.name <> 'Administrator';

CREATE OR REPLACE VIEW user_library_access AS
SELECT DISTINCT ON (ur.user_id, e.library_id, e.action)
    ur.user_id, e.library_id, e.action, e.allowed, ur.role_id AS decided_by
FROM user_roles ur
JOIN roles r ON r.id = ur.role_id
JOIN role_library_access e ON e.role_id = ur.role_id
ORDER BY ur.user_id, e.library_id, e.action, r.position DESC, r.name;
