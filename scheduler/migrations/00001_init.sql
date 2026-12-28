-- +goose Up
CREATE TABLE schedules (
    id              uuid PRIMARY KEY,
    project_id      uuid NOT NULL,
    scenario_id     uuid NOT NULL,
    cron            text NOT NULL,
    timezone        text NOT NULL,
    pool            text NOT NULL,
    enabled         boolean NOT NULL DEFAULT true,
    disabled_reason text NOT NULL DEFAULT '',
    next_run_at     timestamptz NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX schedules_due ON schedules (next_run_at) WHERE enabled;
CREATE INDEX schedules_project ON schedules (project_id);
CREATE INDEX schedules_scenario ON schedules (scenario_id);

CREATE TABLE runs (
    id            uuid PRIMARY KEY,
    project_id    uuid NOT NULL,
    scenario_id   uuid NOT NULL,
    schedule_id   uuid,               -- NULL у запуска вручную
    request_id    text NOT NULL DEFAULT '',
    pool          text NOT NULL,
    status        text NOT NULL,
    revision      integer NOT NULL DEFAULT 1,
    reason        text NOT NULL DEFAULT '',
    scheduled_at  timestamptz NOT NULL,
    started_at    timestamptz,
    finished_at   timestamptz,
    exit_code     integer,
    agent         text NOT NULL DEFAULT '',
    key_id        text NOT NULL DEFAULT '', -- кто взял запуск, только он может отчитаться
    lease_until   timestamptz,
    claim         uuid,               -- бронь на время похода за секретами
    claimed_until timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now()
);
-- У расписания не больше одного живого запуска.
CREATE UNIQUE INDEX runs_active ON runs (schedule_id) WHERE status IN ('QUEUED', 'RUNNING');
-- Один срок, один запуск.
CREATE UNIQUE INDEX runs_tick ON runs (schedule_id, scheduled_at);
-- Повтор ручного запуска.
CREATE UNIQUE INDEX runs_request ON runs (project_id, request_id) WHERE request_id <> '';
CREATE INDEX runs_queue ON runs (pool, id) WHERE status = 'QUEUED';
CREATE INDEX runs_lease ON runs (lease_until) WHERE status = 'RUNNING';
CREATE INDEX runs_project ON runs (project_id, id DESC);
CREATE INDEX runs_scenario ON runs (scenario_id, id DESC);

-- Журнал завершённых запусков. Снимок, а не ссылка: читатель, который отстал,
-- должен увидеть и LOST, и сменивший его PASSED.
CREATE TABLE finished (
    position   bigserial PRIMARY KEY,
    run        bytea NOT NULL,        -- canaryguard.v1.Run
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE agents (
    name         text NOT NULL,
    pool         text NOT NULL,
    last_seen_at timestamptz NOT NULL,
    PRIMARY KEY (name, pool)
);

-- +goose Down
DROP TABLE agents, finished, runs, schedules;
