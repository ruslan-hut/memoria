# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

**memoria** — Go service that stores versions of 1C:Enterprise objects (documents and catalog items: `Документ.РасходнаяНакладная`, `Документ.КассовыйОрдер`, `Справочник.Товары`, `Справочник.Контрагенты`). The client 1C configuration captures every content-changing write of an object inside the write transaction, queues it, and its exchange driver pushes batches here. The 1C «История версий» form reads versions back through the same API. There is no web UI: access control stays in 1C.

API contract: `docs/api.md` — keep it in sync with handlers.

## Commands

```bash
make build    # ./bin/server
make run      # go run, reads config/config.yaml
make test     # go test -race ./... — needs MongoDB: make test-mongo-up (127.0.0.1:27018)
make test-short   # unit tests only
make vet
make docker-up / docker-down / docker-logs   # server + MongoDB 7
```

Single test: `go test ./internal/handler/http -run TestIngest -v`. Integration tests use `MEMORIA_TEST_MONGODB_URI` (default `mongodb://localhost:27018`), each in its own throwaway database; port 27017 is taken by other local stacks.

## Layout

```
cmd/server/                 entrypoint (-conf path, default config/config.yaml)
internal/config/            YAML + env (cleanenv); a missing file means env only; mask rules file
internal/domain/            Version model, object types, ordered Body, Diff, Masker
internal/versioning/        service: ingest with masking by registry, diff, stats, obfuscate
internal/repository/mongodb/ versions (indexes, TTL, mask sweep, stats), subjects registry
internal/handler/http/      chi router, API key auth, handlers
internal/mongotest/         throwaway database on a real MongoDB for integration tests
internal/app/               wiring and graceful shutdown
config/obfuscation.example.yaml  example mask rules, generic names; real rules live outside the repo
internal/config/testdata/   generic rules fixture for tests
docs/api.md                 API contract for the 1C side
```

## Rules that are easy to break

- **Idempotency by `version_id`.** Ingest inserts unordered; duplicate-key errors mean "already stored" and count as accepted. Any other write error fails the whole request with 503 so 1C resends the batch.
- **Order by `write_seq`, never by arrival time.** Batches may arrive out of order.
- **The service does not interpret object bodies** beyond masking, diff and the title. `header`/`tables` are `domain.Body` (an ordered `bson.D`), parsed by our own decoder, not ExtJSON, to keep attribute order. Names are 1C metadata names in Cyrillic.
- **`object_type` is `Класс.Имя`** (`Документ.…` / `Справочник.…`), the same string as `type` of a reference. Catalogs accept only `write`/`delete`.
- **References compare by `type` + `uuid`** in diff; the presentation is export-time and may be masked.
- **Address versions by `version_id`.** `n` in lists shifts when TTL removes old versions.
- **TTL = `versions.retention_days`** on `written_at`, re-applied with `collMod` at every startup. Retention is configured here only; 1C does not know it.
- **Key separation.** `api_keys` → `versions:write` + `versions:read`; `obfuscate_keys` → `subjects:obfuscate` only. The obfuscation key must never be the key the exchange driver sends; config validation refuses a key in both lists.
- **Masking on ingest has two passes**: before insert (registry lookup) and after insert over the batch ids with `obfuscated != true` — it catches a subject registered mid-batch and a resent duplicate stored before registration. Don't drop the second pass.
- **Mask rules are config**, not code, and **not in this repo**: it is public, real attribute names of a client configuration must not be committed. The repo has only `config/obfuscation.example.yaml`; tests use `internal/config/testdata/obfuscation.yaml`. Path: `obfuscation.rules_file` / `OBFUSCATION_RULES_FILE`, image default `/etc/memoria/obfuscation.yaml` (mounted). The file is required — the server refuses to start without it; a version whose type has no rule is counted in `versions_without_rule`.
- **`title` is built on ingest** from header attributes in the `titles` section of the rules file (names stay out of code). A tombstone takes the previous version's title and, when 1C sent none, its `subjects` (otherwise masking never finds it); masking rebuilds the title from the masked header (a tombstone's title is masked whole) — every masking path goes through `Service.mask`, not `Masker.Apply`. Applied title rules are remembered in the `meta` collection; `FillTitles` retitles changed or removed types in the background at startup (deploy checks `/health` right away).
- **Search (`GET /api/v1/versions`) pages by cursor** `(written_at, version_id)` descending; indexes `period`, `type_period`, `user_period` match that sort and are built in the background (`EnsureSearchIndexes`), not in `EnsureIndexes`. Title search is a quoted case-insensitive regex, no index.
- **Validation errors are per version** (`rejected[]` with index and field names); a bad snapshot must not block the rest of the batch.
- Personal data lives in `header`/`tables` (contractor presentation, free-form key/value sections, addresses). Do not log bodies.

## Deployment

Docker image: no `config.yaml` (dev keys never ship) and no mask rules — env only, rules mounted at `/etc/memoria/obfuscation.yaml`.

Production: push to `master` → `.github/workflows/deploy.yml` (vet, short tests, build) sends the binary over SSH; the server side installs it, restarts the service and rolls back if `/health` fails. Host and key are repository secrets (`DEPLOY_HOST`, `DEPLOY_SSH_KEY`, `DEPLOY_KNOWN_HOSTS`).
