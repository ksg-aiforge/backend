# Выпуск агента AI Forge

Пайплайн основной ветки собирает образ, публикует версию ConfigMap и выпускает
`ai-forge-agent` в существующий namespace `ai-forge`. Job `ai-forge-agent-init`
выполняет миграции перед установкой и обновлением агента. Стадия deploy под
блокировкой релиза сверяет коммит с текущей основной веткой перед Helm.

1. Заполнить в копии `agent.config.example.yaml` параметры S3 `endpoint`,
   `bucket`, `accessKeyId` и `secretAccessKey`. Загрузить YAML
   как файловую переменную GitLab CI/CD `HELM_VALUES_FILE`. Для индексации заполнить в том же YAML `meilisearch.embedderKey` отдельным ключом OpenRouter. Стадия `config`
   передаёт весь YAML, включая ключи S3 и заполненный ключ OpenRouter, в ConfigMap. Переменная
   `VALUES_FILE` в пайплайне указывает на Helm values из репозитория.
2. Задания используют подключение Kubernetes раннера `selectel`,
   а реестр настраивается переменными `SCR_URL`, `SCR_USER` и `SCR_PASS`.
   Образ публикуется в `$SCR_URL/limits-registry/ai-forge-backend` и скачивается
   с помощью `craas-auth` в namespace `ai-forge`. Для CockroachDB используются
   готовые `ai-forge-cockroachdb-client` и `cockroachdb-node-secret`.
   Job и агент монтируют ConfigMap и проекции CockroachDB.
   `init` открывает соединение с CockroachDB.
3. Проверить, что Job завершился, агент отвечает на `/health/ready` и `/metrics`,
   а новые карточка и вложение появились в хранилищах.

Первый выпуск event-writer выполняет одноразовый drain. Новый pod template
несёт capability-аннотацию `ai-forge/status-writer: events-v1`, которую
поддерживает `limits-chart 0.1.7`. До Helm `agent_rollout.sh prepare` видит, что
у legacy template метки нет, меняет только `spec.replicas` Deployment
`ai-forge-agent` на ноль через разрешённый merge patch и
ждёт удаления pod его ReplicaSet. До drain он создаёт durable ConfigMap
`ai-forge-agent-status-writer-cutover` со статусом `pending`. После Helm
`verify` проверяет ожидаемый образ, готовый pod текущей ReplicaSet и удаление
прежних writer pod. Затем CI внутри этого pod синхронно выполняет
`ai-forge reconcile-tender-state --config /opt/ai-forge/agent.yaml` и удаляет
marker только после exit 0. Следующие выпуски используют обычный RollingUpdate.

Если job остановился после drain, Deployment может остаться с нулём реплик.
Повтор актуального pipeline безопасен: повторный patch `spec.replicas=0` и ожидание
пустого набора pod идемпотентны. После Helm job явно восстанавливает штатную
единственную реплику таким же Deployment patch только для первого или
прерванного cutover и затем запускает `verify`. Если Helm выполнил atomic
rollback либо job остановился до завершения
reconcile, marker остаётся: следующий deploy снова остановит legacy template
при необходимости и повторит идемпотентную команду. До повтора нельзя вручную
запускать старый writer.

Переход схемы `000015` использует отдельный durable marker
`ai-forge-agent-tender-state-000015` и не зависит от завершённого marker
event-writer. Отсутствие нового marker означает, что после Helm migration и
готовности нового writer нужно один раз выполнить ту же синхронную команду
`reconcile-tender-state`. Только после её exit 0 job создаёт marker со статусом
`complete`. Последующие выпуски вызывают ту же команду как проверку актуальных
qualification/matching settings; при совпадении подготовленного fingerprint она
завершается без обхода закупок, а при изменении настроек выполняет проход до
переключения API.
Сбой команды или job до создания marker оставляет переход незавершённым, поэтому
следующий deploy безопасно повторяет идемпотентный проход. Сам переход `000015`
не останавливает writer дополнительно. Если оба перехода выполняются на новом
стенде одновременно, CI запускает команду один раз и завершает оба marker.
Новый pod template помечен capability `ai-forge/list-unit-writer: 000015`.
Complete marker считается действительным только пока текущий Deployment несёт
эту capability. Откат к прежнему writer удаляет capability; следующий forward
deploy до rollout удаляет stale marker и после готовности нового writer снова
выполняет полную сверку. Прерванный forward оставляет marker отсутствующим, так
что дальнейший повтор не пропустит восстановление.

