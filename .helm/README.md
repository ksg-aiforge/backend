# Выпуск агента AI Forge

Пайплайн основной ветки собирает образ, публикует версию Secret и выпускает
`ai-forge-agent` в существующий namespace `ai-forge`. Job `ai-forge-agent-init`
выполняет миграции перед установкой и обновлением агента. Стадия deploy под
блокировкой релиза сверяет коммит с текущей основной веткой перед Helm.

1. Заполнить параметры S3 в копии `agent.config.example.yaml`. Для квалификации
   указать `procurement.qualificationWorkers` и заполнить секции `qualification`,
   `neuralProxy` и `llmStages.procurementQualification`, включая `key`.
   Загрузить YAML в защищённую файловую переменную GitLab CI/CD
   `AI_FORGE_AGENT_CONFIG_FILE`. Стадия `config` публикует неизменяемый
   Kubernetes Secret. При отсутствии новой переменной используется прежняя
   `HELM_VALUES_FILE`. Переменная `VALUES_FILE` указывает на Helm values.
2. Задания используют подключение Kubernetes раннера `selectel`,
   а реестр настраивается переменными `SCR_URL`, `SCR_USER` и `SCR_PASS`.
   Образ публикуется в `$SCR_URL/limits-registry/ai-forge-backend` и скачивается
   с помощью `craas-auth` в namespace `ai-forge`. Для CockroachDB используются
   готовые `ai-forge-cockroachdb-client` и `cockroachdb-node-secret`.
   Job и агент монтируют Secret и проекции CockroachDB.
   `init` открывает соединение с CockroachDB.
3. Проверить, что Job завершился, агент отвечает на `/health/ready` и `/metrics`,
   а новые карточка и вложение появились в хранилищах.

Одинаковый YAML использует тот же неизменяемый Secret. Хранить версии
конфигурации, на которые ссылается история выпуска. После ошибки миграции проверить, что
предыдущий Job завершился, и определить фактическую версию и состояние схемы.
Dirty-миграция требует согласованного восстановления перед повтором.
Helm откатывает образ и ссылку на конфигурацию. Применённая схема остаётся в базе,
поэтому миграции сохраняют совместимость с предыдущим агентом.

## Ручной импорт каталога Softline

После успешного `deploy_selectel` задание `catalog_import_template` публикует
в `ai-forge` шаблон `CronJob/ai-forge-catalog-import` с `suspend: true`. По
расписанию импорт не запускается. Образ закреплён по digest, конфигурация —
по имени неизменяемого Secret. При обновлении шаблона уже созданный Job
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
очередь и товары в CockroachDB, объекты S3 и используемые версии конфигурации.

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
