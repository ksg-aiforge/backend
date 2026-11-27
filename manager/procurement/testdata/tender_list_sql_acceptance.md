# Tender list SQL acceptance

The JSON file beside this note is the reference produced by the deployed Go
filter/sort/page algorithm at `2026-11-27T12:00:00Z`. The test calls the public
`TenderReadManager.List` entry point over an isolated CockroachDB schema.

Run the comparison:

```sh
TEST_CRDB_DSN='postgresql://root@127.0.0.1:32780/qa_audit_1127?sslmode=disable' \
  go test ./manager/procurement -run '^TestTenderListSQL' -count=1
```

The same command walks every supported sort, including the default queue, to
the end with two-row pages. It compares the combined cursor walk with a single
10,000-row response and rejects malformed tokens or tokens from another query.

Only when intentionally recapturing the pre-SQL reference:

```sh
TEST_CRDB_DSN='postgresql://root@127.0.0.1:32780/qa_audit_1127?sslmode=disable' \
  UPDATE_TENDER_LIST_SQL_GOLDEN=1 \
  go test ./manager/procurement -run '^TestTenderListSQLAcceptance$' -count=1
```
