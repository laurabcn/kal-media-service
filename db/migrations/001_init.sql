CREATE TABLE media (
    id           uuid PRIMARY KEY,
    kind         text        NOT NULL CHECK (kind IN ('image', 'video')),
    content_type text        NOT NULL,
    object_key   text        NOT NULL,
    status       text        NOT NULL DEFAULT 'awaiting_upload'
                 CHECK (status IN ('awaiting_upload', 'queued', 'processing', 'ready', 'failed')),
    attempts     integer     NOT NULL DEFAULT 0,
    last_error   text        NOT NULL DEFAULT '',
    run_after    timestamptz NOT NULL DEFAULT now(),
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX media_claimable_idx ON media (run_after) WHERE status IN ('queued', 'processing');
