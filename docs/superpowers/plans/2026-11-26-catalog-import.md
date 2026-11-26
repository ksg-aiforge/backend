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
type CatalogCounters struct { Queued, Leased, GaveUp map[int]int64 /* по приоритету */; Errors map[string]int64 /* last_error по классам */; Products, Priced, Removed int64; LastFetchedAt *time.Time }
type CatalogSeedURL struct { URL string; Priority int }
```

`storage/catalog.go` (без `Transactional`: атомарность внутри адаптера):

```go
type Catalog interface {
    SeedFile(ctx context.Context, file string, urls []entities.CatalogSeedURL, force bool) (inserted int, already bool, err error) // идемпотентно по file, force = --reseed; пачки ≤ 2000 внутри; URL, уже есть в catalog_products, пропускаются
    Claim(ctx context.Context, limit int, lease time.Duration) ([]entities.CatalogClaim, error)
    Complete(ctx context.Context, claim entities.CatalogClaim, product entities.CatalogProduct) error // upsert товара + удаление работы; RemovedAt берётся из product (404/410: product_id из URL, остальные поля пусты), иначе обнуляется; ErrStaleLease — менеджер молча пропускает
    Fail(ctx context.Context, claim entities.CatalogClaim, failure entities.CatalogFailure) error
    Counters(ctx context.Context) (entities.CatalogCounters, error)
    ProductsAfter(ctx context.Context, afterID int64, limit int, includeUnpriced bool) ([]entities.CatalogProduct, error) // removed_at IS NULL; по умолчанию price > 0
    EnsureCategories(ctx context.Context) (map[[2]string]int64, error) // выдаёт стабильные id всем парам (category1, category2) из catalog_products
}
```

`ErrStaleLease` — общий сентинель `storage.ErrStaleLease` (уже есть для procurement; текст нейтральный, не переименовываем). `ObjectStorage.Store` возвращает существующий
`entities.ProcurementObject` — используем как есть (переименование вне объёма).

Парсер: `service/catalog/parser`: `func Parse(html []byte, pageURL string) (entities.CatalogProduct, error)`; ошибка `ErrNotProduct`
для страниц без карточки (редирект/заглушка), `ErrNotFound` не нужен (404 — на уровне HTTP).

## Задачи

| № | Задача | Модель | Зависит |
|---|--------|--------|---------|
| 0 | **Сделано оркестратором 26.11:** локальный Cockroach v25.2.4 (`~/dev/ksg/.crdb`), запуск `--cache=.15 --max-sql-memory=.15` (≈ 400 МБ), БД `aiforge_test` на `127.0.0.1:26258`, `TEST_CRDB_DSN=postgresql://root@127.0.0.1:26258/aiforge_test?sslmode=disable`; прежняя строка:  скрипт `Makefile`-цель `crdb/local`, DSN для `TEST_CRDB_DSN`, применить существующие миграции | Haiku | — |
| 1 | `entities/catalog.go`, **каркас общих файлов** (а также `pkg/health` для подкоманды: health на 8081, иначе Helm `--atomic` откатит релиз): `manager/catalog/manager.go` (`Manager`, `New`, узкий `ObjectStorage`), `storage/s3/catalog.go` (метод `Put(ctx, key, body, contentType)` — запись по фиксированному ключу с перезаписью), миграция `000005_catalog_*.{up,down}.sql`, `storage/catalog.go`, `storage/cockroach/catalog*.go`, интеграционные тесты (очередь: захват по приоритету, lease, stale, ретраи, seed-идемпотентность, upsert с `RemovedAt`, категории) | Sonnet | 0 |
| 2 | `service/catalog/parser` + `testdata/*.html.gz` (≥ 6 реальных карточек, скачать curl: с ценой и `hasVat=true`, с ценой и `hasVat=false`, «по запросу», оборудование, без категории, `minQuantity>1`) + табличные тесты | Sonnet | — |
| 3 | `manager/catalog` (Crawl: захват → fetch → parse → S3 → БД; политика отказов из `manager/procurement/card.go`; окно отказов и пауза), `service/catalog` (seeder sitemap, воркеры, лимитер через `source.NewPublicClient`), S3-адаптер (переиспользовать `Store`), юнит-тесты на фейках | Sonnet | 1, 2 |
| 4 | Feed builder: `manager/catalog/feed.go` (YML, самопроверка, отчёт; разовая подкоманда `catalog feed`; без `Scheduler`, без таблицы запусков, без собственной защиты «сжатия вдвое» — её делает импорт Dealmate), тесты на фейках; правила Dealmate из `catalog-requirements.md` | Sonnet | 1 |
| 5 | `cmd/ai-forge/app/catalog` (`catalog`, `catalog status`, `catalog feed`; health 8081 и метрики 9090), `AddCommand` в `app.go`, `.helm/values.ai-forge.catalog.yaml` (**без `hookJob`** — миграции только у агента), `.gitlab-ci.yml`: `deploy_catalog` (`when: manual`, копия `deploy_selectel` без `needs` на новые пуши, `resource_group: ai-forge-catalog`), ручные `catalog_status` и `catalog_feed` через `kubectl exec`, README в `.helm` | Sonnet | 3 (фид — вторым деплоем, зависит от 4) |
| 6 | Сквозная проверка локально: seed 50 URL → краулинг на реальном сайте (rps 1) в локальный Cockroach и локальную файловую S3-фикстуру; сверка с эталоном; линт/тесты по всему репо | Sonnet | 5 |
| 7 | Ревью изменения (критик и архитектор, Opus, раздельно), правки, запись в worklog | Opus | 6 |
| 8 | Согласование с владельцем и Сашей → `git fetch`, проверка номера миграции, merge в `main` (merge-коммит), пуш, наблюдение за пайплайном (GitLab API), смоук `--seed-limit 50`, полный запуск | я | 7 |

