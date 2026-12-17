# enaire-drones-cli

[enaire-drones-cli](https://github.com/AbrahamCete/enaire-drones-cli), de AbrahamCete (MIT): consulta
en tiempo real de las capas oficiales de **ENAIRE Drones** en España (`servais.enaire.es` /
`drones.enaire.es`) con salida JSON y códigos de salida estables. Incluye comprobación espacial
consolidada por coordenadas WGS84 y radio en metros (`check`), listado y filtrado de NOTAMs activos
para UAS (`notams`), avisos operacionales (`avisos`), zonas geográficas restringidas (`zonas`),
zonas de protección de infraestructuras (`infra`) y servidor MCP (`mcp`). Produce binarios autónomos
de Go (`CGO_ENABLED=0`) sin dependencias externas de Go para Linux, macOS y Windows (enlazado
estático en Linux; bibliotecas estándar del SO en macOS/Windows) con `time/tzdata` incrustado; para
usarlo en local, sigue su README.

No necesita cuenta ni clave de API y no guarda sesiones, cookies ni ficheros en la máquina. Solo lee
mediante peticiones HTTP `GET`: ninguna orden modifica nada. Tampoco instala servicios en segundo
plano ni abre navegadores, bloquea redirecciones que cambien de esquema, host o puerto, y nunca
intenta saltarse CAPTCHAs ni protecciones anti-bot.

`enaire-drones mcp` sirve un servidor MCP por stdio con cinco herramientas de solo lectura
(`readOnlyHint: true`, `destructiveHint: false`, `idempotentHint: true`, `openWorldHint: true`):
`enaire_check_location`, `enaire_list_notams`, `enaire_list_avisos`, `enaire_list_zones` y
`enaire_list_infra`. Un agente lo arranca en local con
`{"command": "enaire-drones", "args": ["mcp"]}`.

## Límites y fuente de datos

- Usa los servicios públicos ArcGIS REST sin autenticación de ENAIRE en
  `https://servais.enaire.es/insignias/rest/services`:
  - `NOTAM/NOTAM_UAS_APP_V3/MapServer/1/query` (NOTAMs activos de UAS)
  - `NSF/Drones_ZG_Aero_V3/MapServer/2/query` (Avisos operacionales: COATS, zonas peligrosas, fauna)
  - `NSF/Drones_ZG_Aero_V3/MapServer/10/query` (Zonas Geográficas de UAS restringidas)
  - `NSF/Drones_ZG_Infra_V0/MapServer/11/query` (Zonas Geográficas de protección de infraestructuras)
  - `NSF/Drones_ZG_Urbano_V0/MapServer/11/query` (Aviso general por FIR/ATZ sobre entorno urbano)
- **Carácter estrictamente informativo (no autoriza vuelos)**: `check` informa de todas las
  restricciones, NOTAMs, avisos e infraestructuras que intersectan el punto/radio indicado junto con
  `has_restrictions`, `urban_notice_applicable` y un descargo explícito. Nunca afirma que un vuelo
  esté legalmente autorizado; antes de operar debe verificarse siempre el visor oficial
  `drones.enaire.es` (incluyendo CTR/ATZ de aeródromos y espacios naturales protegidos ENP) y la
  normativa vigente de AESA.
- **Límites de transferencia de ArcGIS (`exceededTransferLimit`)**: la capa de infraestructuras
  supera los 14.000 registros frente a un `maxRecordCount` de 4.000. Las consultas no espaciales o
  muy amplias señalan explícitamente `truncated: true`, `exceeded_transfer_limit: true` y un aviso
  recomendando acotar con `--lat`/`--lon` y `--radius`.
- **Seguridad y validación**: `ENAIRE_DRONES_BASE_URL` está restringido a `localhost` ASCII o IPs
  loopback (`127.0.0.1`, `[::1]`) sin credenciales, query, fragmento ni puerto vacío, únicamente
  para pruebas locales. Las coordenadas (`-90..90`, `-180..180`), el radio (`0..100000` m), los
  códigos FIR (`^[A-Z]{4}$`) y los límites (`0..5000`) se validan antes de realizar E/S de red, sin
  interpolar nunca entrada de usuario en cláusulas SQL `where`.
- Detecta errores ArcGIS devueltos dentro de respuestas HTTP `200` (`{"error": {...}}`), aplica un
  límite seguro de 32 MiB descomprimidos con validación estricta UTF-8/JSON, clasifica `403`/`429`
  en cabeceras sin reintentar y respeta `Retry-After` acotado en `503` (máximo 5 s) con un único
  reintento ante errores transitorios `5xx`/red.
- Las marcas temporales de validez de los NOTAMs se emiten normalizadas en RFC 3339 tanto en UTC
  como en `Europe/Madrid`, y las observaciones HTML de ArcGIS se limpian a texto plano seguro.
- Los datos proceden de ENAIRE (`servais.enaire.es` / `drones.enaire.es`). Los nombres de servicio
  versionados (`V3`, `V0`) dependen del despliegue de ENAIRE; los tests en vivo optativos
  (`ENAIRE_DRONES_LIVE=1`) permiten detectar cambios de contrato o versión de capa.

## Solapes

No se ha encontrado otro servidor ni CLI de ENAIRE Drones ni de zonas geográficas UAS en `packages/`
ni en `clis/`.

## Al mover `upstream/`

`upstream/` tiene enaire-drones-cli en el último commit revisado. Lo que instala cada persona lo
decide su README, así que fusionar una PR que mueve `upstream/` no cambia nada para quien la usa. Al
revisar un bump de Dependabot, comprueba que `listTools()` y `handleToolCall()` en
`internal/mcp/server.go`, junto con los métodos y el host en `internal/enaire/client.go`, mantienen
únicamente consultas de solo lectura y que `go.mod` sigue sin dependencias externas.
