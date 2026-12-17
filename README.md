# enaire-drones-cli

Zero-dependency Go CLI and read-only stdio MCP server for Spain's **ENAIRE Drones** (`drones.enaire.es` / `servais.enaire.es`) — published UAS NOTAMs (with temporal status and item D schedules), operational avisos, restricted UAS geographic zones, aerodrome zones (`ZG_Aeródromos`), controlled/FIZ airspace zones (`ZG_EAC_FIZ`), infrastructure restrictions, and general urban-environment notices via ENAIRE's public keyless ArcGIS REST services.

> **Important safety notice — informational only, NEVER a flight clearance:**
> `has_restrictions: null` or zero matches in the 7 queried layers **NEVER** guarantees it is legal to fly — especially near aerodromes, urban areas, environmental/protected natural areas (ENP), photographic-restriction zones (RVF), aeromodelling sites, or local/municipal restrictions. Operational `avisos` (which can include `PROHIBIDO VFR`, danger areas, and sensitive fauna notices) are reported separately and do **not** flip `has_restrictions` by themselves — operators and agents must always inspect `avisos` as well and verify [drones.enaire.es](https://drones.enaire.es/) and [AESA](https://www.seguridadaerea.gob.es/) before flying.

No API key, no account, no cookies, no browser automation, and zero external Go dependencies. Release archives ship `CGO_ENABLED=0` standalone binaries (statically linked on Linux; standard OS libraries on macOS and Windows) with embedded `time/tzdata`; local `go install` builds work out of the box and report their module version automatically.

## Quick start

```bash
go install github.com/AbrahamCete/enaire-drones-cli/cmd/enaire-drones@latest

# Consolidated 7-layer check around Madrid center (1000 m buffer)
enaire-drones check --lat 40.4168 --lon -3.7038 --radius 1000 --human

# List published Spanish UAS NOTAMs (optionally filtered by FIR or coordinates)
enaire-drones notams --limit 10 --human
enaire-drones notams --fir LECM --search uas --human

# List operational avisos (COATS, danger areas, sensitive fauna)
enaire-drones avisos --limit 10 --human

# List restricted UAS geographic zones (R-Restringida, P-Prohibida, TRA, TSA, ENR_5_5)
enaire-drones zonas --type P-Prohibida --human

# List or search infrastructure UAS zones (paginates deterministically on filtered queries)
enaire-drones infra --search INF0824 --human
enaire-drones infra --lat 40.4168 --lon -3.7038 --radius 1000 --human
```

Data commands (`check`, `notams`, `avisos`, `zonas`, `infra`) and `version` emit structured **JSON** on `stdout` by default; pass `--human` for terminal-safe output sanitized against ANSI escapes, ASCII/C1 controls, and Unicode BiDi/line controls. Both successful JSON on `stdout` and JSON errors on `stderr` `\uXXXX`-escape DEL, C1, BiDi, and Unicode line/paragraph controls while keeping decoded JSON values identical. `help`/`--help`/bare invocation emit plain text, and `mcp` speaks JSON-RPC 2.0 over stdin/stdout.

## Commands

| Command | Purpose | Key flags |
| --- | --- | --- |
| `enaire-drones check` | Query seven verified ENAIRE Drones layers at a WGS84 point + optional buffer | `--lat <lat>` (required, `19..45.5`), `--lon <lon>` (required, `-25..6`), `--radius <m>` (default `0`, max `100000`), `--human`, `--timeout` |
| `enaire-drones notams` | List published UAS NOTAMs (`NOTAM_UAS_APP_V3/MapServer/1`) with temporal status & schedule | `--lat`, `--lon`, `--radius`, `--fir <ICAO>`, `--search`, `--limit 50`, `--human`, `--timeout` |
| `enaire-drones avisos` | List operational UAS avisos (`Drones_ZG_Aero_V3/MapServer/2`) | `--lat`, `--lon`, `--radius`, `--search`, `--limit 50`, `--human`, `--timeout` |
| `enaire-drones zonas` | List restricted UAS zones (`Drones_ZG_Aero_V3/MapServer/10`) | `--lat`, `--lon`, `--radius`, `--type`, `--search`, `--limit 50`, `--human`, `--timeout` |
| `enaire-drones infra` | List infrastructure UAS zones (`Drones_ZG_Infra_V0/MapServer/11`) | `--lat`, `--lon`, `--radius`, `--search`, `--limit 50`, `--human`, `--timeout` |
| `enaire-drones mcp` | Start the strictly read-only stdio MCP server | — |
| `enaire-drones version` | Print CLI version | `--human` |
| `enaire-drones help [cmd]` | Show general or per-command help (`check`, `notams`, `avisos`, `zonas`, `infra`, `mcp`, `version`, `help`) | — |

Negative coordinates work naturally both as `--lon -3.7038` and `--lon=-3.7038`. Strict base-10 decimal validation rejects hex floats (`0x...`), underscores (`9_0`), leading-zero octal limits (`010`), nonzero underflow (`-1e-999`, `1e-4000`), and exact out-of-range decimals (`90.000000000000001`). Coordinates are also validated against ENAIRE's Spain FIR/UIR coverage (`lat [19, 45.5]`, `lon [-25, 6]`, covering the Iberian Peninsula, Balearics, Canarias, Ceuta, and Melilla): out-of-coverage points fail pre-I/O with exit code `2` (and include a swap hint when `--lat` and `--lon` appear swapped, e.g. `-3.7038, 40.4168`). On list commands, `--lat` and `--lon` must be provided together (and `--radius` requires both).

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success (including valid queries that return zero matches) |
| `1` | Upstream HTTP/ArcGIS error, network error, rate-limit (`403`/`429`), malformed response, timeout, or stdout write error (`EPIPE`/`ENOSPC`) |
| `2` | Invalid arguments, flags, coordinates/radius/FIR/limit, `--timeout <= 0`, or invalid/blank `ENAIRE_DRONES_BASE_URL` |
| `3` | Reserved for future resource-not-found lookups (no current command returns `3`) |

On Unix, `SIGPIPE` is ignored so writing to a closed stdout pipe returns exit code `1` with a JSON/human error envelope on `stderr`, and blocking CLI stdout writes respond promptly to `SIGTERM`.

## MCP server (`enaire-drones mcp`)

`enaire-drones mcp` runs a strictly read-only JSON-RPC 2.0 MCP server over stdin/stdout (`2025-06-18` and `2024-11-05`). It requires `initialize` before `tools/list` and `tools/call` (allowing pre-init `ping`), enforces RFC 8259 JSON whitespace, single-pass O(N) depth (max 64) and no-duplicate-key validation across the entire frame (observing cancellation during long walks), schema-aligned exact-integer `_meta.progressToken` (`string | integer`) and canonical exact-integer request IDs (`42e0`/`14.0` match `42`/`14` while preserving the raw ID in replies), strict UTF-8 and exact decimal/integer validation (token <= 64 bytes, exponent within `[-30, +30]`), a 10 MiB per-line input frame cap, active in-flight request ID reservations held until the sole writer writes or drops each reply, bounded concurrency (4 running / 16 in-flight) with explicit `"timeout"` tool errors on server and transport deadlines vs reply suppression on client `notifications/cancelled`, a single bounded 5-second EOF drain across workers and stdout flushing, and prompt `SIGTERM` shutdown even if stdout is stalled.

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

- `enaire_check_location` — Consolidated check across the 7 queried ENAIRE Drones layers (including `ZG_Aeródromos` and `ZG_EAC_FIZ`) at `(lat, lon, radius)` within Spain FIR/UIR coverage; inspect `avisos` separately
- `enaire_list_notams` — List/filter published Spanish UAS NOTAMs (with temporal status, validity window, and item D schedule)
- `enaire_list_avisos` — List/filter operational UAS avisos (`PROHIBIDO VFR`, danger areas, COATS, sensitive fauna — reported separately without flipping `has_restrictions`)
- `enaire_list_zones` — List/filter restricted UAS geographic zones
- `enaire_list_infra` — List/filter infrastructure UAS geographic zones

## Data source, scope, and honest limits

- **Informational only — never a flight clearance**: `check` reports intersections across **seven** queried ENAIRE Drones layers (`notams`, `avisos`, `restricted_zones`, `aerodrome_zones`, `eac_fiz_zones`, `infrastructure_zones`, `urban_notices`) and explicitly lists `omitted_layers` (`aeromodelling`, `photographic_restriction_rvf`, `protected_natural_areas_enp`). It **never** guarantees it is legal to fly — especially near aerodromes, urban areas, environmental/ENP zones, photographic-restriction (RVF) zones, aeromodelling sites, or local restrictions. Because omitted layers remain unqueried, `has_restrictions` is serialized as `true` when any queried restriction layer matches and as explicit `null` (`unknown`) — **never** `false` — whenever no match is found in queried layers (with `check_status: "no_matches_in_queried_layers_partial_coverage"` or `"notices_or_future_only_partial_coverage"`) or when any layer is truncated (`check_status: "incomplete"`). Always verify [drones.enaire.es](https://drones.enaire.es/) and [AESA](https://www.seguridadaerea.gob.es/) before flying.
- **Inspect `avisos` separately**: Operational `avisos` (which can include `PROHIBIDO VFR`, danger areas `D-Peligrosa`, COATS, and sensitive fauna notices) are reported in the dedicated `avisos` array and do **not** flip `has_restrictions` by themselves. Both CLI warnings and MCP tool descriptions highlight this explicitly — operators and agents must always inspect `avisos` too.
- **Published NOTAMs vs active right now**: ENAIRE's NOTAM layer publishes notices whose validity window starts in the future or depends on an `itemD` schedule (e.g. `MON-FRI 0600-1400`). Each NOTAM therefore carries an explicit `temporal_status` (`in_window`, `in_window_schedule_unevaluated`, `future`, `expired`, or `validity_unknown`), dual RFC 3339 UTC + `Europe/Madrid` timestamps (preserving nonzero milliseconds), and raw `item_d`. Future/expired NOTAMs are shown for planning and do not by themselves assert `has_restrictions: true` right now.
- **Verified ArcGIS REST layers** under `https://servais.enaire.es/insignias/rest/services`:
  - `NOTAM/NOTAM_UAS_APP_V3/MapServer/1/query` — Published UAS NOTAM areas
  - `NSF/Drones_ZG_Aero_V3/MapServer/1/query` — Controlled airspace and FIZ UAS zones (`ZG_EAC_FIZ`)
  - `NSF/Drones_ZG_Aero_V3/MapServer/2/query` — Operational avisos (`COATS`, `D-Peligrosa`, `LFR`, `PROHIBIDO VFR`, `Zona Fauna Sensible`)
  - `NSF/Drones_ZG_Aero_V3/MapServer/6/query` — Aerodrome and heliport UAS zones (`ZG_Aeródromos`)
  - `NSF/Drones_ZG_Aero_V3/MapServer/10/query` — Restricted UAS geographic zones (`R-Restringida`, `P-Prohibida`, `TRA`, `TSA-Temporalmente Segregada`, `ENR_5_5`)
  - `NSF/Drones_ZG_Infra_V0/MapServer/11/query` — Infrastructure UAS zones (~14,000+ nationwide records; `maxRecordCount` is 4,000). Filtered queries (`--search`) paginate deterministically via `orderByFields=OBJECTID ASC` + `resultOffset` up to a bounded 6-page cap (covering ~24,000 rows). Whenever an upstream scan remains partial, `partial_scan: true`, `observed_matching` (lower bound), and `exceeded_transfer_limit: true` are reported, `total_matching` is omitted, and human output avoids claiming zero global matches.
  - `NSF/Drones_ZG_Urbano_V0/MapServer/11/query` — Region-wide general urban-environment notice (4 FIR/ATZ polygons reminding pilots to check urban-area rules and notify Ministerio del Interior when applicable; not a parcel-level urban cadastre).
- **Strict ArcGIS contract & safety guards**: Read-only HTTP `GET` only; never interpolates user input into ArcGIS SQL `where` clauses; rejects out-of-coverage coordinates (`lat [19, 45.5]`, `lon [-25, 6]`) pre-I/O with swap detection; rejects missing/null `features`, ambiguous/case-folded top-level keys, null feature rows, missing `attributes`, and missing `OBJECTID`; detects HTTP-200 ArcGIS `{"error": {...}}`; preserves the first failing layer's error (e.g. 429 + `Retry-After`) in concurrent checks without sibling cancellation masking; preserves literal `<`/`>` comparisons during HTML remark cleanup; enforces strict 3-tuple origin matching on redirects without leaking redirect URLs; 32 MiB decompressed body cap; header-level `403`/`429` classification without retrying; bounded `503 Retry-After` (max 5s).
- **Environment variables**:
  - `ENAIRE_DRONES_BASE_URL` — Loopback-only test override (`localhost`, `127.0.0.1`, bracketed `[::1]`; rejects non-loopback hosts, userinfo, queries, fragments, empty ports, and fails closed if explicitly set to blank/whitespace).
  - `HTTPS_PROXY` / `HTTP_PROXY` / `NO_PROXY` — Standard Go `net/http` proxy variables are honored for requests to `servais.enaire.es`; loopback `ENAIRE_DRONES_BASE_URL` overrides explicitly disable proxies and ignore proxy env vars.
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