Одинаковый YAML использует тот же неизменяемый ConfigMap. Хранить ConfigMap,
на которые ссылается история выпуска. После ошибки миграции проверить, что
предыдущий Job завершился, и определить фактическую версию и состояние схемы.
Dirty-миграция требует согласованного восстановления перед повтором.
Helm откатывает образ и ссылку на конфигурацию. Применённая схема остаётся в базе,
поэтому миграции сохраняют совместимость с предыдущим агентом.

## Выпуск API чтения

Основная ветка тем же `build_selectel` выпускает отдельный Helm release
`ai-forge-api`. Задание `config_api` читает существующую файловую переменную
`HELM_VALUES_FILE`, проверяет обязательные версии стадий и формирует отдельный
неизменяемый ConfigMap только с настройками чтения. В него входят несекретные
версии qualification и matching, настройки индекса и подключения CockroachDB.
Для файловых маршрутов `--s3-config` читает секцию `s3` из того же
`agent.yaml`, который монтируется сборщику. Оба Deployment используют одну
версию ConfigMap из `config_selectel`. Контейнер API может читать весь этот
файл. В проекцию `api.yaml` параметры S3 не копируются.
Перед выпуском API с настроенным S3 задайте в `HELM_VALUES_FILE` ключ `s3.readinessProbeKey`
в формате `sha256/<64 строчных шестнадцатеричных символа>`. По этому ключу
в закупочном бакете должен быть непустой контрольный объект.
`/health/ready` выполняет ограниченный по времени GET первого
байта от имени API. `deploy_api` проверяет этот маршрут через API-сервер Kubernetes
после завершения Helm. Ошибка проверки завершает задание с ошибкой, а выпущенную
ревизию при необходимости откатывают вручную.
Раннеру нужен `get` для `services/proxy` в namespace `ai-forge`.
Пути CockroachDB принимаются
только для файлов `ca.crt`, `username` и `password`, смонтированных из Secret
`ai-forge-cockroachdb-client` и `cockroachdb-node-secret`.

Для выпуска нужны уже используемые раннером доступ к namespace `ai-forge`,
`SCR_URL`, `SCR_USER`, `SCR_PASS`, `HELM_VALUES_FILE`, pull Secret `craas-auth`
и два CockroachDB Secret. Новая CI/CD-переменная с конфигурацией API не нужна.
Deployment получает восьмизначный тег коммита. После rollout `deploy_api`
сравнивает digest из BuildKit-артефакта с `imageID` готового pod текущей
ReplicaSet. ConfigMap закреплён полным SHA коммита и digest проекции. Повтор
`config_api` с теми же входами переиспользует тот же объект; изменённая
конфигурация получает новое имя. `deploy_api` прерывается, если основная ветка
уже указывает на другой SHA.

API не запускает второй migration hook. `deploy_api` ждёт успешный
`deploy_selectel` того же SHA: agent init применяет схему, новый writer входит
в строй, а release-check дожидается фактического удаления pod прежнего writer.
После этого API однократно классифицирует legacy-строки небольшими транзакциями
и только затем открывает HTTP/gRPC listener. Release job не загружает protobuf:
сборка использует сгенерированный контракт из репозитория, поэтому доступ к
private API при выкладке не требуется.

Проверить проекцию на подставном полном `agent.yaml`, не публикуя её:

```bash
mkdir -p target/release-api
bash scripts/deploy/api_config.sh render /path/to/agent.yaml \
  0123456789abcdef0123456789abcdef01234567 target/release-api/configmap.yaml
```

Проверить release values на полученном пакете `limits-chart 0.1.7`:

```bash
LIMITS_CHART_PACKAGE=/path/to/limits-chart-0.1.7.tgz \
  bash scripts/deploy/api_values_test.sh
```

После выпуска сверить rollout, HTTPS, CORS и ответы чтения до переключения
фронтенда. В chart для API probes не заданы; `/health`, `/health/ready` и
`/api/v1/ping` проверяются явно.

