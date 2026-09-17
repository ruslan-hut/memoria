# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

**memoria** — Go service that stores versions of 1C:Enterprise documents. The 1C configuration «ПростойУчетRiorNails» (`~/projects/rior-cf`) captures every content-changing write of a document inside the write transaction, queues it, and its exchange driver `Site_Versions` pushes batches here. The 1C «История версий» form reads versions back through the same API. There is no web UI: access control stays in 1C.

Task plan and all design decisions: `~/projects/rior-cf/tasks/document_versions/План_задачи.md`. API contract: `docs/api.md` — keep it in sync with handlers.

## Commands

```bash
make build    # ./bin/server
make run      # go run, reads config/config.yaml
make test     # go test ./...
make vet
make docker-up / docker-down / docker-logs   # server + MongoDB 7
```

Single test: `go test ./internal/handler/http -run TestIngest -v`.

## Layout

```
cmd/server/                 entrypoint (-conf path, default config/config.yaml)
internal/config/            YAML + env (cleanenv); a missing file means env only
internal/domain/            Version model and validation
internal/repository/mongodb/ versions collection, indexes, TTL
internal/handler/http/      chi router, API key auth, handlers
internal/app/               wiring and graceful shutdown
docs/api.md                 API contract for the 1C side
```

## Rules that are easy to break

- **Idempotency by `version_id`.** Ingest inserts unordered; duplicate-key errors mean "already stored" and count as accepted. Any other write error fails the whole request with 503 so 1C resends the batch.
- **Order by `write_seq`, never by arrival time.** Batches may arrive out of order.
- **The service does not interpret document bodies.** `header`/`tables` are opaque JSON objects stored as `bson.D` to keep attribute order. Names are 1C metadata names in Cyrillic.
- **Address versions by `version_id`.** `n` in lists shifts when TTL removes old versions.
- **TTL = `versions.retention_days`** on `written_at`, re-applied with `collMod` at every startup. Retention is configured here only; 1C does not know it.
- **Key separation.** `api_keys` → `versions:write` + `versions:read`; `obfuscate_keys` → `subjects:obfuscate` only. The obfuscation key must never be the key the exchange driver sends.
- **Validation errors are per version** (`rejected[]` with index and field names); a bad snapshot must not block the rest of the batch.
- Personal data lives in `header`/`tables` (contractor presentation, `ДополнительнаяИнформация`, addresses). Do not log bodies.

## Not implemented yet

`diff`, subject obfuscation (with a registry that masks future versions on ingest), `stats` — see "Запланировано" in `docs/api.md` and раздел 4 of the task plan. Repository code has no integration tests against a real MongoDB yet.
