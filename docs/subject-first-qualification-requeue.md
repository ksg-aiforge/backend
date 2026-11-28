# Точечный пересчёт канарейки предмета ПО

Команда `requeue-subject-first` возвращает в очередь только явно выбранные закупки с сохранённым путём канарейки. Квалификация хранится по ключу закупки. Поэтому при пересчёте заново оцениваются все её лоты и пересоздаются производные работы подбора для допущенных лотов.

## Подготовить ключи

Выбрать версию канарейки по `subjectVersion` в результате или `subject_version` в логах. Сохранённый `subjectPath` отмечает участие канарейки в сохранённом результате. Причины пропуска короткого вызова доступны в логах.

Начать с исключений по предмету ПО. Запрос выполняется в транзакции только для чтения. Параметры `$1` и `$2` задают нужные `pipelineVersion` и `subjectVersion`. Для первой страницы курсор `$3`, `$4` — пустые строки. Для следующей страницы использовать последний ключ предыдущей.

```sql
SELECT jsonb_build_object('source', q.source, 'externalId', q.external_id) AS key
FROM procurement_qualification AS q
WHERE q.pipeline_version = $1
  AND (q.source, q.external_id) > ($3, $4)
  AND EXISTS (
    SELECT 1
    FROM jsonb_array_elements(
      CASE WHEN jsonb_typeof(q.admission) = 'array' THEN q.admission ELSE '[]'::JSONB END
    ) AS a(lot)
    CROSS JOIN LATERAL jsonb_array_elements(
      CASE WHEN jsonb_typeof(a.lot->'conditions') = 'array'
           THEN a.lot->'conditions' ELSE '[]'::JSONB END
    ) AS c(condition)
    WHERE a.lot->>'state' = 'excluded'
      AND c.condition->>'code' = 'software_subject'
      AND c.condition->>'verdict' = 'no'
      AND c.condition->>'subjectVersion' = $2
      AND c.condition->>'subjectPath' IN ('subject-first', 'subject-first-fallback', 'canary-common')
  )
ORDER BY q.source, q.external_id
LIMIT 100;
```

Записать выбранные объекты `key` без заголовка в JSONL. В одном файле допускается до 100 ключей. Для любого другого сохранённого результата с признаком канарейки ключ можно добавить в файл явно.

## Просмотреть и применить

1. Отключить канарейку через штатную выкладку конфигурации. Проверить, что работающие агенты используют `subjectFirst.percent: 0` и прежние воркеры завершились.
2. Подготовить манифест с актуальным агентским конфигом. Стандартный вывод содержит JSONL. Пропуски и диагностические сообщения выводятся в stderr.

   ```sh
   ai-forge requeue-subject-first --config agent.yaml \
     --keys-file keys.jsonl --subject-version "$subject_version" > manifest.jsonl
   ```

3. Проверить состав манифеста и применить выбранный список.

   ```sh
   ai-forge requeue-subject-first --config agent.yaml --apply --manifest manifest.jsonl
   ```

Для каждого ключа команда сверяет сохранённый результат с манифестом. При активной аренде, изменившихся входных данных или истёкшем сроке подачи ключ пропускается с причиной. Успешно сброшенный допуск и производные результаты подбора перестают быть текущими в одной транзакции. Новый результат публикует обычный агент квалификации.

При прерывании можно повторить тот же манифест. Уже сброшенные или изменившиеся результаты будут пропущены. Для ключей, пропущенных из-за аренды, после её завершения следует заново подготовить манифест.
