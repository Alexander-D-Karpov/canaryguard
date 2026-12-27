-- +goose Up
CREATE TABLE users (
    id            uuid PRIMARY KEY,
    login         text NOT NULL CONSTRAINT users_login UNIQUE,
    password_hash text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE projects (
    id          uuid PRIMARY KEY,
    name        text NOT NULL CONSTRAINT projects_name UNIQUE,
    description text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE scenarios (
    id         uuid PRIMARY KEY,
    project_id uuid NOT NULL CONSTRAINT scenarios_project REFERENCES projects ON DELETE CASCADE,
    name       text NOT NULL,
    spec       jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT scenarios_name UNIQUE (project_id, name)
);

CREATE TABLE secrets (
    project_id uuid NOT NULL CONSTRAINT secrets_project REFERENCES projects ON DELETE CASCADE,
    name       text NOT NULL,
    sealed     bytea NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, name)
);

-- Проекты в ключе намеренно не связаны с таблицей projects: если бы удаление
-- проекта чистило список, ключ с единственным проектом получил бы доступ ко всем.
CREATE TABLE api_keys (
    id           text PRIMARY KEY,
    parent_id    text REFERENCES api_keys,
    name         text NOT NULL,
    hash         bytea NOT NULL,
    scopes       text[] NOT NULL,
    project_ids  uuid[] NOT NULL,
    pools        text[] NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz,
    last_used_at timestamptz,
    revoked_at   timestamptz
);
CREATE INDEX api_keys_parent ON api_keys (parent_id);

-- +goose Down
DROP TABLE api_keys, secrets, scenarios, projects, users;
