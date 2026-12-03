# memoria

Хранилище версий объектов 1С — документов и справочников (Go + MongoDB). Контракт — [docs/api.md](docs/api.md), контекст — [CLAUDE.md](CLAUDE.md).

```bash
make docker-up
curl -s localhost:8080/health
```

Конфиг — `config/config.yaml` (разработка) или переменные окружения (`MONGODB_URI`, `API_KEYS`, `OBFUSCATE_KEYS`, `VERSIONS_RETENTION_DAYS`, …; полный список — `internal/config/config.go`).

Правила маскирования ПД — отдельный YAML-файл по `object_type`; в репозитории только пример с обобщёнными именами реквизитов: [config/obfuscation.example.yaml](config/obfuscation.example.yaml). Реальный файл хранится вне репозитория, путь — `obfuscation.rules_file` / `OBFUSCATION_RULES_FILE`, в образе по умолчанию `/etc/memoria/obfuscation.yaml` (монтируется снаружи; `docker compose` монтирует пример, другой файл — `OBFUSCATION_RULES=path make docker-up`). Без файла сервис не стартует: иначе обфускация регистрировала бы субъектов и ничего не маскировала. В том же файле — секция `titles`: реквизиты шапки, из которых при приёме строится `title` версии для поиска.

Тесты — на реальной MongoDB:

```bash
make test-mongo-up   # mongo:7.0 на 127.0.0.1:27018, данные в tmpfs
make vet test        # go test -race ./...
make test-short      # без MongoDB
```

Лицензия — MIT, см. [LICENSE](LICENSE).
