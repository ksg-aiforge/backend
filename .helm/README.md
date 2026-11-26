# Выпуск агента AI Forge

Пайплайн основной ветки собирает образ, публикует версию ConfigMap и выпускает
`ai-forge-agent` в существующий namespace `ai-forge`. Job `ai-forge-agent-init`
выполняет миграции перед установкой и обновлением агента. Стадия deploy под
блокировкой релиза сверяет коммит с текущей основной веткой перед Helm.

1. Заполнить в копии `agent.config.example.yaml` параметры S3 `endpoint`,
   `bucket`, `accessKeyId` и `secretAccessKey`. Загрузить YAML
   как файловую переменную GitLab CI/CD `HELM_VALUES_FILE`. Стадия `config`
   передаёт весь YAML, включая ключи S3, в ConfigMap. Переменная
   `VALUES_FILE` в пайплайне указывает на Helm values из репозитория.
2. Настроить `KUBE_CONTEXT`, `IMAGE_REPOSITORY`,
   `IMAGE_PULL_SECRET`, `SCR_URL`, `SCR_USER` и `SCR_PASS`.
   Образ должен быть доступен из `ai-forge`. Для CockroachDB используются
   готовые `ai-forge-cockroachdb-client` и `cockroachdb-node-secret`.
   Job и агент монтируют ConfigMap и проекции CockroachDB.
   `init` открывает соединение с CockroachDB.
3. Проверить, что Job завершился, агент отвечает на `/health/ready` и `/metrics`,
   а новые карточка и вложение появились в хранилищах.

Одинаковый YAML использует тот же неизменяемый ConfigMap. Хранить ConfigMap,
на которые ссылается история выпуска. После ошибки миграции проверить, что
предыдущий Job завершился, и определить фактическую версию и состояние схемы.
Dirty-миграция требует согласованного восстановления перед повтором.
Helm откатывает образ и ссылку на конфигурацию. Применённая схема остаётся в базе,
поэтому миграции сохраняют совместимость с предыдущим агентом.