```bash
kubectl --context "${CONTEXT:?}" --namespace ai-forge rollout status deployment/ai-forge-api
kubectl --context "${CONTEXT:?}" get --raw \
  '/api/v1/namespaces/ai-forge/services/ai-forge-api:health/proxy/health'
kubectl --context "${CONTEXT:?}" get --raw \
  '/api/v1/namespaces/ai-forge/services/ai-forge-api:health/proxy/health/ready'
curl --fail --show-error --silent https://api.softline.ksg.rocks/api/v1/ping
curl --fail --show-error --silent \
  -H 'Origin: https://softline.ksg.rocks' \
  'https://api.softline.ksg.rocks/api/v1/tenders?page=1&pageSize=1'
```

Для отката выбрать успешную ревизию только release `ai-forge-api`:

```bash
helm --namespace ai-forge history ai-forge-api
helm --namespace ai-forge rollback ai-forge-api "${REVISION:?}"
```

Для временной остановки масштабировать только Deployment API до нуля. Повтор
успешного `deploy_api` вернёт число реплик из release values. Эти команды не
затрагивают агент, его migration hook и каталожные Job.

```bash
kubectl --context "${CONTEXT:?}" --namespace ai-forge scale deployment/ai-forge-api --replicas=0
```

Локальные проверки CI-контрактов: `bash scripts/deploy/api_config_test.sh`,
`bash scripts/deploy/api_release_test.sh` и команда проверки chart выше.

## Ручной импорт каталога Softline

После успешного `deploy_selectel` задание `catalog_import_template` публикует
в `ai-forge` шаблон `CronJob/ai-forge-catalog-import` с `suspend: true`. По
расписанию импорт не запускается. Образ закреплён по digest, конфигурация —
по имени неизменяемого ConfigMap. При обновлении шаблона уже созданный Job
сохраняет свою версию образа и конфигурации.

Задать `CONTEXT` для нужного окружения и выполнить команду.

```bash
kubectl --context "${CONTEXT:?}" --namespace ai-forge create job ai-forge-catalog-import \
  --from=cronjob/ai-forge-catalog-import
```

Kubernetes создаст отдельный Job и pod. Проверить ход работы можно через
`kubectl get job ai-forge-catalog-import` в том же контексте и namespace.

- Обычный запуск использует `--seed auto`: проверяет sitemap и ставит
  в очередь только ранее не засеянные файлы. `off` продолжает существующую
  очередь без запросов к sitemap. `only` пополняет очередь и завершает pod.
- Импорт ждёт повторов и истечения лизов прерванных воркеров. Итоговое состояние
  успешного обхода — `Complete`, а окончательные отказы карточек входят в
  JSON-отчёт. Сбой команды и превышение 48 часов дают `Failed`.
- `catalog_logs` показывает статус Job и доступные логи принадлежащих ему pod.
  `catalog_status` и `catalog_feed` запускают собственные короткие Job и выводят
  их результаты в GitLab. Фид читает уже собранные товары. Публикация `latest`
  включается только `CATALOG_FEED_PUBLISH_LATEST=true`. Если новый пайплайн
  ещё не выпустил агента, диагностику можно запустить из предыдущего успешного
  пайплайна, пока доступны его артефакты.
- Штатный импорт работает без `--seed-limit`. Для пробного обхода с этим
  флагом использовать отдельную БД и тестовую конфигурацию S3: лимит ограничивает
  добавление URL, а воркеры читают всю очередь выбранной БД.

Чтобы продолжить только сохранённую очередь, сгенерировать Job из шаблона,
заменить `--seed` на `off` и создать полученный объект. Для заполнения очереди
с выходом после постановки использовать `only` вместо `off`.

```bash
(
  set -euo pipefail
  kube() { kubectl --context "${CONTEXT:?}" --namespace ai-forge "$@"; }
  kube create job ai-forge-catalog-import --from=cronjob/ai-forge-catalog-import --dry-run=client -o json |
    jq '(.spec.template.spec.containers[] | select(.name == "catalog") | .args) |=
      (index("--seed") as $i | .[$i + 1] = "off")' |
    kube create -f -
)
```

### Переход со старого релиза

Перед первым запуском убедиться, что старые `deploy_catalog` не выполняются,
а прежний Deployment масштабирован до нуля и его pod остановлены. Скрипт
проверяет поколение, число реплик и владельцев pod старого релиза до публикации
шаблона. Оставлять прежний Deployment остановленным. Старый Helm-релиз можно
удалить отдельно после приёмки. При выводе релиза из эксплуатации сохранить
очередь и товары в CockroachDB, объекты S3 и используемые версии ConfigMap.

