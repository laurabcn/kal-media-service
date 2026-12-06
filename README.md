# Kal media service

Servei en Go que gestiona les fotos i vídeos dels kals (reunions de teixit). El backend Python és l'únic client: s'autentica amb una API key i Go no sap res d'usuàries.

## Posar-ho en marxa

```sh
make up      # crea .env, aixeca postgres + s3 local (RustFS) + api (:8081) + worker
make logs
make down
```

Tooling (tot via Docker, no cal tenir Go instal·lat): `make test`, `make vet`, `make lint`, `make fmt`, `make tidy`.

## API

Totes les rutes (menys `/healthz`) demanen `Authorization: Bearer <API_KEY>`.

| Ruta | Què fa |
|---|---|
| `POST /media` `{"id": "<uuid>", "content_type": "image/jpeg"}` | Registra el fitxer (idempotent) i retorna `upload_url` signada per fer-hi `PUT` |
| `POST /media/{id}/process` | Encua el processament un cop pujat; es pot repetir (el cron també per reintentar `failed`) |
| `GET /media/{id}` | Estat: `awaiting_upload`, `queued`, `processing`, `ready`, `failed` |

L'`id` el genera Python: és el que fa que repetir una crida sigui segur.

## Estructura

- `cmd/api`, `cmd/worker`: punts d'entrada.
- `internal/media`: domini i casos d'ús (sense dependències d'HTTP, BD ni S3).
- `internal/postgres`, `internal/storage`, `internal/httpapi`, `internal/webhook`: adaptadors.
- `internal/worker`: bucle que reclama feina (`FOR UPDATE SKIP LOCKED`), reintents amb backoff i webhook signat (HMAC) en acabar.

## Pendent

- Processament real a `worker.LogProcessor` (miniatures amb libvips, vídeo amb ffmpeg).
- Producció a DigitalOcean Spaces (vegeu `.env.example`) i CORS del bucket si es puja des del navegador.
- Eina de migracions (goose) en comptes de `docker-entrypoint-initdb.d`.
