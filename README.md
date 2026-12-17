# enaire-drones-cli

Zero-dependency Go CLI and read-only stdio MCP server for Spain's **ENAIRE Drones** (`drones.enaire.es` / `servais.enaire.es`) — active UAS NOTAMs, operational avisos, restricted UAS geographic zones, infrastructure restrictions, and general urban-environment notices via ENAIRE's public keyless ArcGIS REST services.

No API key, no account, no cookies, no browser automation, and zero external Go dependencies. Release archives ship `CGO_ENABLED=0` standalone binaries (statically linked on Linux; standard OS libraries on macOS and Windows) with embedded `time/tzdata`; local `go install` builds work out of the box and report their module version automatically.

## Quick start

```bash
go install github.com/AbrahamCete/enaire-drones-cli/cmd/enaire-drones@latest

# Consolidated location check around Madrid center (1000 m buffer)
enaire-drones check --lat 40.4168 --lon -3.7038 --radius 1000 --human

# List active Spanish UAS NOTAMs (optionally filtered by FIR or coordinates)
enaire-drones notams --limit 10 --human
enaire-drones notams --fir LECM --search uas --human

# List operational avisos (COATS, danger areas, sensitive fauna)
enaire-drones avisos --limit 10 --human

# List restricted UAS geographic zones (R-Restringida, P-Prohibida, TRA, TSA, ENR_5_5)
enaire-drones zonas --type P-Prohibida --human

# List infrastructure UAS zones intersecting a coordinate + radius
enaire-drones infra --lat 40.4168 --lon -3.7038 --radius 1000 --human
```

All commands emit structured **JSON** on `stdout` by default; pass `--human` for terminal-safe output sanitized against ANSI escapes, ASCII/C1 controls, and Unicode BiDi/line controls. JSON errors on `stderr` also `\uXXXX`-escape DEL, C1, BiDi, and Unicode line/paragraph controls while preserving decoded JSON values.

## Commands

| Command | Purpose | Key flags |
| --- | --- | --- |
| `enaire-drones check` | Query all 5 verified ENAIRE Drones layers at a WGS84 point + optional buffer | `--lat <lat>` (required), `--lon <lon>` (required), `--radius <m>` (default `0`, max `100000`), `--human`, `--timeout` |
| `enaire-drones notams` | List active UAS NOTAMs (`NOTAM_UAS_APP_V3/MapServer/1`) | `--lat`, `--lon`, `--radius`, `--fir <ICAO>`, `--search`, `--limit 50`, `--human`, `--timeout` |
| `enaire-drones avisos` | List operational UAS avisos (`Drones_ZG_Aero_V3/MapServer/2`) | `--lat`, `--lon`, `--radius`, `--search`, `--limit 50`, `--human`, `--timeout` |
| `enaire-drones zonas` | List restricted UAS zones (`Drones_ZG_Aero_V3/MapServer/10`) | `--lat`, `--lon`, `--radius`, `--type`, `--search`, `--limit 50`, `--human`, `--timeout` |
| `enaire-drones infra` | List infrastructure UAS zones (`Drones_ZG_Infra_V0/MapServer/11`) | `--lat`, `--lon`, `--radius`, `--search`, `--limit 50`, `--human`, `--timeout` |
| `enaire-drones mcp` | Start the strictly read-only stdio MCP server | — |
| `enaire-drones version` | Print CLI version | `--human` |
| `enaire-drones help [cmd]` | Show general or per-command help | — |

Negative coordinates work naturally both as `--lon -3.7038` and `--lon=-3.7038`. On list commands, `--lat` and `--lon` must be provided together (and `--radius` requires both).

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success |
| `1` | Upstream HTTP/ArcGIS error, network error, rate-limit (`403`/`429`), malformed response, timeout, or stdout write error |
| `2` | Invalid arguments, flags, coordinates/radius/FIR/limit, `--timeout <= 0`, or invalid loopback `ENAIRE_DRONES_BASE_URL` |
| `3` | Resource not found |

## MCP server (`enaire-drones mcp`)

`enaire-drones mcp` runs a strictly read-only JSON-RPC 2.0 MCP server over stdin/stdout (`2025-06-18` and `2024-11-05`). It requires `initialize` before `tools/list` and `tools/call` (allowing pre-init `ping`), enforces RFC 8259 JSON whitespace, recursive no-duplicate-key validation across the envelope and `params` (bounded depth 64), typed `_meta.progressToken` (`string | number`), strict UTF-8 and exact numeric validation, a 10 MiB per-line input frame cap, active in-flight request ID collision rejection, bounded concurrency (4 running / 16 in-flight) with explicit `"timeout"` tool errors on server deadlines vs reply suppression on client `notifications/cancelled`, a 5-second EOF drain grace, and prompt `SIGTERM` shutdown even if stdout is stalled.

