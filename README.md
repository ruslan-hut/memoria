# memoria

Хранилище версий документов 1С (Go + MongoDB). Контракт — [docs/api.md](docs/api.md), контекст — [CLAUDE.md](CLAUDE.md).

```bash
make docker-up
curl -s localhost:8080/health
```

Конфиг — `config/config.yaml` (разработка) или переменные окружения (`MONGODB_URI`, `API_KEYS`, `OBFUSCATE_KEYS`, `VERSIONS_RETENTION_DAYS`, …; полный список — `internal/config/config.go`).
