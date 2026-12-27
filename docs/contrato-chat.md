# Contrato del chat

Qué se dicen la app, Orbit y core-api para el chat 1 a 1 y para avisar a la app de otros cambios
sin mostrar nada (eventos `silent`). Un cambio aquí se acuerda antes de programarlo.

## Quién hace qué

| Pieza | Responsabilidad |
|---|---|
| App | Envía por el WebSocket. Lee conversaciones e historial por la API. |
| Orbit | Mantiene las conexiones, pide a core-api guardar cada mensaje y lo entrega. No guarda nada ni decide permisos. |
| core-api | Decide quién puede escribir, guarda los mensajes y dice a quién entregarlos. Le pide a Orbit mandar los eventos silenciosos. Es la fuente de verdad. |

```
app ── message.send ──▶ Orbit ── POST /internal/v1/messages ──▶ core-api
app ◀── message.ack ─── Orbit ◀── mensaje guardado y destinatarios ──┘
                          └── message.new ──▶ los demás dispositivos
```

Un mensaje se entrega solo después de guardarse. El WebSocket es un aviso rápido: si algo no llega
por ahí, siempre se recupera del historial.

## Datos comunes

- Los campos van en `snake_case` y las fechas en ISO 8601 con zona horaria.
- `user_id` es un entero, como en el resto de core-api. En el token viene como texto.
- Los ids de conversación y mensaje son UUID.
- `seq` es el número del mensaje dentro de su conversación: 1, 2, 3… sin huecos. Lo asigna
  core-api y es lo que ordena los mensajes; la fecha solo se muestra.
- `client_id` es un UUID que crea la app para cada mensaje. No cambia al reintentar.

### Mensaje

```json
{
  "id": "0b0e6c1c-6f0f-4d0e-9d6a-0f6f0c5f2a11",
  "conversation_id": "5a0c3a52-2c55-4c0e-8f5e-3f1f2f1f7b10",
  "seq": 12,
  "client_id": "c7f7d5a8-5a53-4d1c-8a4e-9f3a5b0d1e22",
  "sender_id": 42,
  "text": "¿Vas al jale?",
  "status": "visible",
  "created_at": "2026-12-27T05:30:00.123456Z"
}
```

`status` es `visible`, `removed` (lo retiró moderación) o `erased` (quien lo escribió eliminó su
cuenta). En los dos últimos, `text` es `null`; con `erased`, `sender_id` también. El mensaje
conserva su `seq`, para que no queden huecos.

El texto lleva de 1 a 2000 caracteres. core-api quita los espacios de los extremos; lo demás llega
idéntico a como se escribió.

### Conversación

```json
{
  "id": "5a0c3a52-2c55-4c0e-8f5e-3f1f2f1f7b10",
  "kind": "direct",
  "person": { "id": 7, "display_name": "Beto", "username": "beto", "avatar": null },
  "last_message": { "…": "un mensaje" },
  "unread_count": 3,
  "read_seq": 9,
  "can_send": true,
  "created_at": "2026-12-20T18:00:00Z"
}
```

- `kind` solo vale `direct`. Existe para admitir grupos después; la app ignora los valores que no
  conozca.
- `last_message` es `null` si aún no hay mensajes.
- `person` es `null` y `can_send` es `false` si la otra persona eliminó su cuenta.
- `read_seq` es hasta dónde leyó quien pregunta. No se informa de lo que leyó la otra persona.

## WebSocket (app ↔ Orbit)

### Conectar

`GET wss://<dominio de Orbit>/v1/chat` con `Authorization: Bearer <access token>`. El token no se
acepta en la URL, porque las URL quedan en los registros.

Orbit exige un access token vigente de core-api: firma RS256 con una llave de
`/api/v1/auth/jwks.json`, `iss` y `aud` de core-api, `token_use` igual a `access`, y `exp` y
`user_id` presentes. Si no, responde **401** y no abre la conexión. Si no puede leer las llaves de
core-api responde **503**: el token quizá sirve, así que la app reconecta con espera sin renovarlo.

Una persona puede tener varios dispositivos conectados a la vez.

### Formato

Cada evento es un objeto JSON en un mensaje de texto, con los mismos tres campos en ambos sentidos:

```json
{ "type": "message", "event": "message.new", "data": { } }
```

`type` es la categoría y `event` dice qué pasó. La app decide primero por `type`:

| `type` | Para qué | Qué hace la app |
|---|---|---|
| `message` | Mensajes del chat | Lo muestra en la conversación |
| `silent` | Cambios en la app que no son mensajes | Actualiza datos o contadores, sin mostrar un aviso |
| `system` | La propia conexión y la respuesta a un envío | Lo maneja por dentro |

La app ignora los `type` y `event` que no conoce, así que se pueden añadir sin romper versiones
viejas. Orbit responde `unknown_event` a lo que no conoce.

### Eventos