```json
{
  "mcpServers": {
    "enaire-drones": {
      "command": "enaire-drones",
      "args": ["mcp"]
    }
  }
}
```

Exposed read-only tools (`readOnlyHint: true`, `destructiveHint: false`, `idempotentHint: true`, `openWorldHint: true`):

- `enaire_check_location` — Consolidated check across all 5 ENAIRE Drones layers at `(lat, lon, radius)`
- `enaire_list_notams` — List/filter active Spanish UAS NOTAMs
- `enaire_list_avisos` — List/filter operational UAS avisos
- `enaire_list_zones` — List/filter restricted UAS geographic zones
- `enaire_list_infra` — List/filter infrastructure UAS geographic zones

## Data source, scope, and honest limits

- **Informational only — never a flight clearance**: `check` reports all intersecting restricted zones, active NOTAMs, operational avisos, infrastructure zones, and general urban notices, together with `has_restrictions`, `urban_notice_applicable`, and an explicit legal disclaimer. It **never** asserts that a flight is legally authorized. Additional layers (such as aerodrome CTR/ATZ or protected natural areas ENP) and AESA category rules must always be verified directly on [drones.enaire.es](https://drones.enaire.es/) and [AESA](https://www.seguridadaerea.gob.es/).
- **Verified ArcGIS REST layers** under `https://servais.enaire.es/insignias/rest/services`:
  - `NOTAM/NOTAM_UAS_APP_V3/MapServer/1/query` — Active UAS NOTAM areas (`notamId`, `fir`, `itemA`–`itemG`, vertical limits, dual RFC 3339 UTC + `Europe/Madrid` timestamps)
  - `NSF/Drones_ZG_Aero_V3/MapServer/2/query` — Operational avisos (`COATS`, `D-Peligrosa`, `LFR`, `PROHIBIDO VFR`, `Zona Fauna Sensible`)
  - `NSF/Drones_ZG_Aero_V3/MapServer/10/query` — Restricted UAS geographic zones (`R-Restringida`, `P-Prohibida`, `TRA`, `TSA-Temporalmente Segregada`, `ENR_5_5`)
  - `NSF/Drones_ZG_Infra_V0/MapServer/11/query` — Infrastructure UAS zones (~14,000+ nationwide records; ArcGIS `maxRecordCount` is 4,000, so nationwide queries surface `exceeded_transfer_limit: true` and `truncated: true` — use `--lat/--lon` for complete local coverage)
  - `NSF/Drones_ZG_Urbano_V0/MapServer/11/query` — Region-wide general urban-environment notice (4 FIR/ATZ polygons reminding pilots to check urban-area rules and notify Ministerio del Interior when applicable; not a parcel-level urban cadastre, and therefore reported separately via `urban_notice_applicable` rather than forcing `has_restrictions: true` across all of Spain)
- **ArcGIS JSON errors & transfer limits**: ArcGIS REST endpoints can return `{"error": {...}}` with HTTP 200; the client detects and classifies these as non-retryable `UpstreamError`s. Whenever ArcGIS sets `exceededTransferLimit: true`, responses explicitly report `truncated: true` and emit a warning.
- **Safety guards**: Read-only HTTP `GET` only; never interpolates user input into ArcGIS SQL `where` clauses; strict 3-tuple origin matching (`scheme`, `host`, `port`) on redirects without leaking redirect URLs; 32 MiB decompressed body cap; strict UTF-8 and JSON validation; header-level `403`/`429` classification without retrying; bounded `503 Retry-After` (max 5s).
- **Environment variables**:
  - `ENAIRE_DRONES_BASE_URL` — Loopback-only test override (`localhost`, `127.0.0.1`, bracketed `[::1]`; rejects non-loopback hosts, userinfo, queries, fragments, empty ports).
  - `ENAIRE_DRONES_LIVE=1` — Opt-in flag to run live integration tests against `servais.enaire.es`.

## Development and verification

```bash
gofmt -l .
go vet ./...
go test -race -cover -count=1 ./...

# Opt-in live verification against servais.enaire.es
ENAIRE_DRONES_LIVE=1 go test -race -v -count=1 ./internal/enaire
```

## License

MIT — see [LICENSE](LICENSE).
