-- Group order and allow/deny/inherit permissions.
--
-- Groups are ordered: Administrator is always highest, User always lowest.
-- A role_permissions row is an explicit Allow (allowed=true) or Deny
-- (allowed=false); no row means Inherit, the value of the next group below.
-- A person's permissions are those of their highest group.
ALTER TABLE roles ADD COLUMN IF NOT EXISTS position INT NOT NULL DEFAULT 0;
ALTER TABLE role_permissions ADD COLUMN IF NOT EXISTS allowed BOOLEAN NOT NULL DEFAULT TRUE;

-- New group for uploading, just above User. Reuse one with that name.
INSERT INTO roles (name, description, is_system)
VALUES ('Uploaders', 'Can upload music and import it from a link', FALSE)
ON CONFLICT (name) DO NOTHING;

-- Order: User 0, Uploaders 1, other groups by name, Administrator on top.
UPDATE roles SET position = 0 WHERE name = 'User';
UPDATE roles SET position = 1 WHERE name = 'Uploaders';
WITH c AS (
    SELECT id, row_number() OVER (ORDER BY lower(name), id) + 1 AS n
    FROM roles WHERE name NOT IN ('Administrator', 'User', 'Uploaders')
)
UPDATE roles r SET position = c.n FROM c WHERE c.id = r.id;
UPDATE roles SET position = 1000000 WHERE name = 'Administrator';

-- Everyone who can upload or import from a link today keeps that through
-- Uploaders, then User stops allowing it so new accounts start without it.
INSERT INTO user_roles (user_id, role_id)
SELECT DISTINCT ur.user_id, up.id
FROM user_roles ur
JOIN role_permissions rp ON rp.role_id = ur.role_id
JOIN permissions p ON p.id = rp.permission_id AND p.name IN ('library.upload', 'library.import_url')
JOIN roles r ON r.id = ur.role_id AND r.name <> 'Administrator'
CROSS JOIN roles up
WHERE up.name = 'Uploaders'
ON CONFLICT DO NOTHING;

INSERT INTO role_permissions (role_id, permission_id, allowed)
SELECT r.id, p.id, TRUE FROM roles r, permissions p
WHERE r.name = 'Uploaders' AND p.name IN ('library.upload', 'library.import_url')
ON CONFLICT (role_id, permission_id) DO UPDATE SET allowed = TRUE;

DELETE FROM role_permissions
WHERE role_id = (SELECT id FROM roles WHERE name = 'User')
  AND permission_id IN (SELECT id FROM permissions WHERE name IN ('library.upload', 'library.import_url'));

-- A group's value for each permission: Administrator has everything;
-- otherwise the nearest explicit setting at or below it, or off.
CREATE OR REPLACE VIEW role_effective_permissions AS
SELECT r.id AS role_id, p.name AS permission,
    CASE WHEN r.name = 'Administrator' THEN TRUE ELSE coalesce(src.allowed, FALSE) END AS allowed,
    CASE WHEN r.name = 'Administrator' THEN r.id ELSE src.role_id END AS source_role_id
FROM roles r
CROSS JOIN permissions p
LEFT JOIN LATERAL (
    SELECT rp.allowed, r2.id AS role_id
    FROM role_permissions rp JOIN roles r2 ON r2.id = rp.role_id
    WHERE rp.permission_id = p.id AND r2.position <= r.position AND r2.name <> 'Administrator'
    ORDER BY r2.position DESC, r2.name
    LIMIT 1
) src ON r.name <> 'Administrator';

-- A person's value: that of their highest group.
CREATE OR REPLACE VIEW user_effective_permissions AS
SELECT DISTINCT ON (ur.user_id, e.permission)
    ur.user_id, e.permission, e.allowed, ur.role_id AS decided_by
FROM user_roles ur
JOIN roles r ON r.id = ur.role_id
JOIN role_effective_permissions e ON e.role_id = ur.role_id
ORDER BY ur.user_id, e.permission, r.position DESC, r.name;
