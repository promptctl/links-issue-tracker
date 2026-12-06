-- +goose Up
-- One row per apply of a project config into the store: the content of the
-- committed .lit/config.toml that was put in force, who put it there and
-- when. Applies are append-only: an apply replaces the applies it was decided
-- over and leaves them readable, and the config in force is the newest of the
-- applies no apply was decided over. over_ids is the ids of the applies this one
-- was decided over, joined by commas, the empty text for none: every apply no
-- other had been decided over when it was made. content holds the config
-- whole, in the clean form git commits, at any size a config takes. An
-- expand: it sets no min_writer_schema, so every released lit keeps reading,
-- writing and syncing the store, and runs on its own working file.
-- +goose StatementBegin
CREATE TABLE config_applies (
  id VARCHAR(191) NOT NULL,
  content LONGTEXT NOT NULL,
  over_ids TEXT NOT NULL,
  created_at VARCHAR(64) NOT NULL,
  created_by TEXT NOT NULL,
  PRIMARY KEY (id)
);
-- +goose StatementEnd

-- +goose Down
-- The applies are stashed before the drop; the next Up's restore
-- (migrations.Restores) re-inserts them.
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS schema_stash (
  table_name VARCHAR(64) NOT NULL,
  row_key VARCHAR(767) NOT NULL,
  column_name VARCHAR(64) NOT NULL,
  value JSON NOT NULL,
  PRIMARY KEY (table_name, row_key, column_name)
);
-- +goose StatementEnd
-- +goose StatementBegin
DELETE FROM schema_stash WHERE table_name = 'config_applies' AND column_name = '*';
-- +goose StatementEnd
-- +goose StatementBegin
DELETE FROM schema_stash WHERE table_name = 'config_applies' AND column_name = '*#image';
-- +goose StatementEnd
-- +goose StatementBegin
REPLACE INTO schema_stash (table_name, row_key, column_name, value) SELECT 'config_applies', CAST(t.id AS CHAR), '*', JSON_ARRAY(SUBSTRING(t.id, 1), SUBSTRING(t.content, 1), SUBSTRING(t.over_ids, 1), SUBSTRING(t.created_at, 1), SUBSTRING(t.created_by, 1)) FROM config_applies t;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TABLE config_applies;
-- +goose StatementEnd

-- +goose StatementBegin
REPLACE INTO schema_stash (table_name, row_key, column_name, value) SELECT 'config_applies', s.row_key, '*#image', JSON_ARRAY(NULL) FROM schema_stash s WHERE s.table_name = 'config_applies' AND s.column_name = '*';
-- +goose StatementEnd
