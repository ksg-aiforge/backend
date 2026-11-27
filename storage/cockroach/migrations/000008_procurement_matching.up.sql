CREATE TABLE procurement_match (
 source STRING NOT NULL, external_id STRING NOT NULL, lot STRING NOT NULL, version STRING NOT NULL, scope STRING NOT NULL,
 PRIMARY KEY(source,external_id,lot)
);
CREATE TABLE procurement_match_work (
 source STRING NOT NULL, external_id STRING NOT NULL, lot STRING NOT NULL, unit STRING NOT NULL,
 input JSONB NOT NULL, output JSONB, reason STRING NOT NULL DEFAULT '', done BOOL NOT NULL DEFAULT false,
 retry_at TIMESTAMPTZ NOT NULL DEFAULT now(), attempts INT NOT NULL DEFAULT 0,
 token STRING NOT NULL DEFAULT '', lease_until TIMESTAMPTZ NOT NULL DEFAULT now(),
 PRIMARY KEY (source,external_id,lot,unit),
 FOREIGN KEY(source,external_id,lot) REFERENCES procurement_match ON DELETE CASCADE,
 INDEX due (done,retry_at,lease_until)
);
CREATE TABLE procurement_match_call (
 source STRING NOT NULL, external_id STRING NOT NULL, lot STRING NOT NULL, unit STRING NOT NULL, call_key STRING NOT NULL,
 attempts INT NOT NULL DEFAULT 0, response JSONB,
 PRIMARY KEY(source,external_id,lot,unit,call_key),
 FOREIGN KEY(source,external_id) REFERENCES procurement ON DELETE CASCADE
);
