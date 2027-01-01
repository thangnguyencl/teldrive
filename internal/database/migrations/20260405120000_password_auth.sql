-- +goose Up
-- +goose StatementBegin
ALTER TABLE teldrive.users
  ADD COLUMN IF NOT EXISTS password_hash text,
  ADD COLUMN IF NOT EXISTS password_changed_at timestamptz;

CREATE UNIQUE INDEX IF NOT EXISTS users_username_lower_unq
  ON teldrive.users (lower(user_name))
  WHERE password_hash IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS teldrive.users_username_lower_unq;

ALTER TABLE teldrive.users
  DROP COLUMN IF EXISTS password_hash,
  DROP COLUMN IF EXISTS password_changed_at;
-- +goose StatementEnd
