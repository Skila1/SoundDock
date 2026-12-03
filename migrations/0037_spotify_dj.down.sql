DROP TABLE IF EXISTS desktop_pairings;
DROP TABLE IF EXISTS dj_sessions;
DELETE FROM role_permissions WHERE permission_id = (SELECT id FROM permissions WHERE name = 'party.dj');
DELETE FROM permissions WHERE name = 'party.dj';
