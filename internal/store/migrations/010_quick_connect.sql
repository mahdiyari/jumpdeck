ALTER TABLE hosts ADD COLUMN temporary INTEGER NOT NULL DEFAULT 0;

-- An old window could put a host back in quick even after Save. Keep all legacy
-- hosts and invalidate outstanding writes that still carry the old list.
UPDATE ui_state SET data = json_remove(data, '$.quick'), version = version + 1, write_id = ''
WHERE json_type(data, '$.quick') IS NOT NULL;
