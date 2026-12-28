-- +goose Up
-- Все события подряд, логи тоже. pos задаёт порядок для живого потока.
CREATE TABLE events (
    pos         bigserial PRIMARY KEY,
    run_id      uuid NOT NULL,
    project_id  uuid NOT NULL,
    scenario_id uuid NOT NULL,
    event_id    text NOT NULL,
    kind        smallint NOT NULL,     -- номер поля в oneof Event.kind
    body        bytea NOT NULL,        -- canaryguard.v1.Event
    created_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT events_once UNIQUE (run_id, event_id)
);
CREATE INDEX events_run ON events (run_id, pos);

-- Итоги шагов, собранные из событий. Здесь только то, что сообщил тест: шаг,
-- который не ответил, остаётся RUNNING, а упавшим его показывают при чтении.
CREATE TABLE steps (
    run_id      uuid NOT NULL,
    milestone   text NOT NULL,
    step        text NOT NULL,
    status      text NOT NULL,         -- RUNNING, PASSED, FAILED
    started_at  timestamptz NOT NULL,
    duration_ms integer NOT NULL DEFAULT 0,
    error       text NOT NULL DEFAULT '',
    first_pos   bigint NOT NULL,
    PRIMARY KEY (run_id, milestone, step)
);

-- Итоги запусков из потока scheduler.
CREATE TABLE runs (
    id          uuid PRIMARY KEY,
    project_id  uuid NOT NULL,
    scenario_id uuid NOT NULL,
    status      text NOT NULL,
    revision    integer NOT NULL,
    reason      text NOT NULL,
    started_at  timestamptz,
    finished_at timestamptz NOT NULL,
    duration_ms integer NOT NULL,
    body        bytea NOT NULL         -- canaryguard.v1.Run
);
CREATE INDEX runs_scenario ON runs (scenario_id, finished_at);
CREATE INDEX runs_project ON runs (project_id, scenario_id, finished_at);

-- Докуда прочитан поток итогов.
CREATE TABLE cursor (
    one      boolean PRIMARY KEY DEFAULT true CHECK (one),
    position bigint NOT NULL
);
INSERT INTO cursor (position) VALUES (0);

-- +goose Down
DROP TABLE cursor, runs, steps, events;