### Повторный запуск

Использовать имя `ai-forge-catalog-import` при создании из шаблона. Вторая попытка создания получает
`AlreadyExists`. Завершённый импортный Job остаётся в Kubernetes сутки,
после чего имя освобождается автоматически. Job фида освобождает своё имя
через пять минут после завершения. Для раннего повтора сохранить доступные
логи и удалить только завершённый импортный Job с проверенным UID.
Шаблон CronJob обновляется на месте. Его удаление может каскадно удалить
созданные из него Job.

В примере `CONTEXT` — заранее проверенный контекст окружения. Выполнять после
разрешения на удаление этого завершённого Job.

```bash
(
  set -euo pipefail
  kube() { kubectl --context "${CONTEXT:?}" --namespace ai-forge "$@"; }
  name=ai-forge-catalog-import
  job=$(kube get job "$name" -o json)
  uid=$(jq -er '.metadata.uid' <<< "$job")
  jq -e 'any(.status.conditions[]?; .status == "True" and (.type == "Complete" or .type == "Failed"))' \
    <<< "$job" >/dev/null
  pods=$(kube get pods -l "batch.kubernetes.io/controller-uid=$uid" -o json)
  jq -e 'all(.items[]; .status.phase == "Succeeded" or .status.phase == "Failed")' \
    <<< "$pods" >/dev/null
  jq -n --arg uid "$uid" '{apiVersion:"v1", kind:"DeleteOptions", preconditions:{uid:$uid}, propagationPolicy:"Foreground"}' |
    kube delete --raw "/apis/batch/v1/namespaces/ai-forge/jobs/$name" -f -
)
```

Дождаться исчезновения старого Job и его pod перед повтором. Ручной запуск
продолжает сохранённую работу после истечения старых лизов. Для отката сначала
остановить импортный Job по отдельному разрешению и дождаться выхода его pod.

Проверка сценариев скрипта локально — `bash scripts/deploy/catalog_job_test.sh`.

## Поиск по каталогу и подбор для КП

Команда `ai-forge catalog search-index` строит индекс по действующим карточкам CockroachDB, включая товары с ценой по запросу. Процесс `ai-forge agent` обрабатывает допущенные лоты, когда `procurement.matchingWorkers` положителен. Начальная конфигурация — 0. Источник конфигурации релиза — файловая переменная `HELM_VALUES_FILE`. Пример настроек находится в `.helm/agent.config.example.yaml`.

### Первый выпуск в ai-forge

1. Flux управляет HelmRelease и тремя Secret в namespace `ai-forge`. В каталоге `selectel/k8s-limits/workloads/meilisearch/` инфраструктурного репозитория находятся `chart-ai-forge.yaml` (релиз и том) и `secrets-ai-forge.yaml` (мастер-ключ сервера и два ключа доступа к `products`). Дождаться состояния Ready у `HelmRelease/meilisearch` и `StatefulSet/ai-forge-meilisearch`, состояния Bound у `PersistentVolumeClaim/ai-forge-meilisearch` и успешного ответа `GET /health` через Service.
2. При установке на пустой том проверить наличие в Meilisearch обоих API-ключей с UID из аннотаций `ai-forge/managed-meili-key-uid` в Secret. Отсутствующий UID зарегистрировать через API управления ключами с тем же мастер-ключом, индексом `products` и `expiresAt: null`. Поисковому ключу нужен `search`. Индексатору нужны `indexes.get`, `indexes.create`, `indexes.delete`, `documents.add`, `settings.update`, `tasks.get`, `stats.get` и `search`. Сверить полученные значения с Secret без вывода в логи. При обычном обновлении с сохранённым томом ключи уже зарегистрированы.
3. Выпустить приложение с `matchingWorkers: 0`. Штатный hook `ai-forge-agent-init` применяет миграции. Перед включением воркеров настроить ключи трёх LLM-стадий через `llmStages.*.keyFile` или `llmStages.*.key`. Нужны доступ агента к NeuralProxy и конвертеру, доступ конвертера к подписанному S3 GET и доступ агента к карточкам store.softline.ru.
4. Дождаться завершения каталожного импорта и на время индексирования отложить новые ручные импорты. Запустить Job из шаблона переиндексации, как описано ниже, или использовать `catalog_search_index` текущего пайплайна. Job сверяет версию конфигурации агента и ожидает успешного завершения операций Meilisearch. Ключ эмбеддингов служит для REST-вызова OpenRouter от Meilisearch. Проверяются число действующих карточек и векторов, точный артикул (при наличии) и гибридный поиск. Пустой источник, таймаут или ошибка эмбеддера оставляют индекс неготовым. У повторной полной загрузки есть стоимость эмбеддингов. Перезапускать её при остановленном подборе.
5. После успешного завершения Job выпустить новую неизменяемую конфигурацию с нужным числом воркеров, для пилота — 1. Перед взятием первого задания агент проверяет выдачу новым поисковым ключом. Квалификация и сбор продолжают работать со своими настройками.