| `type` | `event` | Dirección | `data` |
|---|---|---|---|
| `message` | `message.send` | app → Orbit | `client_id`, `conversation_id`, `text` |
| `message` | `message.new` | Orbit → app | `message`. A los dispositivos de la otra persona y a los demás de quien envió |
| `silent` | `notification.created` | Orbit → app | `notification_id` |
| `system` | `connection.ready` | Orbit → app | `user_id`, `expires_at` (cuándo vence el token) |
| `system` | `message.ack` | Orbit → app | `message`. Solo al dispositivo que envió |
| `system` | `error` | Orbit → app | `code`, `message`, `retryable`, y `client_id` si responde a un envío |

A cada `message.send` le corresponde un `message.ack` o un `error` con el mismo `client_id`.

### Eventos silenciosos

Avisan de que algo cambió para que la app lo vuelva a pedir. El primero es `notification.created`:
al recibirlo, la app consulta `GET /notifications/summary/` y, si la bandeja está abierta, también
la lista.

- **Llevan ids, no contenido.** El dato se pide a core-api, que revisa los permisos.
- **No se guardan ni se reintentan.** Pueden perderse o llegar repetidos, y la app funciona igual.
- **Llegan a todos los dispositivos conectados** de cada destinatario. Con la app cerrada, el aviso
  sigue siendo un push.

Un `event` nuevo se anota en la tabla de arriba con su `data`. Orbit no necesita cambios para
entregarlo.

### Errores de un envío

| `code` | `retryable` | Cuándo |
|---|---|---|
| `invalid_message` | no | Falta un campo, no es válido o el texto pasa del límite |
| `unknown_event` | no | Orbit no conoce ese `type` o `event` |
| `conversation_not_found` | no | No existe, no participa, o hay un bloqueo entre los dos |
| `messaging_not_allowed` | no | La otra persona ya no tiene cuenta activa, o quien envía no puede escribir |
| `client_id_conflict` | no | Ese `client_id` ya se usó con otro texto o conversación |
| `rate_limited` | sí | Demasiados mensajes seguidos. Trae `retry_after` en segundos |
| `unavailable` | sí | core-api no respondió o el chat está apagado. No se entregó nada |

Dejar de seguirse no impide seguir escribiéndose. Para cortar una conversación se bloquea a la
persona. Un bloqueo se responde igual que una conversación inexistente, para no revelarlo.

### Cierre de la conexión

| Código | Motivo | Qué hace la app |
|---|---|---|
| 1001 | Orbit se reinicia | Reconecta con espera |
| 1009 | El evento pasa de 16 KB | No lo reenvía |
| 4401 | El token venció | Renueva el token y reconecta enseguida |
| 4408 | Dejó de responder o lee demasiado lento | Reconecta con espera |
| 4429 | Insiste después de `rate_limited` | Reconecta con espera |

Orbit manda un ping cada 30 segundos y cierra si no hay respuesta en 10. El access token dura 15
minutos: la app puede renovarlo y reconectar antes de `expires_at` para que no se note.

Cada persona puede mandar 20 eventos seguidos y después 2 por segundo, sumando sus dispositivos.
Lo que pase de ahí recibe `rate_limited`; tras 10 seguidos, el siguiente cierra con 4429.

Un cliente que dejó de leer puede ver la conexión cortada sin código: el aviso tampoco le llega.
La app trata un corte sin código como 4408.

Las esperas empiezan en 1 segundo, se duplican hasta 30 y llevan una parte al azar.

## Reintentos sin duplicados

1. La app crea el `client_id`, muestra el mensaje como «enviando» y lo manda.
2. Con `message.ack` pasa a «enviado».
3. Sin respuesta en 10 segundos, o si se cae la conexión, lo reenvía con **el mismo** `client_id`
   al reconectar.
4. Con un error no `retryable` pasa a «fallido».

core-api guarda una sola vez cada par (`sender_id`, `client_id`): un reintento devuelve el mensaje
original. Orbit vuelve a entregarlo, por si se cayó antes de hacerlo la primera vez; la app
descarta los repetidos por `id`.

## Recuperación al reconectar

La app guarda el último `seq` seguido que tiene de cada conversación.

1. Al recibir `connection.ready`, vuelve a pedir la lista de conversaciones y el resumen de
   notificaciones, por si se perdió algún evento silencioso.
2. En las que tengan un `last_message.seq` mayor que el suyo, pide el historial con
   `after_seq=<el suyo>` hasta que `has_more` sea `false`.
3. Reenvía los mensajes sin confirmar.
4. Si `message.new` llega con un salto (tiene el 10 y llega el 12), pide `after_seq=10`.

Los eventos que lleguen mientras tanto se juntan por `id` y se ordenan por `seq`.

## API para la app (core-api)

Rutas bajo `/api/v1`, a través del gateway, con el access token y el correo verificado. Los errores
usan el formato de siempre: `{"status": 404, "errors": [{"code", "message", "param"}]}`. Con el
chat apagado (`MESSAGING_ENABLED=false`) todas responden 404.

