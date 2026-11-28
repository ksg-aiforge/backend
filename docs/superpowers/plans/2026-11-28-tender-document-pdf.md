# PDF вложений в карточке заявки — план реализации

> Для исполнения по шагам использовать `superpowers:executing-plans`. Отмечать пройденные шаги в этом плане. Стадии связаны общими контрактами и порядком выпуска, поэтому у реализации один владелец. Проверки плана выполняются отдельно.

**Цель.** Открывать в карточке PDF текущей версии каждого вложения и скачивать его оригинал.

**Архитектура.** Агент ставит отдельную задачу после сохранения оригинала. Converter рендерит документ из закрытого S3 по `file_name` и подписанному GET. API читает актуальные метаданные и выдаёт файлы потоково, вкладка «Документы» использует эти ссылки.

**Стек.** Go 1.25.7 в AI Forge, CockroachDB, MinIO Go, grpc-gateway, Buf 1.68.1, Next.js, React Query, pdf.js, Helm и штатный GitLab CI.

**Спецификация.** [Согласованный дизайн](../specs/2026-11-28-tender-document-pdf-design.md) и [R‑22 в ТЗ AI Forge](/mnt/aid/customers/ksg/ai_forge/knowledge/docs/2026-11-27-backend-tz-for-frontend.md:166).

## Общие условия

- Вариант А — отдельный PDF для каждого вложения, доступный из карточки заявки. OCR и квалификация используют прежние версии оригиналов и прежний контракт `/api/v1/convert`.
- Внешние вызовы и запись в S3 выполняются вне повторяемого `RunInTx`. Публикация PDF и завершение задачи происходят в одной транзакции. Все HTTP-файлы выдаются из закрытого бакета.
- Совместимые изменения контракта и схемы добавляются до потребителей. Базовые локальные ссылки на момент составления плана — Converter `2357b6a`, backend `07b3e83`, API `9768096`, frontend `6464ced`. Перед реализацией проверить свежие `origin/main`, номера полей и миграций и сохранить существующие рабочие изменения. Выпуск и производственные операции требуют отдельного разрешения на целевые действия.
- Перед крупным прогоном выполнить `df -h /`. При свободных менее 5 GiB остановить прогон. Использовать настроенные кеши и рабочие каталоги репозиториев. Интеграционные проверки выполнять с изолированными CockroachDB и S3.

## Что проверить особенно внимательно

| Вход или сбой | Ожидаемое поведение | Проверка |
| --- | --- | --- |
| URL без суффикса и S3 отклоняет HEAD | Именованный запрос рендерится одним GET, временная подпись не попадает в диагностику | `TestPDFHandler_NamedInputUsesOneGet` |
| Оригинал меняется во время конвертации, в том числе A → B → A | Просроченный токен не завершает новую работу. Готовый PDF A можно переиспользовать | `TestAttachmentPDFVersionFence` |
| Повтор заполнения очереди встречает старый отказ или ещё не скачанное вложение | Работа для того же отказа сохраняется, исходник без версии не ставится | `TestAttachmentPDFBackfill` |
| Замена файла между двумя запросами диапазонов, чужой лот | Старый адрес и файл соседнего лота отвечают `404`, актуальный диапазон получает `206` | `TestTenderFilePreviewRangeAndScope` |
| Ожидающий файл выбран среди готовых, либо сервер старого выпуска | Стабильный выбор по ID. Реальный ответ не открывает моковый PDF | `DocumentsPanel` и контрактные тесты фронта |

## Карта изменений

Пути в задачах указаны от корня названного репозитория.

| Репозиторий | Опорные пути и символы | Изменение |
| --- | --- | --- |
| Converter | `internal/server/{handler,pdf_handler}.go`, `ConvertRequest`, `PDFHandler.ServeHTTP`, `internal/downloader` | Общая проверка имени, GET-only вход PDF, безопасные HTTP-ошибки и журнал |
| Backend, записи | `storage/cockroach/{procurement_versions,procurement_work}.go`, `SaveProcurementAttachment`, `finishWork`, `FailProcurementWork` | Поле артефакта в версии, задачи PDF с проверкой токена и хеша, дозагрузка очереди |
| Backend, выполнение | `manager/procurement/{manager,attachment,metrics}.go`, `service/procurement/qualification/documents.go`, `cmd/ai-forge/app/agent` | PDF-клиент и воркер, определение имени, повтор, настройки и метрики |
| API и backend, чтение | `api/procurement/v1/tender.proto` в рабочей области, `storage/cockroach/procurement_read.go`, `manager/procurement/read.go`, `server/{http,tender}.go` | Совместимые поля `TenderFile`, проверка принадлежности карточке, файловые HTTP-маршруты |
| Frontend | `src/{model/tender,features/card/documents,features/card/DocumentsPanel,hooks/useTender}.ts[x]`, `src/ui/document-viewer/document-viewer.tsx`, `src/api/mock/adapter.ts`, `next.config.js` | Выбор по ID, состояния предпросмотра, обновление, маршрутизация с домена фронта |

