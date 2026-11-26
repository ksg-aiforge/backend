ALTER TABLE procurement_source_state
    ADD COLUMN IF NOT EXISTS lease_token STRING,
    ADD COLUMN IF NOT EXISTS lease_until TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS poll_mode STRING,
    ADD COLUMN IF NOT EXISTS poll_started TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS next_cursor STRING;

CREATE TABLE procurement (
    source STRING NOT NULL,
    external_id STRING NOT NULL,
    number STRING NOT NULL,
    summary JSONB NOT NULL,
    last_seen TIMESTAMPTZ NOT NULL DEFAULT now(),
    status STRING NOT NULL,
    card_hash STRING,
    next_refresh TIMESTAMPTZ,
    PRIMARY KEY (source, external_id)
);

CREATE TABLE procurement_card_version (
    source STRING NOT NULL,
    external_id STRING NOT NULL,
    hash STRING NOT NULL,
    card JSONB NOT NULL,
    first_seen TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (source, external_id, hash),
    FOREIGN KEY (source, external_id) REFERENCES procurement (source, external_id)
);

CREATE TABLE procurement_file (
    source STRING NOT NULL,
    external_id STRING NOT NULL,
    file_key STRING NOT NULL,
    file JSONB NOT NULL,
    active BOOL NOT NULL,
    content_hash STRING,
    etag STRING NOT NULL DEFAULT '',
    last_modified STRING NOT NULL DEFAULT '',
    last_seen TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (source, external_id, file_key),
    FOREIGN KEY (source, external_id) REFERENCES procurement (source, external_id)
);

CREATE TABLE procurement_file_version (
    source STRING NOT NULL,
    external_id STRING NOT NULL,
    file_key STRING NOT NULL,
    hash STRING NOT NULL,
    object JSONB NOT NULL,
    first_seen TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (source, external_id, file_key, hash),
    FOREIGN KEY (source, external_id, file_key) REFERENCES procurement_file (source, external_id, file_key)
);

CREATE TABLE procurement_observation (
    source STRING NOT NULL,
    external_id STRING NOT NULL,
    stage STRING NOT NULL,
    sha256 STRING NOT NULL,
    object JSONB NOT NULL,
    first_seen TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (source, external_id, stage, sha256)
);

CREATE TABLE procurement_work (
    source STRING NOT NULL,
    external_id STRING NOT NULL,
    stage STRING NOT NULL,
    file_key STRING NOT NULL DEFAULT '',
    retry_at TIMESTAMPTZ,
    attempts INT NOT NULL DEFAULT 0,
    lease_token STRING,
    lease_until TIMESTAMPTZ,
    last_error STRING,
    PRIMARY KEY (source, external_id, stage, file_key),
    FOREIGN KEY (source, external_id) REFERENCES procurement (source, external_id)
);