| Ruta | Qué hace |
|---|---|
| `POST /conversations/` | Abre el chat con `{"user_id": 7}`. **201** si es nuevo, **200** si ya existía |
| `GET /conversations/` | Lista por último mensaje, paginada con `cursor` y `page_size` (25; máximo 50) |
| `GET /conversations/summary/` | `{"unread_count": 4}`: conversaciones con mensajes sin leer |
| `GET /conversations/{id}/` | Una conversación |
| `GET /conversations/{id}/messages/` | Historial |
| `PUT /conversations/{id}/read/` | Marca como leído hasta `{"seq": 12}`. **200** con la conversación |

**Abrir un chat.** Si la conversación ya existe se devuelve siempre. Para crearla hace falta que
las dos personas se sigan; si no, **403** `mutual_follow_required`. Si la persona no existe o hay
un bloqueo, **404**. Consigo mismo, **400** `invalid`. El perfil público (`GET /profiles/{id}/`)
suma `can_message` para saber si mostrar el botón.

**Historial.** Acepta `before_seq` o `after_seq`, no los dos, y `page_size` (50; máximo 100). Sin
ninguno trae los más recientes. Siempre viene de menor a mayor `seq`:

```json
{ "results": [ { "…": "mensajes" } ], "has_more": true }
```

**Leído.** Nunca retrocede: un `seq` menor al guardado no cambia nada, y uno mayor al último
mensaje se toma como el último. Los mensajes propios no cuentan como no leídos.

**Bloqueo.** Mientras dure, la conversación no aparece para ninguno de los dos y sus rutas
responden 404. Al desbloquear vuelve con su historial.

**Reportar un mensaje.** Con la ruta que ya existe, `POST /reports/`, usando
`resource_kind: "message"` y el id del mensaje. Solo puede hacerlo alguien de la conversación.

## API interna para mensajes (Orbit → core-api)

`POST /internal/v1/messages` en un puerto propio de la red interna, que no pasa por el gateway.
Lleva `X-API-Key`, con una llave exclusiva para Orbit, y `X-Trace-ID`.

```json
{
  "sender_id": 42,
  "client_id": "c7f7d5a8-5a53-4d1c-8a4e-9f3a5b0d1e22",
  "conversation_id": "5a0c3a52-2c55-4c0e-8f5e-3f1f2f1f7b10",
  "text": "¿Vas al jale?"
}
```

`sender_id` sale del token que validó Orbit, nunca de lo que mande la app. Responde **201** si
guardó el mensaje o **200** si ya existía:

```json
{ "message": { "…": "el mensaje" }, "recipient_ids": [7, 42] }
```

`recipient_ids` son todos los participantes, también quien envía, por sus otros dispositivos.

| Respuesta | Evento `error` para la app |
|---|---|
| 400 | `invalid_message` |
| 403 `messaging_not_allowed` | `messaging_not_allowed` |
| 404 | `conversation_not_found` |
| 409 | `client_id_conflict` |
| 429 | `rate_limited`, con el `Retry-After` recibido |
| 401, 403 por la llave, 5xx o sin respuesta en 5 segundos | `unavailable`, y queda en los logs de Orbit |

Orbit no reintenta por su cuenta: de eso se encarga la app, con el mismo `client_id`.

## API interna para eventos silenciosos (core-api → Orbit)

`POST /internal/v1/events` en un puerto propio de Orbit, solo de la red interna. Lleva `X-API-Key`,
con una llave distinta de la que usa Orbit para llamar a core-api, y `X-Trace-ID`.

```json
{
  "event": "notification.created",
  "user_ids": [7],
  "data": { "notification_id": "9f1c2b7e-1d0a-4a55-8b57-6a3b0c9d4e10" }
}
```

Orbit lo entrega siempre con `type: "silent"`; por aquí no se pueden mandar mensajes del chat.
Admite de 1 a 500 `user_ids` y hasta 4 KB de `data`, que es un objeto. `event` se escribe como
`notification.created`: dos partes en minúsculas, con números o `_`. No se admiten otros campos.

| Respuesta | Cuándo |
|---|---|
| 202 | Aceptado, aunque ningún destinatario esté conectado |
| 400 | Falta un campo, no es válido o pasa del límite |
| 401 | Llave incorrecta |
| 503 | Orbit se está apagando |

core-api avisa después de guardar el cambio, sin retrasar la respuesta a quien lo hizo: espera a
Orbit 2 segundos como máximo y, si falla, lo anota en los logs y sigue. No reintenta.

## Notificación push

La envía core-api, no Orbit. Muestra el nombre de quien escribe, sin el texto del mensaje. Para
abrir la conversación, los datos llevan:

```json
{ "type": "message", "conversation_id": "5a0c3a52-2c55-4c0e-8f5e-3f1f2f1f7b10" }
```

## Lo que nunca va a los logs

El texto de los mensajes, los tokens y las llaves. Para seguir un mensaje bastan `user_id`,
`conversation_id`, `client_id` y `X-Trace-ID`.

## Fuera de alcance

Otros eventos silenciosos además de `notification.created`, grupos, imágenes, «escribiendo…»,
confirmación de lectura para quien envía, y editar o borrar un mensaje propio.