## Задача 1. Вход PDF-метода Converter по подписанному GET

**Файлы.** Converter `internal/server/{handler,pdf_handler,pdf_handler_test}.go`. Новый `internal/server/file_name.go` для общей проверки имени запроса. Документировать в существующей карте `internal/server/AGENTS.md` по правилам репозитория.

**Контракт.** `POST /api/v1/convert-to-pdf` принимает `ConvertRequest{FileURL,FileName}` и отдаёт бинарный PDF. Общая проверка `conversionFileExtension(fileName string) (string, error)` даёт пустую строку для отсутствующего или пустого имени и lowercase-расширение для корректного имени. Наследуем код `400 invalid_file_name` и проверку абсолютного URL для именованной ветки. `Inspect` оставляем в ветке без имени. PDF использует действующий роутер, ограничения, загрузчик и коды ошибок PDF.

- [ ] Написать `TestPDFHandler_NamedInputUsesOneGet` в `pdf_handler_test.go`: тестовый HTTP-источник отдаёт `403` на HEAD, принимает GET к ключу без расширения с фиктивным query и отдаёт XLSX или DOCX. Использовать валидную офисную фикстуру и тестовый Gotenberg. Проверки `headCalls == 0`, `getCalls == 1`, `status == 200`, `Content-Type == application/pdf`, тело с `%PDF-`, подписи нет в логах. В подслучае ошибки GET проверить безопасное тело ошибки и отсутствие подписи в логе. В `TestPDFHandler_NamedInputErrors` проверить имя с разделителем, отсутствующее расширение, malformed URL, превышение лимита и ожидаемые `400`/`413`. Проверить существующую ветку legacy по `TestPDFHandler_Passthrough` и suite `/convert`.
- [ ] Запустить из Converter `go test ./internal/server -run 'TestPDFHandler_(NamedInput|Passthrough)|TestConvertFileName' -count=1`. До правки именованный запрос к S3-подобному источнику падает по HEAD.
- [ ] Вынести из `ConvertHandler` общую проверку имени и применить её в PDF-обработчике. Стартовый лимит размера по `HEAD` применяется только в legacy, лимит загрузчика обязателен для обеих веток. Для именованного запроса использовать существующий `Downloader.Download` после взятия PDF-семафора. Убрать `file_url` из PDF-логов, использовать безопасное описание ошибки скачивания и санитизацию диагностической причины. Сохранить ошибки неподдержанного формата и результат PDF-проверки.
- [ ] Повторить сфокусированный прогон и получить `PASS`. На точном коммите пройти штатные `test` и `lint` CI. Эквивалент на тестовом образе Converter из его корня:

```bash
set -o pipefail
mkdir -p target/reports
go test -race -count=1 -json ./... | tee target/reports/pdf-test.json
go run -buildvcs=false ./ci/skipguard -guards ci/skipguard/guards.txt < target/reports/pdf-test.json
golangci-lint run ./...
```

- [ ] Сохранить локальный коммит `Accept named GET-only input for PDF rendering`.

## Задача 2. Подготовка и хранение PDF в агенте AI Forge

**Файлы.** Backend `entities/procurement_work.go`, `storage/procurement.go`, `storage/cockroach/{procurement_versions,procurement_work}.go`, новые `storage/cockroach/procurement_attachment_pdf{,_integration_test}.go`, новая пара миграций `000017_procurement_attachment_pdf.{up,down}.sql` после миграции ленты `000016_tender_feed`, `pkg/s3/client.go`, `storage/s3/procurement.go`, `manager/procurement/{manager,metrics}.go`, новые `manager/procurement/attachment_pdf{,_test}.go` и `service/procurement/attachmentpdf/service{,_test}.go`, новый `service/procurement/attachmentname/name.go`, `service/procurement/qualification/documents.go`, `cmd/ai-forge/app/agent/{agent,config,procurement}.go`, `.helm/agent.config.example.yaml`.

