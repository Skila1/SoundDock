DROP VIEW IF EXISTS user_effective_permissions;
DROP VIEW IF EXISTS role_effective_permissions;
-- Give User back what Uploaders allowed, then drop the explicit denies.
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id FROM roles r, permissions p
WHERE r.name = 'User' AND p.name IN ('library.upload', 'library.import_url')
ON CONFLICT DO NOTHING;
DELETE FROM role_permissions WHERE NOT allowed;
ALTER TABLE role_permissions DROP COLUMN IF EXISTS allowed;
ALTER TABLE roles DROP COLUMN IF EXISTS position;
