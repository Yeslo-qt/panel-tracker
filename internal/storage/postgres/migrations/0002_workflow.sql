-- 0002: e-mail dispatch ("send first, commit after") and drop-folder intake.

-- A job may be pinned to one machine: a synced cloud folder or a local path is visible only there.
ALTER TABLE outbox ADD COLUMN node TEXT NOT NULL DEFAULT '';

-- One outgoing message per panel. The status of the PANEL changes only after the message was
-- accepted by the mail provider (see core/dispatch.go).
CREATE TABLE dispatches (
    id            BIGSERIAL   PRIMARY KEY,
    panel_id      TEXT        NOT NULL,
    recipients    TEXT[]      NOT NULL,
    subject       TEXT        NOT NULL,
    body          TEXT        NOT NULL DEFAULT '',
    status        TEXT        NOT NULL DEFAULT 'queued'
                  CHECK (status IN ('queued', 'sending', 'sent', 'failed', 'unconfirmed', 'cancelled')),
    attempts      INT         NOT NULL DEFAULT 0,
    last_error    TEXT        NOT NULL DEFAULT '',
    provider_id   TEXT        NOT NULL DEFAULT '',
    created_by    TEXT        NOT NULL DEFAULT '',
    panel_version BIGINT      NOT NULL DEFAULT 0,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    sent_at       TIMESTAMPTZ
);
CREATE INDEX dispatches_panel_idx ON dispatches (panel_id, id DESC);
-- The database itself guarantees that a panel is never being sent twice at the same time.
CREATE UNIQUE INDEX dispatches_one_open_idx ON dispatches (panel_id)
    WHERE status IN ('queued', 'sending', 'unconfirmed');

CREATE FUNCTION dispatches_notify() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('panel_events', jsonb_build_object(
        'kind', 'dispatch', 'panelId', NEW.panel_id, 'ref', NEW.id, 'actor', NEW.created_by,
        'message', NEW.status || CASE WHEN NEW.last_error <> '' THEN ': ' || left(NEW.last_error, 200) ELSE '' END
    )::text);
    RETURN NULL;
END $$;

CREATE TRIGGER dispatches_ai AFTER INSERT OR UPDATE OF status ON dispatches
    FOR EACH ROW EXECUTE FUNCTION dispatches_notify();

-- Files that arrived in a drop folder. (source, fingerprint) makes intake idempotent: the same
-- file is processed once, no matter how many clients watch the folder or how often it is scanned.
CREATE TABLE intake_files (
    source      TEXT        NOT NULL,
    fingerprint TEXT        NOT NULL,
    name        TEXT        NOT NULL DEFAULT '',
    panel_id    TEXT        NOT NULL DEFAULT '',
    outcome     TEXT        NOT NULL DEFAULT 'pending',   -- queued | done | failed | ignored | rejected
    message     TEXT        NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (source, fingerprint)
);

CREATE FUNCTION intake_notify() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('panel_events', jsonb_build_object(
        'kind', 'intake', 'panelId', NEW.panel_id,
        'message', NEW.name || ': ' || NEW.outcome || CASE WHEN NEW.message <> '' THEN ' (' || left(NEW.message, 200) || ')' ELSE '' END
    )::text);
    RETURN NULL;
END $$;

CREATE TRIGGER intake_au AFTER UPDATE OF outcome ON intake_files
    FOR EACH ROW WHEN (OLD.outcome IS DISTINCT FROM NEW.outcome)
    EXECUTE FUNCTION intake_notify();