**Интерфейсы.** `entities.ProcurementStageAttachmentPDF = "attachment_pdf"`. `ProcurementClaim.AttachmentPDF *ProcurementAttachmentPDFInput`, где вход содержит `Original ProcurementObject` и `Preview *ProcurementObject`. Существующий `ClaimProcurementWork` возвращает вход с версией из одной транзакции. Для PDF `sources = nil` означает все источники сохранённых активных вложений. У стадий карточки и загрузки остаётся текущий смысл списка источников. `SaveProcurementAttachmentPDF(ctx context.Context, claim entities.ProcurementClaim, object entities.ProcurementObject) error`, `EnqueueMissingProcurementAttachmentPDFs(ctx context.Context, limit int) (int, error)`. Для чтения из S3 низкоуровневый `(*s3.Client).Open(ctx context.Context, key string) (io.ReadSeekCloser, error)` проверяет доступность через `Stat` и закрывает объект при ошибке. Адаптер `storage/s3.NewProcurementReader(client)` предоставляет `OpenProcurementObject(ctx context.Context, key string) (io.ReadSeekCloser, error)` и нормализует отсутствие объекта через `storage.ErrProcurementObjectNotFound`. `(*attachmentpdf.Service).Render(ctx context.Context, file entities.ProcurementFile, original entities.ProcurementObject) (entities.ProcurementObject, error)`. Менеджер получает `AttachmentPDFRenderer` с методом `Render` через `SetAttachmentPDFRenderer` при сборке агента, по схеме `SetMetrics`. Эти метаданные и `Open` нужны задаче 3.