Решения по ревью плана: (а) `Accept-Encoding` вручную **не выставляем** — Go распаковывает gzip сам; сырьё в S3 пишем как `gzip(html)` сами; (б) `source.NewPublicClient` ограничивает `MaxIdleConnsPerHost: 4` — добавляем аддитивный `NewPublicClientWithConns(timeout, spacing, conns)` рядом, чужой код не меняем; (в) фид собирается во временный файл (`os.CreateTemp`) и загружается с известным размером — память не растёт; (г) эталон для парсера: `testdata/expected.json`, составленный по реальным страницам (цена/артикул/категория читаются глазами из HTML и JSON карточки); (д) смоук задачи 6 — Go-тест/команда с реальным сайтом (rps 1), локальным Cockroach и in-memory `ObjectStorage`; (е) цель по времени: прод-обход запущен сегодня до 24:00 МСК, ревью Opus (7) идёт параллельно со смоуком (8), а не перед ним.

Параллельно: 0 ∥ 2, затем 1 (общий каркас), затем 3 ∥ 4: каждая в своих файлах (`manager/catalog/crawl*.go` и `feed*.go`), `git add` только своих путей, проверки только своих пакетов (`./...` — после слияния полос); worklog пишет только оркестратор. Каждый исполнитель получает этот файл, спеку и свою строку; результат — короткий отчёт (что сделано, что не удалось, SHA коммитов).

## Критерии готовности

- `go build ./... && go vet ./... && golangci-lint run && go test ./...` проходят, интеграционные тесты проходят против локального Cockroach.
- Миграция применяется и откатывается на локальном Cockroach; повторное применение `up` не падает (`IF NOT EXISTS`).
- Смоук на реальном сайте: 50 карточек → ≥ 48 разобрано, цены/артикулы совпадают с сайтом у 10 проверенных вручную.
- Фид из тестовых данных проходит самопроверку (уникальность `offer id`/`category id`, `parentId`, числовые поля, UTF-8).
- Журнал: все шаги в `docs/worklog/2026-11-26.md`, брифы исполнителей — `docs/agent-runs/`.