| Secret | Поля | Потребитель |
| --- | --- | --- |
| `ai-forge-meili-server` | `MEILI_MASTER_KEY` | StatefulSet Meilisearch |
| `ai-forge-matching-indexer` | `index-key` | Job индекса |
| `ai-forge-matching-agent` | `search-key` | Воркеры подбора |

Для старой конфигурации с выключенными воркерами монтирование поискового Secret агента необязательно. Основные статусы сборки и действующий идентификатор каталога сохраняются в таблице `catalog_search_index`.

### Ручная переиндексация

После успешного выпуска задание CI `catalog_search_index_template` публикует в namespace `ai-forge` приостановленный CronJob `ai-forge-catalog-search-index`. Для ручного запуска выберите этот CronJob в интерфейсе Kubernetes и нажмите **Run now** (в некоторых клиентах **Create Job**). Расписание выключено. Каждый запуск полностью перестраивает индекс и оплачивает эмбеддинги заново.

Из командной строки такую же Job можно создать командой:

```bash
kubectl --context "${CONTEXT:?}" --namespace ai-forge create job ai-forge-catalog-search-index \
  --from=cronjob/ai-forge-catalog-search-index
```

Перед запуском дождитесь завершения импорта и остановите воркеры подбора. Отложите новые импорты и смену конфигурации до завершения переиндексации. При старте init-контейнер `preflight` проверяет версию агента, ConfigMap, готовность Meilisearch и отсутствие работающих импортёров. У него отдельный ServiceAccount с правами чтения из инфраструктурного репозитория Flux. При отказе причину можно увидеть в логе контейнера `preflight`. Основной контейнер проверяет число воркеров и берёт блокировку индекса в CockroachDB.

Дождитесь условия `Complete` у созданной Job. Для команды выше повторно использовать то же имя можно после автоматической очистки завершённой Job (TTL 5 минут).

### Результат и оценка

Прочитать текущий результат для источника, закупки и области допуска можно командой:

```bash
ai-forge agent matching-result --config /opt/ai-forge/agent.yaml \
  --source "$SOURCE" --external-id "$EXTERNAL_ID" --lot "$LOT_ID"
```

Для допуска на уровне закупки передать пустой идентификатор лота. Команда читает CockroachDB, а идентификаторы моделей и схем для проверки версии берёт из конфигурации. В JSON находятся исходные строки, запросы, кандидаты, доказательства и `quoteDraft` при допустимом составе. Закрытая закупка и устаревший результат исключаются при чтении. Техническая ошибка источника, отсутствие подтверждённого товара и недостаток данных имеют разные причины. Сведения витрины не подтверждают срок поставки и срок действия цены.

Для контрольного прогона сохранить JSON штатной команды и выполнить:

```bash
ai-forge agent evaluate-matching service/procurement/matching/testdata/evaluation.json result.json
```

Манифест содержит проверенную отрицательную пару по закупке № 3724, версию исходного публичного документа и запрошенный артикул. Для эталонных положительных комплектов указать `allowedProductSets` и `catalogGeneration`, для проверенного отсутствия — `verifiedAbsent: true` и ту же версию каталога. Несовпадение версии делает сравнение недействительным. Контрольный результат печатает абсолютные числители и знаменатели. Для общего замера нужны размеченные источники по каждому из сценариев, включая многострочный скан. Вызовы модели учитывают число попыток и токены, которые вернул провайдер.