- [ ] Написать `TestAttachmentPDFVersionFence`, `TestAttachmentPDFBackfill` и `TestAttachmentPDFRetryPreservesOriginal` на `procurementTestStore`. Проверить сохранение и постановку работы атомарно, неизменность токена и расписания при том же хеше и `304`, сброс при новом хеше, инвалидирование токена при очистке `content_hash`, сохранение того же расписания после его восстановления с тем же хешем, удаление работы при деактивации, истечение и замену lease, цикл A → B → A, сохранение окончательного отказа при повторном заполнении. Файлы без текущего оригинала и с готовым PDF не попадают в backfill. Тест на статус `awaiting_open` проверяет успешный захват и публикацию PDF, запись временного и окончательного отказов PDF и отсутствие захвата задачи скачивания.
- [ ] В `service/procurement/attachmentpdf/service_test.go` зафиксировать S3-ключ, срок подписи 5 минут, `file_name`, тело запроса, переиспользование исходного `%PDF-`, лимит PDF 64 МиБ, отказ на HTML вместо `application/pdf`, имена PPTX/ODS/EML и недопустимое имя, затем прогнать случаи таблицы отказов ниже. В тесте менеджера прервать запись БД после S3, повторить задачу, получить единственный опубликованный PDF и доступный оригинал.
- [ ] Запустить `go test ./service/procurement/attachmentpdf ./manager/procurement ./storage/cockroach -run 'TestAttachmentPDF' -count=1` с `TEST_CRDB_DSN` изолированной БД. Зафиксировать ожидаемый красный результат до реализации. Отдельно убедиться, что SQL-тесты не ушли в `Skip`.
- [ ] Применить проверяемую пару DDL-миграций с nullable `pdf_object JSONB` в `procurement_file_version` и nullable `pdf_source_hash STRING` в `procurement_work`. Ключ задачи остаётся `(source, external_id, stage, file_key)`.
- [ ] Добавить постановку в `SaveProcurementAttachment` для текущего хеша без PDF. Совпадение `pdf_source_hash` сохраняет попытки и повторы. При очистке `content_hash` из `saveFile` снимаем токен, сохраняя хеш исходника и расписание. При деактивации удаляем работу, при смене хеша сбрасываем её под новую версию. Возврат к готовому PDF закрывает работу другой версии.
- [ ] В `leaseProcurementWork`, `finishWork` и `FailProcurementWork` определить отдельный предикат для `attachment_pdf`. Он проверяет активность и совпадение хеша работы с текущим хешем файла и допускает `awaiting_open`. Остальные стадии используют имеющиеся условия. Lease PDF — 5 минут. Запись результата и отказа дополнительно сверяет `claim.AttachmentPDF.Original.SHA256`, токен и срок lease. Метаданные PDF исключены из отпечатка квалификации.
- [ ] Запустить SQL-тесты `TestAttachmentPDFVersionFence|TestAttachmentPDFRetryPreservesOriginal` с `TEST_CRDB_DSN`. Должны пройти все случаи захвата, переходов и конфликта версии.
- [ ] Реализовать `Render` с ограничением размера и 4-минутным бюджетом всей попытки, включая загрузку в S3. Выпускать подписанный `GET` непосредственно перед POST на 5 минут, чтобы срок покрывал ожидание слота Converter. Проверять начало сохранённого оригинала чтением ограниченного S3-диапазона, возвращать его же метаданные для PDF. Для остальных форматов вынести безопасный подбор имени в `service/procurement/attachmentname/name.go`. Общее правило получает проверку расширения от вызывающего кода. OCR передаёт существующий предикат и сохраняет прежний порядок `DownloadName`, метаданных площадки и MIME. Клиент PDF проверяет синтаксис расширения и передаёт выбор формата PDF-роутеру Converter. Для отсутствующего расширения сохраняем восстановление имени по метаданным оригинала и MIME. Проверить имя исторического файла Росэлторга без расширения. Перед записью проверить `application/pdf`, `%PDF-` и границу 64 МиБ. Использовать `Store` с `application/pdf` и ключом по SHA‑256. Специфичные ошибки PDF не инициируют повтор обхода площадки. Использовать таблицу отказов ниже. Клиент разбирает только `ErrorResponse.error` из ограниченного 4 КиБ тела. Диагностика содержит фиксированный внутренний код и HTTP-статус. `message`, signed URL и сырые ошибки транспорта не передаются в диагностику.
- [ ] Подключить воркер через текущий `worker.New` и ту же настройку `qualification.converterUrl`, без зависимости от запущенных OCR-воркеров. `procurement.attachmentPDFWorkers` по умолчанию `0`, стартовое рабочее значение `1`. Включение требует корректного URL и подключает тот же защищённый HTTP-транспорт, что квалификация. При `0` воркер и планировщик не запускаются, сохранение работы вместе с оригиналом действует. При включении `worker.NewScheduler` раз в минуту восстанавливает до 100 задач по активным сохранённым оригиналам без PDF. `ON CONFLICT` обновляет только задачу с устаревшим `pdf_source_hash`, например после временного отката writer. Существующие задачи и окончательные отказы того же хеша сохраняются. DDL не запускает заполнение. Считать pending по действующей метрике этапов, включая ранее сохранённые файлы отключённых источников, готовые и завершённые с отказом различать в метриках PDF с ограниченным набором кодов. Логировать этап и код, без URL и тела ответа.
- [ ] На мигрированной изолированной CockroachDB повторить тесты с `TEST_CRDB_DSN` и `-v`, проверить отсутствие пропусков. Выполнить `go test ./cmd/ai-forge/app/agent ./pkg/s3 ./storage/s3 ./service/procurement/qualification`, `make build`, `make test/go`, `make lint/go`.
- [ ] Сохранить локальный коммит `Generate versioned tender attachment PDF previews`.

**Классификация отказов PDF.** Для повтора брать больший срок из текущего экспоненциального backoff и `Retry-After`, если заголовок корректен. При остановке агента задача остаётся доступной после истечения lease.

| Исход | Состояние работы |
| --- | --- |
| Сбой сети, дедлайн попытки, недоступность S3, HTTP `408`, `429` или `5xx` | Повтор с тем же хешем |
| HTTP `400 invalid_file_name`, локально невосстановимое имя, HTTP `413`, локальный лимит PDF 64 МиБ | Окончательный отказ текущей версии |
| HTTP `422` с `empty_file`, `unsupported_request`, `unprocessable_document` или `unknown_format` | Окончательный отказ текущей версии |
| Остальные `4xx`, неизвестный код `422`, невалидный JSON ошибки, статус `200` с неправильным MIME или без `%PDF-` | Повтор с диагностикой нарушения контракта или настройки, артефакт не публикуется |

## Задача 3. Контракт файлов и выдача оригиналов и PDF

