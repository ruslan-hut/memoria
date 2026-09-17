# memoria API

Хранилище версий документов 1С. Клиент — конфигурация «ПростойУчетRiorNails»: драйвер обмена `Site_Versions` пишет версии, форма «История версий» читает.
План задачи — `rior-cf/tasks/document_versions/План_задачи.md`.

## Авторизация

Заголовок `X-API-Key`. Ключи статические, из конфига сервиса:

| Ключ | Скоупы | Где лежит в 1С |
|---|---|---|
| `auth.api_keys` / `API_KEYS` | `versions:write`, `versions:read` | регистр `Site_tokens` элемента `Сайты` «Версии документов» |
| `auth.obfuscate_keys` / `OBFUSCATE_KEYS` | `subjects:obfuscate` | реквизит `SQL_Password` того же элемента |

Нет или неверный ключ — `401 UNAUTHORIZED`; ключ без нужного скоупа — `403 FORBIDDEN`.

## Ошибки

```json
{"error": "человекочитаемое описание", "code": "MACHINE_CODE"}
```

| HTTP | code | Что делать 1С |
|---|---|---|
| 400 | `INVALID_JSON`, `EMPTY_BATCH` | ошибка драйвера, не повторять |
| 401 / 403 | `UNAUTHORIZED` / `FORBIDDEN` | проверить ключ |
| 404 | `VERSION_NOT_FOUND` | версии нет или истёк срок хранения |
| 413 | `BODY_TOO_LARGE`, `BATCH_TOO_LARGE` | уменьшить пачку |
| 503 | `STORAGE_UNAVAILABLE` | повторить пачку целиком позже |

## POST /api/v1/versions — приём пачки

Скоуп `versions:write`. Идемпотентен по `version_id`: повтор пачки не создаёт дублей, уже сохранённые версии возвращаются в `accepted`.

```json
{
  "versions": [
    {
      "version_id": "uuid, генерирует 1С",
      "doc_type": "РасходнаяНакладная",
      "doc_uuid": "uuid документа",
      "written_at": "2026-09-17T12:34:56.789Z",
      "write_seq": 123456789,
      "user": {"uuid": "…", "name": "…"},
      "source": "client | background_job | http_service | exchange_load",
      "write_mode": "write | post | undo_posting | delete",
      "config_version": "0.14.0",
      "hash": "sha256, 64 символа нижнего регистра",
      "deleted": false,
      "subjects": ["uuid контрагента"],
      "metrics": {"capture_ms": 12, "size_bytes": 9400, "json_bytes": 79100},
      "header": {"Номер": "…", "Проведен": true, "Контрагент": {"type": "Справочник.Контрагенты", "uuid": "…", "presentation": "…"}},
      "tables": {"Товары": [{"LineNumber": 1, "Товар": {"type": "…", "uuid": "…", "presentation": "…"}, "Количество": 2}]}
    }
  ]
}
```

- `written_at` — RFC 3339 **с зоной** (`Z`). `XMLСтрока(Дата)` зону не пишет — драйвер добавляет `Z` к универсальному времени.
- `write_seq` > 0 — порядок версий документа; сервис сортирует по нему, а не по времени приёма.
- `deleted: true` + `write_mode: "delete"` — tombstone физически удалённого документа, `header`/`tables` не нужны. Для остальных версий оба поля обязательны и должны быть JSON-объектами.
- Содержимое `header` и `tables` сервис не разбирает и хранит с исходным порядком свойств.
- Лимиты: `versions.max_batch` (500) версий, `http.max_body_bytes` (64 МБ) на тело.

Ответ `200`:

```json
{
  "accepted": ["version_id", "…"],
  "rejected": [{"index": 3, "version_id": "…", "error": "write_seq: must be positive"}]
}
```

Невалидные версии отклоняются поштучно, остальные сохраняются. `accepted` — удалить из очереди; `rejected` — оставить в очереди и сообщить (это ошибка сериализатора, повтор не поможет). `503` — не сохранено ничего, повторить пачку.

## GET /api/v1/documents/{doc_type}/{doc_uuid}/versions — список

Скоуп `versions:read`. `doc_type` в URL — percent-encoded UTF-8.

```json
{
  "doc_type": "РасходнаяНакладная",
  "doc_uuid": "…",
  "versions": [
    {"n": 1, "version_id": "…", "written_at": "…", "write_seq": 1, "user": {"uuid": "…", "name": "…"},
     "source": "client", "write_mode": "post", "hash": "…", "deleted": false}
  ]
}
```

По возрастанию `write_seq`. `n` — номер в текущем списке для показа: сдвигается, когда старые версии истекают по сроку хранения, поэтому **адресовать версию — по `version_id`**. Пустой список — версий нет (документ не менялся или все истекли), не ошибка.

## GET /api/v1/documents/{doc_type}/{doc_uuid}/versions/{version_id} — версия

Скоуп `versions:read`. Полная версия в формате приёма плюс `received_at`. `404 VERSION_NOT_FOUND` — нет или истекла.

## Срок хранения

TTL-индекс MongoDB по `written_at`, `versions.retention_days` (по умолчанию 180). Значение применяется к индексу при каждом старте (`collMod`), смена срока — только перезапуск. Удаление фоновое, с задержкой до минуты после истечения.

## Запланировано

| Метод | Скоуп | Назначение |
|---|---|---|
| `GET /api/v1/documents/{doc_type}/{doc_uuid}/diff?from={version_id}&to={version_id}` | `versions:read` | сравнение двух версий: шапка по реквизитам, ТЧ по строкам |
| `POST /api/v1/subjects/{contractor_uuid}/obfuscate` | `subjects:obfuscate` | маскирование ПД во всех версиях субъекта + реестр для будущих версий |
| `GET /api/v1/stats` | `versions:read` | версий в сутки, p50/p95/max `capture_ms` и `size_bytes`, объём коллекции |
