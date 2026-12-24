-- A staged domain change can be of a path of a domain (hostname
-- shop.example.com/api), which its service may get without the path.
ALTER TABLE staged_domains ADD COLUMN strip_prefix BOOLEAN NOT NULL DEFAULT 0;
