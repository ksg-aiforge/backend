CREATE TABLE IF NOT EXISTS catalog_work (
    url STRING NOT NULL PRIMARY KEY,
    priority INT8 NOT NULL DEFAULT 1,
    retry_at TIMESTAMPTZ DEFAULT now(),
    attempts INT8 NOT NULL DEFAULT 0,
    lease_token STRING,
    lease_until TIMESTAMPTZ,
    last_error STRING
);

CREATE INDEX IF NOT EXISTS catalog_work_due_idx ON catalog_work (priority, url)
    STORING (retry_at, lease_until) WHERE retry_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS catalog_seed (
    file STRING NOT NULL PRIMARY KEY,
    seeded_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    urls INT8 NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS catalog_products (
    product_id INT8 NOT NULL PRIMARY KEY,
    url STRING NOT NULL DEFAULT '',
    vendor_slug STRING NOT NULL DEFAULT '',
    vendor STRING NOT NULL DEFAULT '',
    sku STRING NOT NULL DEFAULT '',
    name STRING NOT NULL DEFAULT '',
    type STRING NOT NULL DEFAULT '',
    category1 STRING NOT NULL DEFAULT '',
    category2 STRING NOT NULL DEFAULT '',
    price DECIMAL,
    has_vat BOOL,
    vat_percent INT8,
    min_quantity INT8 NOT NULL DEFAULT 1,
    description STRING NOT NULL DEFAULT '',
    params JSONB NOT NULL DEFAULT '[]',
    images JSONB NOT NULL DEFAULT '[]',
    raw_key STRING NOT NULL DEFAULT '',
    parser_version INT8 NOT NULL DEFAULT 0,
    fetched_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    removed_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS catalog_products_url_idx ON catalog_products (url);

-- Procurement search reads live products by vendor and by category.
CREATE INDEX IF NOT EXISTS catalog_products_vendor_idx ON catalog_products (vendor_slug) WHERE removed_at IS NULL;

CREATE INDEX IF NOT EXISTS catalog_products_category_idx ON catalog_products (category1, category2)
    WHERE removed_at IS NULL;

CREATE SEQUENCE IF NOT EXISTS catalog_category_id_seq;

CREATE TABLE IF NOT EXISTS catalog_categories (
    category1 STRING NOT NULL,
    category2 STRING NOT NULL DEFAULT '',
    id INT8 NOT NULL DEFAULT nextval('catalog_category_id_seq'),
    PRIMARY KEY (category1, category2),
    UNIQUE INDEX catalog_categories_id_idx (id)
);