**Файлы.** API `procurement/v1/tender.proto`. Backend `Makefile`, `gen/procurement/v1`, `entities/procurement_read.go`, `storage/cockroach/procurement_read.go`, `manager/procurement/read.go`, новый `manager/procurement/read_file.go`, `server/{http,tender}.go`, новый `server/tender_file{,_test}.go`, `cmd/ai-forge/app/api/command.go`. Конфигурация — `.helm/values.ai-forge.api.yaml`, `scripts/deploy/api-config/{templates/_helpers.tpl,values.schema.json,testdata/agent.yaml}` и существующие `scripts/deploy/api_*_test.sh`.

**Контракт.** `TenderFile` сохраняет `name = 1`, `url = 2`, получает `string id = 3`, `optional string preview_url = 4`, `optional string original_url = 5`, `optional string preview_state = 6`. `previewState` принимает `pending`, `ready`, `unavailable`. `id` — текущий `procurement_file.file_key`. `previewUrl` — `/api/v1/tenders/{id}/files/{fileId}/preview.pdf?v={originalSHA256}`. `originalUrl` — `/api/v1/tenders/{id}/files/{fileId}/original`. Ссылки отсутствуют, если соответствующий объект недоступен. Для детализации и файлового маршрута использовать `ReadTenderFiles(ctx context.Context, key entities.ProcurementKey, lot, fileKey string) ([]entities.TenderReadFile, error)` в `TenderReadStore`: пустой `fileKey` читает все видимые файлы, точный ключ ограничивает тот же предикат. `TenderReadFile` содержит `FileKey`, исходные `Name`, `URL`, `OriginalHash`, `Original` и `Preview` как `*ProcurementObject` и состояния загрузки и предпросмотра. `(*TenderReadManager).GetFile(ctx context.Context, now time.Time, tenderID, fileID string) (entities.TenderReadFile, bool, error)` применяет существующие `tenderID` и `tenderSummaryForLot` внутри `RunInReadTx`. Сервер проверяет `v` до открытия объекта.

- [ ] Добавить `TestTenderFilePreviewRangeAndScope`: моковый PDF больше указанного диапазона, GET с `Range: bytes=0-4` возвращает `206`, `%PDF-`, `Content-Range`, MIME. GET целиком отдаёт документ, диапазон после конца — `416`. Запрос с устаревшим `v` и попытка чтения файла чужого лота дают `404` до открытия S3. Проверить общий файл заявки из каждого видимого лота, безопасное скачивание оригинала с русским именем и `404` для отсутствующего оригинала. В тесте `GetTender` проверить по одному файлу каждого из трёх состояний, сохранение `url`, наличие нужных ссылок и отсутствие лишних. В SQL-тесте проверить общий файл и файл конкретного лота, фильтры активности, версии и согласованность чтения деталей и файла. Тест `TestTenderFilesWithoutObjectReader` проверяет JSON без `previewUrl`/`originalUrl` и оба файловых `503`. В тесте API-команды проверяются отсутствующая, неполная и рабочая S3-конфигурация.
- [ ] Проверить red на старом backend через `go test ./server ./manager/procurement ./storage/cockroach -run 'TestTenderFile|TestTenderFiles' -count=1` с тем же изолированным `TEST_CRDB_DSN`. Прежний HTTP-маршрут отдаёт `501`, а ответ карточки не содержит новой проекции.
- [ ] Внести совместимое расширение proto и проверить из корня API относительно отдельного снимка `origin/main`:

```bash
(
  set -e
  api_baseline=$(mktemp)
  trap 'rm -f -- "$api_baseline"' EXIT
  git archive origin/main > "$api_baseline"
  buf lint
  buf breaking --against "$api_baseline#format=tar"
)
```

