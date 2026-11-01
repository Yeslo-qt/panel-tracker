-- Panel Tracker schema. PostgreSQL is the single source of truth.
--
-- Rules live in Go (internal/core/machine.go). Reactions live HERE, in triggers, so they fire for
-- EVERY writer: the app, another service, or a plain UPDATE typed in psql:
--   status change  -> history row + outbox job (move files) + follow-up jobs (webhook) + NOTIFY
--   insert/delete  -> history row + NOTIFY
-- Everything above happens in the same transaction as the change, or not at all.
-- NOTIFY is transactional too: clients are told only about changes that were really committed.

CREATE TABLE panels (
    id         TEXT        PRIMARY KEY,
    project    TEXT        NOT NULL DEFAULT '',
    title      TEXT        NOT NULL DEFAULT '',
    note       TEXT        NOT NULL DEFAULT '',
    manual     BOOLEAN     NOT NULL DEFAULT FALSE,
    status     TEXT        NOT NULL CHECK (status IN
               ('ready_to_back_check', 'ready_to_send', 'sent_to_client', 'problem', 'hold')),
    version    BIGINT      NOT NULL DEFAULT 1,      -- bumped by trigger on every status / meta change
    fs_state   TEXT        NOT NULL DEFAULT 'synced' CHECK (fs_state IN ('synced', 'pending', 'failed')),
    fs_error   TEXT        NOT NULL DEFAULT '',
    updated_by TEXT        NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX panels_status_idx   ON panels (status);
CREATE INDEX panels_fs_state_idx ON panels (fs_state) WHERE fs_state <> 'synced';

CREATE TABLE history (
    id          BIGSERIAL   PRIMARY KEY,
    ts          TIMESTAMPTZ NOT NULL DEFAULT now(),
    actor       TEXT        NOT NULL DEFAULT '',
    action      TEXT        NOT NULL,
    panel_id    TEXT        NOT NULL DEFAULT '',     -- no FK: history outlives deleted panels
    from_status TEXT        NOT NULL DEFAULT '',
    to_status   TEXT        NOT NULL DEFAULT '',
    details     TEXT        NOT NULL DEFAULT ''
);
CREATE INDEX history_panel_idx ON history (panel_id, id DESC);
CREATE INDEX history_ts_idx    ON history (ts);

-- Transactional outbox: side effects are queued in the same transaction as the status change and
-- executed afterwards by a worker (lease + SKIP LOCKED, so any number of clients can run workers).
CREATE TABLE outbox (
    id           BIGSERIAL   PRIMARY KEY,
    kind         TEXT        NOT NULL,                -- fs.route | fs.trash | webhook
    panel_id     TEXT        NOT NULL DEFAULT '',
    payload      JSONB       NOT NULL DEFAULT '{}'::jsonb,
    status       TEXT        NOT NULL DEFAULT 'pending'
                 CHECK (status IN ('pending', 'done', 'failed', 'cancelled')),
    attempts     INT         NOT NULL DEFAULT 0,
    run_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    after_job    BIGINT      REFERENCES outbox (id) ON DELETE CASCADE,  -- runs only after that job is done
    locked_by    TEXT        NOT NULL DEFAULT '',
    locked_until TIMESTAMPTZ,
    last_error   TEXT        NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at  TIMESTAMPTZ
);
CREATE INDEX outbox_pending_idx ON outbox (run_at, id) WHERE status = 'pending';
CREATE INDEX outbox_panel_idx   ON outbox (panel_id)   WHERE status = 'pending';

-- Follow-up effects that start only AFTER the files reached their new folder. Data, not code:
-- add a row here to make another status trigger a webhook.
CREATE TABLE status_effects (
    to_status TEXT NOT NULL,
    kind      TEXT NOT NULL,
    PRIMARY KEY (to_status, kind)
);
INSERT INTO status_effects (to_status, kind) VALUES
    ('ready_to_send', 'webhook'),
    ('sent_to_client', 'webhook');

-- Who is acting: the app sets  panel_tracker.actor  per transaction; plain SQL falls back to the DB user.
CREATE FUNCTION pt_actor() RETURNS text
LANGUAGE sql STABLE AS $$
    SELECT COALESCE(NULLIF(current_setting('panel_tracker.actor', true), ''), session_user::text)
$$;

CREATE FUNCTION panels_before_update() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status IS DISTINCT FROM OLD.status THEN
        NEW.version    := OLD.version + 1;
        NEW.fs_state   := 'pending';          -- files must follow the new status
        NEW.fs_error   := '';
        NEW.updated_by := pt_actor();
        NEW.updated_at := now();
    ELSIF (NEW.project, NEW.title, NEW.note) IS DISTINCT FROM (OLD.project, OLD.title, OLD.note) THEN
        NEW.version    := OLD.version + 1;
        NEW.updated_by := pt_actor();
        NEW.updated_at := now();
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER panels_bu BEFORE UPDATE ON panels
    FOR EACH ROW EXECUTE FUNCTION panels_before_update();

CREATE FUNCTION panels_after_change() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    v_actor text    := pt_actor();
    v_comp  boolean := COALESCE(current_setting('panel_tracker.compensation', true), '') = 'on';
    v_pl    jsonb;
    v_route bigint;
BEGIN
    IF TG_OP = 'INSERT' THEN
        INSERT INTO history (actor, action, panel_id, to_status, details)
        VALUES (v_actor, CASE WHEN NEW.manual THEN 'panel_created' ELSE 'panel_registered' END,
                NEW.id, NEW.status, 'status=' || NEW.status);
        PERFORM pg_notify('panel_events', jsonb_build_object(
            'kind', 'panel_created', 'panelId', NEW.id, 'to', NEW.status,
            'version', NEW.version, 'fsState', NEW.fs_state, 'actor', v_actor)::text);
        RETURN NULL;
    END IF;

    IF TG_OP = 'DELETE' THEN
        INSERT INTO history (actor, action, panel_id, from_status)
        VALUES (v_actor, 'panel_deleted', OLD.id, OLD.status);
        PERFORM pg_notify('panel_events', jsonb_build_object(
            'kind', 'panel_deleted', 'panelId', OLD.id, 'from', OLD.status,
            'version', OLD.version, 'actor', v_actor)::text);
        RETURN NULL;
    END IF;

    -- UPDATE
    IF NEW.status IS DISTINCT FROM OLD.status THEN
        INSERT INTO history (actor, action, panel_id, from_status, to_status)
        VALUES (NEW.updated_by, 'status_changed', NEW.id, OLD.status, NEW.status);

        v_pl := jsonb_build_object('from', OLD.status, 'to', NEW.status, 'version', NEW.version,
                                   'actor', NEW.updated_by, 'compensation', v_comp);
        INSERT INTO outbox (kind, panel_id, payload) VALUES ('fs.route', NEW.id, v_pl)
        RETURNING id INTO v_route;
        IF NOT v_comp THEN   -- a rollback must not notify anybody
            INSERT INTO outbox (kind, panel_id, payload, after_job)
            SELECT e.kind, NEW.id, v_pl, v_route FROM status_effects e WHERE e.to_status = NEW.status;
        END IF;

        PERFORM pg_notify('panel_events', jsonb_build_object(
            'kind', 'status_changed', 'panelId', NEW.id, 'from', OLD.status, 'to', NEW.status,
            'version', NEW.version, 'fsState', NEW.fs_state, 'actor', NEW.updated_by)::text);

    ELSIF (NEW.project, NEW.title, NEW.note) IS DISTINCT FROM (OLD.project, OLD.title, OLD.note) THEN
        INSERT INTO history (actor, action, panel_id, details)
        VALUES (NEW.updated_by, 'panel_updated', NEW.id, 'title/note edited');
        PERFORM pg_notify('panel_events', jsonb_build_object(
            'kind', 'panel_updated', 'panelId', NEW.id, 'version', NEW.version,
            'actor', NEW.updated_by)::text);

    ELSIF (NEW.fs_state, NEW.fs_error) IS DISTINCT FROM (OLD.fs_state, OLD.fs_error) THEN
        PERFORM pg_notify('panel_events', jsonb_build_object(
            'kind', 'fs_state', 'panelId', NEW.id, 'version', NEW.version,
            'fsState', NEW.fs_state, 'fsError', left(NEW.fs_error, 300))::text);
    END IF;
    RETURN NULL;
END $$;

CREATE TRIGGER panels_ai AFTER INSERT OR UPDATE OR DELETE ON panels
    FOR EACH ROW EXECUTE FUNCTION panels_after_change();
