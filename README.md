# Orbit

El servicio de WebSocket del chat de Jalo, en Go. Mantiene las conexiones de la app, pide a
core-api guardar cada mensaje y lo entrega. No tiene base de datos ni decide permisos.

[docs/contrato-chat.md](docs/contrato-chat.md) define los eventos y las rutas.

## Puertos y rutas

| Puerto | Ruta | Para qué |
|---|---|---|
| `PORT` (8080), público | `GET /v1/chat` | WebSocket de la app |
| | `GET /health` | 200 si el bus y core-api responden; si no, 503 y cuál falla |
| | `GET /live` | 204 mientras el proceso responda. Lo usa el healthcheck del contenedor |
| `INTERNAL_PORT` (8081), solo red interna | `POST /internal/v1/events` | core-api manda eventos silenciosos |

## Ejecutar

```bash
mkdir -p .envs && cp .env.example .envs/.env.local   # y pon las dos llaves
go run ./cmd/orbit
```

[.env.example](.env.example) explica cada variable.

## Pruebas

```bash
make check   # lo mismo que el CI
make test    # solo Orbit, con core-api simulado
```

## Código

| Carpeta | Qué hay |
|---|---|
| `internal/core/protocol` | Los eventos del WebSocket |
| `internal/core/auth` | Validación del access token |
| `internal/adapters/inbound/chat` | Conexiones, límites y entrega |
| `internal/adapters/inbound/internalapi` | La ruta que llama core-api |
| `internal/adapters/outbound` | core-api, sus llaves públicas y el bus |
| `internal/server` | Une las piezas; arranque y apagado |
| `base/` | Copia de una librería. Orbit ya no la usa |

## Una sola instancia

`EVENT_BUS=memory` entrega dentro del proceso, así que dos instancias no se verían entre sí. Para
tener varias hay que agregar un bus compartido en `internal/adapters/outbound/bus`.

Al reiniciar, Orbit cierra las conexiones con 1001 y termina de guardar lo recibido. La app
reconecta y recupera del historial lo que no le llegó.

## Publicar

Un tag `vX.Y.Z` o `vX.Y.Z-rc.N` publica `registry.jalocompany.tech/orbit:<tag>`. No despliega: la
versión se elige con `DOCKER_TAG` en Dokploy, con [compose.dokploy.yml](compose.dokploy.yml).