- [ ] Закоммитить контракт отдельно (`Add tender attachment preview fields`). Собрать backend локально с `make proto PROTO_INPUT=<чекаут-api> API_PROTO_REF=<40-символьный-SHA>`. Перед выпуском закрепить SHA опубликованной ревизии API в `Makefile` и перегенерировать по нему, как для предыдущих обновлений контракта.
- [ ] Подключить проекцию файлов только к чтению детали. Переиспользовать существующую идентификацию файлов по `file_key`. `TenderReadManager.Get` добавляет `ReadTenderFiles` в существующий `RunInReadTx` после проверки видимости лота и до раннего выхода без результата подбора. `GetFile` использует тот же предикат лота и активного текущего файла, без чтения строк подбора или расчёта черновика. Для активной загрузки оригинала, активной конвертации или сохранённого оригинала в ожидании постановки backfill вернуть `pending`. Отсутствие оригинала и работы скачивания, окончательный отказ скачивания или конвертации дают `unavailable`. Состояние задачи PDF учитывается только для совпадающего `pdf_source_hash`. Готовность берётся из `pdf_object` текущей версии. Не менять чтение списка и расчёт квалификации.
- [ ] Зарегистрировать два GET через `gateway.HandlePath`, как бинарный экспорт. Убрать их из `knownStub`. Проверять доступ к текущему файлу внутри карточки и точное совпадение `v` перед S3 для `preview.pdf`.
- [ ] Реализовать потоковую выдачу через `http.ServeContent` по адаптеру из задачи 2. `TenderObjectReader` в `server` содержит `OpenProcurementObject(context.Context, string) (io.ReadSeekCloser, error)`. Закрывать поток и ставить `Cache-Control: no-store`. Для PDF использовать `application/pdf`, для оригинала — `Content-Disposition: attachment` с безопасным именем и `X-Content-Type-Options: nosniff`. Отсутствие объекта возвращает `404`, ошибка доступа к хранилищу — безопасный `503`.
- [ ] Добавить `TenderObjectReader` в `NewTenderServer`. В `cmd/ai-forge/app/api` при заданной конфигурации собрать `pkg/s3.Client` и адаптер `storage/s3`. Отсутствующая конфигурация передаёт nil reader, выключает файловые URL в `GetTender`, опускает `previewState` и возвращает `503` по обоим файловым маршрутам. Неполная конфигурация завершает запуск ошибкой. С HTTP-тестами проверить JSON, оба `503`, лоты и Range.
- [ ] Монтировать в API тот же версионный `agent.yaml`, который использует сборщик. API берёт из него секцию `s3`, проекция `api.yaml` содержит параметры HTTP и чтения. В `api_values_test.sh` проверить том и mount, в `api_release_test.sh` — идентификатор общего ConfigMap и проверку чтения контрольного объекта. Если S3 не сконфигурирован, JSON API стартует, файловые маршруты возвращают `503`, карточка не обещает доступные файловые ссылки. Проверить на тестовых значениях отсутствие S3-ключей в проекции.
- [ ] Повторить тесты с `-v` и выполнить `make lint/proto`, `make build`, `make test/go`, `make lint/go`, `bash scripts/deploy/api_config_test.sh`, `bash scripts/deploy/api_release_test.sh`. Из локального пакета чарта 0.1.7 проверить `LIMITS_CHART_PACKAGE=<архив-чарта> bash scripts/deploy/api_values_test.sh` по контракту `.helm/README.md`.
- [ ] Сохранить локальный backend-коммит `Serve tender attachment previews and originals`.

## Задача 4. Реальные ссылки и состояния в карточке

**Файлы.** Frontend `src/model/{tender,contractMeta}.ts`, `src/api/mock/adapter.ts`, `src/features/card/{documents.ts,DocumentsPanel.tsx,strings.ts,card.test.tsx}`, `src/ui/document-viewer/document-viewer.tsx`, `src/hooks/useTender.ts` при необходимости вынести настройку запроса, `next.config.js`, `src/api/hybrid/production-config.test.ts`, генерируемые файлы `docs/contract/` и блок модели в `docs/data-contract.md`.

**Интерфейсы.** `FileRefSchema` совместимо расширяется optional `id`, `previewUrl`, `originalUrl`, `previewState` из задачи 3. `documentFiles(tender: Pick<TenderDetail, 'files'>)` возвращает элементы `{ id, label, previewUrl?, originalUrl?, state }`. Текущий `DocumentViewer` принимает отдельные `renderUrl`, `sourceFileUrl` и `emptyContent`. Селект принимает стабильный `value` независимо от ссылок, со старым `url` в качестве значения по умолчанию для существующих потребителей.

