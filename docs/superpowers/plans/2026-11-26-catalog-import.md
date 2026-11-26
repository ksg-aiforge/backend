# План: импорт каталога store.softline.ru

Спека: `docs/superpowers/specs/2026-11-26-catalog-import-design.md`. Ветка `feat/catalog-import` (worktree `~/dev/ksg/ai_forge-backend-catalog`).
Каждая задача — отдельный коммит(ы) с английским сообщением, трейлер `Co-Authored-By: Claude Sonnet 5.5 <noreply@anthropic.com>`. Каждый исполнитель добавляет в git **только свои файлы**
(`git add <пути>`), не трогает чужие, не пушит. После задачи — запись в `docs/worklog/2026-11-26.md` (время МСК, что сделано, SHA). Проверки перед коммитом: `go build ./...`, `go vet ./...`,
`golangci-lint run ./<свои пакеты>/...`, `go test ./<свои пакеты>/...`.

## Контракт между задачами (фиксируем сейчас)

`entities/catalog.go`:

```go
type CatalogProduct struct {
    ProductID     int64
    URL           string
    VendorSlug    string
    Vendor        string
    SKU           string
    Name          string
    Type          string   // "software" | "hardware"
    Category1     string
    Category2     string
    Price         *string  // десятичная строка "39062" / "80192.06"; nil = «по запросу»
    HasVAT        *bool
    VATPercent    *int
    MinQuantity   int
    Description   string
    Params        []CatalogParam // порядок как на странице
    Images        []string
    RawKey        string   // ключ gzip-HTML в S3; заполняет manager
    ParserVersion int
    FetchedAt     time.Time
    RemovedAt     *time.Time
}
type CatalogParam struct{ Name, Value string }
type CatalogClaim struct{ URL, Token string; Attempt, Priority int }
type CatalogFailure struct{ Reason string; RetryAt *time.Time } // RetryAt == nil → окончательный отказ
type CatalogCounters struct { Queued, Leased, GaveUp map[int]int64 /* по приоритету */; Products, Priced, Removed int64 }
type CatalogFeedRun struct { ID int64; Key, SHA256 string; Offers, Categories int; CreatedAt time.Time }
```

`storage/catalog.go`:

```go
type Catalog interface {
    Transactional
    SeedFile(ctx context.Context, file string, urls []entities.CatalogSeedURL) (inserted int, already bool, err error) // идемпотентно по file; пачки внутри
    Claim(ctx context.Context, limit int, lease time.Duration) ([]entities.CatalogClaim, error)
    Complete(ctx context.Context, claim entities.CatalogClaim, product entities.CatalogProduct) error // upsert + delete work; ErrStaleLease
    MarkRemoved(ctx context.Context, claim entities.CatalogClaim, productID int64, url string) error
    Fail(ctx context.Context, claim entities.CatalogClaim, failure entities.CatalogFailure) error
    Counters(ctx context.Context) (entities.CatalogCounters, error)
    ProductsAfter(ctx context.Context, afterID int64, limit int) ([]entities.CatalogProduct, error) // для фида, price > 0
    CategoryID(ctx context.Context, category1, category2 string) (int64, error) // выдаёт и запоминает id
    LastFeedRun(ctx context.Context) (*entities.CatalogFeedRun, error)
    RecordFeedRun(ctx context.Context, run entities.CatalogFeedRun) error
}
```

`entities.CatalogSeedURL{URL string; Priority int}`. Парсер: `service/catalog/parser`: `func Parse(html []byte, pageURL string) (entities.CatalogProduct, error)`; ошибка `ErrNotProduct`
для страниц без карточки (редирект/заглушка), `ErrNotFound` не нужен (404 — на уровне HTTP).

## Задачи

| № | Задача | Модель | Зависит |
|---|--------|--------|---------|
| 0 | Локальный Cockroach: скачать бинарь, одноузловой запуск с `--cache=.25 --max-sql-memory=.25`, скрипт `Makefile`-цель `crdb/local`, DSN для `TEST_CRDB_DSN`, применить существующие миграции | Haiku | — |
| 1 | `entities/catalog.go`, миграция `000005_catalog_*.{up,down}.sql`, `storage/catalog.go`, `storage/cockroach/catalog*.go`, интеграционные тесты (очередь: захват по приоритету, lease, stale, ретраи, seed-идемпотентность, upsert, категории, фид-запись) | Sonnet | 0 |
| 2 | `service/catalog/parser` + `testdata/*.html.gz` (≥ 6 реальных карточек, скачать curl: с ценой и `hasVat=true`, с ценой и `hasVat=false`, «по запросу», оборудование, без категории, `minQuantity>1`) + табличные тесты | Sonnet | — |
| 3 | `manager/catalog` (Crawl: захват → fetch → parse → S3 → БД; политика отказов из `manager/procurement/card.go`; окно отказов и пауза), `service/catalog` (seeder sitemap, воркеры, лимитер через `source.NewPublicClient`), S3-адаптер (переиспользовать `Store`), юнит-тесты на фейках | Sonnet | 1, 2 |
| 4 | Feed builder: `manager/catalog/feed.go` (YML, самопроверка, отчёт), S3-метод записи по фиксированному ключу, `Scheduler`, тесты на фейках; правила Dealmate из `catalog-requirements.md` | Sonnet | 1 |
| 5 | `cmd/ai-forge/app/catalog` (`catalog` и `catalog status`), `AddCommand` в `app.go`, `.helm/values.ai-forge.catalog.yaml`, `.gitlab-ci.yml` (`deploy_catalog`, ручная `catalog_status`), метрики, README в `.helm` | Sonnet | 3, 4 |
| 6 | Сквозная проверка локально: seed 50 URL → краулинг на реальном сайте (rps 1) в локальный Cockroach и локальную файловую S3-фикстуру; сверка с эталоном; линт/тесты по всему репо | Sonnet | 5 |
| 7 | Ревью изменения (критик и архитектор, Opus, раздельно), правки, запись в worklog | Opus | 6 |
| 8 | Согласование с владельцем и Сашей → `git fetch`, проверка номера миграции, merge в `main` (merge-коммит), пуш, наблюдение за пайплайном (GitLab API), смоук `--seed-limit 50`, полный запуск | я | 7 |

Параллельно: 0 ∥ 2, затем 1, затем 3 ∥ 4. Каждый исполнитель получает этот файл, спеку и свою строку; результат — короткий отчёт (что сделано, что не удалось, SHA коммитов).

## Критерии готовности

- `go build ./... && go vet ./... && golangci-lint run && go test ./...` проходят, интеграционные тесты проходят против локального Cockroach.
- Миграция применяется и откатывается на локальном Cockroach; повторное применение `up` не падает (`IF NOT EXISTS`).
- Смоук на реальном сайте: 50 карточек → ≥ 48 разобрано, цены/артикулы совпадают с сайтом у 10 проверенных вручную.
- Фид из тестовых данных проходит самопроверку (уникальность `offer id`/`category id`, `parentId`, числовые поля, UTF-8).
- Журнал: все шаги в `docs/worklog/2026-11-26.md`, брифы исполнителей — `docs/agent-runs/`.
