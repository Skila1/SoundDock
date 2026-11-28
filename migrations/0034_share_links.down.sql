DROP TABLE IF EXISTS share_link_tracks;
DROP TABLE IF EXISTS share_links;
DELETE FROM permissions WHERE name = 'share.create';
