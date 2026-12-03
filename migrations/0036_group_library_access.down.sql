DROP VIEW IF EXISTS user_library_access;
DROP VIEW IF EXISTS role_library_access;
DELETE FROM library_grants WHERE role_id IS NOT NULL AND cardinality(actions) = 0;
ALTER TABLE library_grants DROP COLUMN IF EXISTS denied;
