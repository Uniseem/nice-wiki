ALTER TABLE providers ADD COLUMN credential_cursor INTEGER NOT NULL DEFAULT 0;

ALTER TABLE credentials ADD COLUMN pool_member INTEGER NOT NULL DEFAULT 0 CHECK (pool_member IN (0, 1));
ALTER TABLE credentials ADD COLUMN enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1));
ALTER TABLE credentials ADD COLUMN label TEXT NOT NULL DEFAULT '';

UPDATE credentials SET pool_member = 1
WHERE EXISTS (
    SELECT 1 FROM providers p
    WHERE p.provider_id = credentials.provider_id
      AND p.credential_version = credentials.credential_version
      AND p.data_epoch = credentials.data_epoch
);
