-- +goose Up
CREATE TABLE channels (
    id                uuid PRIMARY KEY,
    project_id        uuid NOT NULL,
    name              text NOT NULL,
    kind              text NOT NULL,             -- telegram, slack, webhook
    address           text NOT NULL,             -- чат или адрес, у slack пусто: он весь секрет
    sealed            bytea NOT NULL,            -- токен бота, адрес Slack или ключ подписи
    failure_threshold integer NOT NULL,
    enabled           boolean NOT NULL DEFAULT true,
    created_at        timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT channels_name UNIQUE (project_id, name)
);

-- Последние итоги каждого расписания: по ним считаются неудачи подряд.
CREATE TABLE results (
    run_id       uuid PRIMARY KEY,
    schedule_id  uuid NOT NULL,
    scheduled_at timestamptz NOT NULL,
    failed       boolean NOT NULL,
    revision     integer NOT NULL
);
CREATE INDEX results_schedule ON results (schedule_id, scheduled_at DESC);

-- О чём канал уже знает: тревога ушла, а восстановления ещё не было.
CREATE TABLE incidents (
    channel_id  uuid NOT NULL REFERENCES channels ON DELETE CASCADE,
    schedule_id uuid NOT NULL,
    since       timestamptz NOT NULL,
    PRIMARY KEY (channel_id, schedule_id)
);

CREATE TABLE deliveries (
    id              uuid PRIMARY KEY,
    project_id      uuid NOT NULL,
    channel_id      uuid NOT NULL REFERENCES channels ON DELETE CASCADE,
    schedule_id     uuid NOT NULL,
    scenario_id     uuid NOT NULL,
    scenario_name   text NOT NULL DEFAULT '',
    run_id          uuid NOT NULL,
    kind            text NOT NULL,               -- FAILURE, RECOVERY
    status          text NOT NULL DEFAULT 'PENDING', -- PENDING, SENT, FAILED
    details         jsonb NOT NULL,              -- alert.Details
    attempts        integer NOT NULL DEFAULT 0,
    last_error      text NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now(),
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT deliveries_once UNIQUE (run_id, channel_id, kind)
);
CREATE INDEX deliveries_due ON deliveries (next_attempt_at) WHERE status = 'PENDING';
CREATE INDEX deliveries_project ON deliveries (project_id, id);
CREATE INDEX deliveries_channel ON deliveries (channel_id);

-- Докуда прочитан поток итогов.
CREATE TABLE cursor (
    one      boolean PRIMARY KEY DEFAULT true CHECK (one),
    position bigint NOT NULL
);
INSERT INTO cursor (position) VALUES (0);

-- +goose Down
DROP TABLE cursor, deliveries, incidents, results, channels;