- [ ] Расширить `card.test.tsx` и тест API модели. Проверить выбор pending среди файлов без `previewUrl`, сохранение ID после обновления, переход к PDF после готовности и отдельную ссылку оригинала. В legacy-ответе с DOCX показать `emptyContent` и ссылку площадки на скачивание. Просмотрщик не обращается к DOCX. Моковый `getTender` отдаёт статический PDF `/mock-docs/<id>-<n>.pdf`. Живой `getTender` с таким же ID и без `previewUrl` никогда не получает этот путь. С таймерами проверить обновление каждые 5 секунд только при открытой вкладке и выбранном `pending`, остановку при смене файла, получении `ready`/`unavailable` или уходе со вкладки. В тесте конфигурации проверить, что два файловых пути переписываются к настроенному API, а остальные маршруты остаются обычными.
- [ ] Запустить `pnpm test --runTestsByPath src/features/card/card.test.tsx src/api/hybrid/production-config.test.ts`. Зафиксировать ошибки тестов про реальные URL и обновление.
- [ ] Перенести синтез `/mock-docs` в мок-адаптер. Расширить `FileRefSchema` и `contractMeta`, затем обновить генерируемую схему, примеры и таблицу полей через `pnpm contract`. Использовать `file.id` вместо URL в селекте, для legacy-ответа выбрать локальный детерминированный ID по позиции. `renderUrl` получает только `previewUrl`, а при его отсутствии используется `emptyContent`. `sourceFileUrl` получает `originalUrl` или корректный `http(s)` URL площадки. Периодически обновлять существующий query `['tender', id, 'live']` через React Query при монтировании `DocumentsPanel` и выбранном `pending`. Моковые карточки и старые ответы без состояния не запускают опрос.
- [ ] В `next.config.js` добавить два узких внешних `rewrites` для `/api/v1/tenders/:id/files/:fileId/preview.pdf` и `/api/v1/tenders/:id/files/:fileId/original` по существующему `NEXT_PUBLIC_API_URL`. Учитывать URL с `/api/v1` и без него. Для пустого или относительного значения rewrites не нужны. В целевой конфигурации сборки проверить существующий `FRONTEND_API_URL` к `https://api.softline.ksg.rocks`. Browser URL в PDF.js остаётся относительным к домену фронта, query `v` и `Range` проходят в API.
- [ ] Повторить сфокусированные тесты, затем `pnpm test`, `pnpm test:data-mode`, `pnpm tsc --noEmit`, `pnpm build`.
- [ ] Сохранить локальный коммит `Open real tender documents in the PDF viewer`.

## Задача 5. Сквозная приёмка и порядок выпуска

- [ ] На тестовом контуре проверить отдельным запросом именованный DOCX/XLSX к Converter через реальную временную ссылку закрытого S3. Использовать синтетическую офисную фикстуру и не сохранять подписанный URL. Ответ должен открываться как PDF. Проверить ожидаемые `200` и `206` через фронтовый адрес, а также исходное расширение, имя и SHA‑256 скачанного оригинала.
- [ ] Проверить одну новую и одну ранее сохранённую заявку, исходный PDF и конвертированный DOCX/XLSX, выбор файла другого лота, появление PDF в уже открытой вкладке и разумное сообщение при окончательном отказе. Для заявки № 131200842 со скриншота проверить наличие сохранённого оригинала и открыть его PDF, если площадка отдала файл. Временно недоступный Converter оставляет карточку и оригинал доступными. Сбор новых оригиналов продолжает работать. После замены исходника открыть готовую новую версию с новым `v`.
- [ ] Свести результаты по точным SHA четырёх репозиториев и проверить чистоту scoped diff. Обновить карту затронутых подсистем после фактической реализации. Утверждённый выпуск идёт в порядке Converter → опубликованный proto → backend с общим agent.yaml с `attachmentPDFWorkers: 0` → backend с одним PDF-воркером → фронт. В каждом backend-выпуске `deploy_selectel` применяет миграцию и обновляет агент, затем `deploy_api` выкладывает API той же ревизии. Использовать штатные GitLab CI и Flux, убедиться в готовности точных ревизий перед следующим выпуском. При откате выключить PDF-воркер и откатить фронт/API штатным выпуском, сохранив добавочную схему и артефакты.

### Уточнение о выпуске

Выбран вариант Б. API берёт секцию `s3` с ключами из общего `agent.yaml`, который также использует сборщик. GitLab выпускает обе конфигурации из одного `HELM_VALUES_FILE`. Для S3 используется тот же неизменяемый ConfigMap `ai-forge-agent-config-*` в обоих Deployment.
