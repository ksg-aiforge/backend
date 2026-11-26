CREATE TABLE procurement_qualification (
    source STRING NOT NULL,
    external_id STRING NOT NULL,
    input_version STRING NOT NULL,
    pipeline_version STRING NOT NULL,
    retry_at TIMESTAMPTZ,
    attempts INT NOT NULL DEFAULT 0,
    lease_token STRING,
    lease_until TIMESTAMPTZ,
    admission JSONB,
    PRIMARY KEY (source, external_id),
    FOREIGN KEY (source, external_id) REFERENCES procurement (source, external_id) ON DELETE CASCADE
);

CREATE INDEX procurement_qualification_due_idx ON procurement_qualification (pipeline_version, retry_at)
    WHERE retry_at IS NOT NULL;

CREATE TABLE procurement_qualification_cursor (
    singleton BOOL PRIMARY KEY CHECK (singleton),
    source STRING NOT NULL,
    external_id STRING NOT NULL
);

INSERT INTO procurement_qualification_cursor (singleton, source, external_id) VALUES (true, '', '');
