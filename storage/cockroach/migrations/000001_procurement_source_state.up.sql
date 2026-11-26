CREATE TABLE procurement_source_state (
    source STRING PRIMARY KEY,
    first_completed BOOL NOT NULL DEFAULT false,
    completed_through TIMESTAMPTZ
);
