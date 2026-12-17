package enaire

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidateLoopbackBaseURL(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "ipv4 loopback", input: "http://127.0.0.1:8080", want: "http://127.0.0.1:8080"},
		{name: "localhost with path and trailing slash", input: "https://LOCALHOST:8443/insignias/rest/services/", want: "https://LOCALHOST:8443/insignias/rest/services"},
		{name: "ipv6 loopback bracketed", input: "http://[::1]:9001", want: "http://[::1]:9001"},
		{name: "empty string", input: "   ", wantErr: true},
		{name: "non loopback public host", input: "https://servais.enaire.es/insignias/rest/services", wantErr: true},
		{name: "unicode lookalike localhost", input: "http://localho\u017ft:8080", wantErr: true},
		{name: "unbracketed ipv6", input: "http://::1:8080", wantErr: true},
		{name: "ipv6 zone", input: "http://[::1%25eth0]:8080", wantErr: true},
		{name: "userinfo credentials", input: "http://user:pass@127.0.0.1:8080", wantErr: true},
		{name: "query string", input: "http://127.0.0.1:8080?a=1", wantErr: true},
		{name: "force empty query", input: "http://127.0.0.1:8080?", wantErr: true},
		{name: "fragment", input: "http://127.0.0.1:8080#frag", wantErr: true},
		{name: "empty port", input: "http://127.0.0.1:", wantErr: true},
		{name: "port out of range", input: "http://127.0.0.1:70000", wantErr: true},
		{name: "invalid scheme", input: "ftp://127.0.0.1:21", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ValidateLoopbackBaseURL(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", tt.input, got)
				}
				var valErr *ValidationError
				if !errors.As(err, &valErr) {
					t.Fatalf("expected *ValidationError, got %T: %v", err, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tt.input, err)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestValidateCoordinatesAndRadius(t *testing.T) {
	coordTests := []struct {
		name    string
		lat     float64
		lon     float64
		wantErr bool
	}{
		{name: "madrid center", lat: 40.4168, lon: -3.7038},
		{name: "equator prime meridian", lat: 0, lon: 0},
		{name: "valid extremes", lat: -90, lon: 180},
		{name: "lat too high", lat: 90.0001, lon: 0, wantErr: true},
		{name: "lat too low", lat: -90.0001, lon: 0, wantErr: true},
		{name: "lon too high", lat: 0, lon: 180.0001, wantErr: true},
		{name: "lon too low", lat: 0, lon: -180.0001, wantErr: true},
		{name: "lat NaN", lat: math.NaN(), lon: 0, wantErr: true},
		{name: "lon Inf", lat: 40, lon: math.Inf(1), wantErr: true},
		{name: "lat -Inf", lat: math.Inf(-1), lon: -3, wantErr: true},
	}
	for _, tt := range coordTests {
		t.Run("coord_"+tt.name, func(t *testing.T) {
			err := ValidateCoordinates(tt.lat, tt.lon)
			if tt.wantErr && err == nil {
				t.Fatalf("expected error for (%v, %v)", tt.lat, tt.lon)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}

	radTests := []struct {
		name    string
		radius  float64
		wantErr bool
	}{
		{name: "zero exact point", radius: 0},
		{name: "one kilometer", radius: 1000},
		{name: "max 100km", radius: MaxRadiusMeters},
		{name: "negative radius", radius: -1, wantErr: true},
		{name: "exceeds max", radius: MaxRadiusMeters + 1, wantErr: true},
		{name: "NaN", radius: math.NaN(), wantErr: true},
		{name: "Inf", radius: math.Inf(1), wantErr: true},
	}
	for _, tt := range radTests {
		t.Run("radius_"+tt.name, func(t *testing.T) {
			err := ValidateRadius(tt.radius)
			if tt.wantErr && err == nil {
				t.Fatalf("expected error for radius %v", tt.radius)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestValidateFIRSearchLimit(t *testing.T) {
	firTests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "lowercase lecm", input: "lecm", want: "LECM"},
		{name: "canary gccc", input: " GCCC ", want: "GCCC"},
		{name: "too short", input: "LEC", wantErr: true},
		{name: "digits rejected", input: "LE12", wantErr: true},
		{name: "sql injection attempt", input: "LECM' OR 1=1", wantErr: true},
	}
	for _, tt := range firTests {
		t.Run("fir_"+tt.name, func(t *testing.T) {
			got, err := ValidateFIR(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q", tt.input)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got (%q, %v), want (%q, nil)", got, err, tt.want)
			}
		})
	}

	if err := ValidateSearch("Palacio Real"); err != nil {
		t.Fatalf("expected valid search, got %v", err)
	}
	if err := ValidateSearch("!!!"); err == nil {
		t.Fatalf("expected error for symbol-only search")
	}
	if err := ValidateLimit(-1); err == nil {
		t.Fatalf("expected error for negative limit")
	}
	if err := ValidateLimit(5001); err == nil {
		t.Fatalf("expected error for limit > 5000")
	}
	if err := ValidateLimit(50); err != nil {
		t.Fatalf("unexpected error for limit 50: %v", err)
	}
}

func TestParseExactJSONNumbers(t *testing.T) {
	intTests := []struct {
		name    string
		token   string
		want    int64
		wantErr bool
	}{
		{name: "plain int", token: "50", want: 50},
		{name: "zero", token: "0", want: 0},
		{name: "scientific exact int", token: "1e3", want: 1000},
		{name: "fractional rejected", token: "1.5", wantErr: true},
		{name: "leading zero rejected", token: "01", wantErr: true},
		{name: "huge exponent rejected", token: "1e99", wantErr: true},
		{name: "too long rejected", token: strings.Repeat("1", 65), wantErr: true},
	}
	for _, tt := range intTests {
		t.Run("int_"+tt.name, func(t *testing.T) {
			got, err := ParseExactJSONInt64([]byte(tt.token))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %d", tt.token, got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got (%d, %v), want (%d, nil)", got, err, tt.want)
			}
		})
	}

	floatTests := []struct {
		name    string
		token   string
		want    float64
		wantErr bool
	}{
		{name: "madrid lat", token: "40.4168", want: 40.4168},
		{name: "negative lon", token: "-3.7038", want: -3.7038},
		{name: "zero", token: "0", want: 0},
		{name: "leading zero rejected", token: "00.5", wantErr: true},
		{name: "trailing dot rejected", token: "40.", wantErr: true},
		{name: "leading plus rejected", token: "+40.4", wantErr: true},
		{name: "overflow rejected", token: "1e309", wantErr: true},
	}
	for _, tt := range floatTests {
		t.Run("float_"+tt.name, func(t *testing.T) {
			got, err := ParseExactJSONFloat64([]byte(tt.token))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %v", tt.token, got)
				}
				return
			}
			if err != nil || math.Abs(got-tt.want) > 1e-9 {
				t.Fatalf("got (%v, %v), want (%v, nil)", got, err, tt.want)
			}
		})
	}
}

func TestNormalizeEpochAndHTML(t *testing.T) {
	// 2026-10-01T06:00:00Z = 1790834400000 ms (CEST = UTC+2 -> 08:00:00+02:00)
	ms := int64(1790834400000)
	utc, madrid := formatEpochMillis(&ms)
	if utc != "2026-10-01T06:00:00Z" {
		t.Fatalf("unexpected UTC timestamp: %q", utc)
	}
	if madrid != "2026-10-01T08:00:00+02:00" {
		t.Fatalf("unexpected Madrid timestamp: %q", madrid)
	}

	// Winter date: 2026-12-31T14:00:00Z = 1798725600000 ms (CET = UTC+1 -> 15:00:00+01:00)
	msWinter := int64(1798725600000)
	utcW, madridW := formatEpochMillis(&msWinter)
	if utcW != "2026-12-31T14:00:00Z" || madridW != "2026-12-31T15:00:00+01:00" {
		t.Fatalf("unexpected winter timestamps: utc=%q madrid=%q", utcW, madridW)
	}

	// Null epoch
	utcN, madridN := formatEpochMillis(nil)
	if utcN != "" || madridN != "" {
		t.Fatalf("expected empty timestamps for nil epoch")
	}

	rawHTML := `Se encuentra en una <b>Zona Geográfica</b>.<p>Contacto: <a href="https://example.com">ADIF</a> &amp; ENAIRE</p>`
	got := stripHTML(rawHTML)
	if strings.Contains(got, "<") || strings.Contains(got, "&amp;") {
		t.Fatalf("HTML not stripped cleanly: %q", got)
	}
	if !strings.Contains(got, "ADIF & ENAIRE") {
		t.Fatalf("expected unescaped content, got %q", got)
	}
}

func newMockENAIREServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *Client) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client := NewClient(
		WithBaseURL(srv.URL),
		WithRetryDelay(0),
		WithNowFunc(func() time.Time { return time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC) }),
	)
	return srv, client
}

func TestClientListNOTAMs(t *testing.T) {
	var hits atomic.Int32
	_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != LayerNOTAMs {
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		if q.Get("f") != "json" || q.Get("returnGeometry") != "false" {
			t.Errorf("unexpected base query params: %v", q)
		}
		if q.Get("geometry") != "" {
			if q.Get("geometry") != "-3.7038,40.4168" || q.Get("inSR") != "4326" || q.Get("distance") != "1000" || q.Get("units") != "esriSRUnit_Meter" {
				t.Errorf("unexpected spatial params: %v", q)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"exceededTransferLimit": false,
			"features": []map[string]any{
				{
					"attributes": map[string]any{
						"OBJECTID":           101,
						"notamId":            "V03255/26",
						"fir":                "LECB",
						"itemA":              "LECB",
						"itemB":              1790834400000,
						"itemC":              1798725600000,
						"itemD":              "MON-FRI 0600-1400",
						"itemE":              "TEMPORARY RESTRICTED AREA MURCIA/TOTANA",
						"itemF":              "SFC",
						"itemG":              "04300FT AMSL",
						"qcode":              "RTCA",
						"LOWER_VAL":          0,
						"UPPER_VAL":          4300,
						"FLYING_LEVELS_DESC": "SFC / 04300FT AMSL",
						"areaSactaName":      "TRA TOTANA",
					},
				},
				{
					"attributes": map[string]any{
						"OBJECTID":  102,
						"notamId":   "V27836/26",
						"fir":       "LECM",
						"itemA":     "LEAS",
						"itemB":     1780313820000,
						"itemC":     2548195200000,
						"itemE":     "UNMANNED ACFT WILL TAKE PLACE ASTURIAS",
						"itemF":     "SFC",
						"itemG":     "00120M AGL",
						"qcode":     "WULW",
						"LOWER_VAL": 0,
						"UPPER_VAL": 400,
					},
				},
			},
		})
	})

	// Pre-I/O validation rejects bad FIR without HTTP call
	if _, err := client.ListNOTAMs(context.Background(), NOTAMQueryOptions{FIR: "BAD"}); err == nil {
		t.Fatalf("expected validation error for bad FIR")
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP hits on pre-I/O validation error, got %d", hits.Load())
	}

	// Spatial query + FIR filter
	lat, lon, rad := 40.4168, -3.7038, 1000.0
	res, err := client.ListNOTAMs(context.Background(), NOTAMQueryOptions{
		Spatial: &SpatialQuery{Lat: lat, Lon: lon, RadiusMeters: rad},
		FIR:     "lecm",
		Limit:   10,
	})
	if err != nil {
		t.Fatalf("ListNOTAMs failed: %v", err)
	}
	if res.Count != 1 || res.TotalMatching != 1 {
		t.Fatalf("expected 1 LECM NOTAM, got count=%d total=%d", res.Count, res.TotalMatching)
	}
	if res.NOTAMs[0].NotamID != "V27836/26" || res.NOTAMs[0].FIR != "LECM" {
		t.Fatalf("unexpected NOTAM: %+v", res.NOTAMs[0])
	}
	if res.NOTAMs[0].ValidFromUTC == "" || res.NOTAMs[0].ValidFromMadrid == "" {
		t.Fatalf("expected dual UTC and Madrid timestamps: %+v", res.NOTAMs[0])
	}
}

func TestClientListAvisosZonesInfra(t *testing.T) {
	_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case LayerAvisos:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"features": []map[string]any{
					{
						"attributes": map[string]any{
							"OBJECTID":    1,
							"IDENT_TXT":   "Alalpardo",
							"NAME_TXT":    "CARTA OPERACIONAL ATS",
							"TYPE_CODE":   "COATS",
							"REMARKS_TXT": "AVISO: <b>Operaciones UAS</b><p>Alalpardo</p>",
						},
					},
				},
			})
		case LayerRestrictedZones:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"features": []map[string]any{
					{
						"attributes": map[string]any{
							"OBJECTID":          3505,
							"IDENT_TXT":         "LER163",
							"NAME_TXT":          "PALACIO REAL Y CAMPO DEL MORO (Madrid)",
							"TYPE_CODE":         "R-Restringida",
							"WORKHR_CODE":       "H24",
							"NIVEL_INF":         "4000ft ALT",
							"NIVEL_SUP":         "UNL",
							"DISTVERTLOWER_VAL": 4000.0,
							"DISTVERTLOWER_UOM": "FT",
							"DISTVERTUPPER_VAL": 999.0,
							"DISTVERTUPPER_UOM": "FL",
							"LASTMOD_DATE":      1708521616000,
							"REMARKS_TXT":       "Prohibido el sobrevuelo",
						},
					},
					{
						"attributes": map[string]any{
							"OBJECTID":    3506,
							"IDENT_TXT":   "LEP101",
							"NAME_TXT":    "CENTRAL NUCLEAR",
							"TYPE_CODE":   "P-Prohibida",
							"WORKHR_CODE": "H24",
							"NIVEL_INF":   "SFC",
							"NIVEL_SUP":   "5000ft ALT",
						},
					},
				},
			})
		case LayerInfra:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"exceededTransferLimit": true,
				"features": []map[string]any{
					{
						"attributes": map[string]any{
							"OBJECTID":       1994,
							"identifier":     "INF0224",
							"type":           "CONDITIONAL",
							"type_code":      "ADIF",
							"reasons":        "OTHER",
							"lower":          0,
							"upper":          120,
							"lowerReference": "AGL",
							"upperReference": "AGL",
							"name_authority": "ADIF",
							"email":          "autorizaciones@adif.es",
							"REMARKS_TXT":    "Zona de protección ferroviaria <b>ADIF</b>",
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	})

	avRes, err := client.ListAvisos(context.Background(), AvisoQueryOptions{Search: "alalpardo", Limit: 10})
	if err != nil {
		t.Fatalf("ListAvisos failed: %v", err)
	}
	if avRes.Count != 1 || avRes.Avisos[0].TypeCode != "COATS" || strings.Contains(avRes.Avisos[0].Remarks, "<b>") {
		t.Fatalf("unexpected aviso result: %+v", avRes)
	}

	zRes, err := client.ListZones(context.Background(), ZoneQueryOptions{Type: "P-Prohibida", Limit: 10})
	if err != nil {
		t.Fatalf("ListZones failed: %v", err)
	}
	if zRes.Count != 1 || zRes.Zones[0].Ident != "LEP101" {
		t.Fatalf("unexpected zone result: %+v", zRes)
	}

	iRes, err := client.ListInfra(context.Background(), InfraQueryOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListInfra failed: %v", err)
	}
	if !iRes.ExceededTransferLimit || !iRes.Truncated || len(iRes.Warnings) == 0 {
		t.Fatalf("expected truncated warning for exceededTransferLimit infra response: %+v", iRes)
	}
	if iRes.InfraZones[0].UpperLimit != "120m AGL" {
		t.Fatalf("unexpected upper limit: %q", iRes.InfraZones[0].UpperLimit)
	}
}

func TestClientCheckLocation(t *testing.T) {
	t.Run("with restrictions and urban notice", func(t *testing.T) {
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case LayerNOTAMs:
				_ = json.NewEncoder(w).Encode(map[string]any{"features": []any{}})
			case LayerAvisos:
				_ = json.NewEncoder(w).Encode(map[string]any{"features": []any{}})
			case LayerRestrictedZones:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"features": []map[string]any{
						{"attributes": map[string]any{"OBJECTID": 3505, "IDENT_TXT": "LER163", "NAME_TXT": "PALACIO REAL", "TYPE_CODE": "R-Restringida", "WORKHR_CODE": "H24", "NIVEL_INF": "4000ft ALT", "NIVEL_SUP": "UNL"}},
					},
				})
			case LayerInfra:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"exceededTransferLimit": true,
					"features": []map[string]any{
						{"attributes": map[string]any{"OBJECTID": 1994, "identifier": "INF0224", "type": "CONDITIONAL", "type_code": "ADIF", "lower": 0, "upper": 120, "lowerReference": "AGL", "upperReference": "AGL"}},
					},
				})
			case LayerUrban:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"features": []map[string]any{
						{"attributes": map[string]any{"OBJECTID": 4, "NAME_TXT": "FIR MADRID", "TYPE_CODE": "MINT", "TIPO": "entorno urbano", "REMARKS_TXT": "Compruebe si está en entorno urbano."}},
					},
				})
			default:
				http.NotFound(w, r)
			}
		})

		res, err := client.CheckLocation(context.Background(), 40.4168, -3.7038, 1000)
		if err != nil {
			t.Fatalf("CheckLocation failed: %v", err)
		}
		if !res.HasRestrictions || !res.UrbanNoticeApplicable {
			t.Fatalf("expected has_restrictions=true and urban_notice_applicable=true: %+v", res)
		}
		if res.Counts.RestrictedZones != 1 || res.Counts.InfrastructureZones != 1 || res.Counts.UrbanNotices != 1 {
			t.Fatalf("unexpected counts: %+v", res.Counts)
		}
		if !res.Truncated || len(res.TruncatedLayers) != 1 || res.TruncatedLayers[0] != "infrastructure_zones" {
			t.Fatalf("expected truncated_layers=[infrastructure_zones], got %v", res.TruncatedLayers)
		}
		if res.NOTAMs == nil || res.Avisos == nil {
			t.Fatalf("expected non-nil empty slices for notams/avisos")
		}
		if !strings.Contains(strings.ToLower(res.Disclaimer), "not") || !strings.Contains(res.Disclaimer, "ENAIRE") {
			t.Fatalf("expected honest non-clearance disclaimer, got %q", res.Disclaimer)
		}
	})

	t.Run("only urban notice does not falsely set has_restrictions", func(t *testing.T) {
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == LayerUrban {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"features": []map[string]any{
						{"attributes": map[string]any{"OBJECTID": 4, "NAME_TXT": "FIR MADRID", "TYPE_CODE": "MINT", "TIPO": "entorno urbano"}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"features": []any{}})
		})

		res, err := client.CheckLocation(context.Background(), 40.0, -4.0, 0)
		if err != nil {
			t.Fatalf("CheckLocation failed: %v", err)
		}
		if res.HasRestrictions {
			t.Fatalf("expected has_restrictions=false when only region-wide urban notice matches")
		}
		if !res.UrbanNoticeApplicable || len(res.UrbanNotices) != 1 {
			t.Fatalf("expected urban_notice_applicable=true with 1 notice")
		}
	})
}

func TestClientSecurityGuards(t *testing.T) {
	t.Run("ArcGIS JSON error inside HTTP 200 is non-retryable UpstreamError", func(t *testing.T) {
		var hits atomic.Int32
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Failed to execute query.","details":["bad spatial ref"]}}`))
		})
		_, err := client.ListNOTAMs(context.Background(), NOTAMQueryOptions{Limit: 5})
		var upErr *UpstreamError
		if !errors.As(err, &upErr) {
			t.Fatalf("expected *UpstreamError, got %T: %v", err, err)
		}
		if hits.Load() != 1 {
			t.Fatalf("expected no retry on ArcGIS JSON error, got %d hits", hits.Load())
		}
		if upErr.StatusCode != 400 || !strings.Contains(upErr.Message, "Failed to execute query") {
			t.Fatalf("unexpected upstream error: %+v", upErr)
		}
	})

	t.Run("429 classified at headers without retry", func(t *testing.T) {
		var hits atomic.Int32
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
		})
		_, err := client.ListAvisos(context.Background(), AvisoQueryOptions{Limit: 5})
		var upErr *UpstreamError
		if !errors.As(err, &upErr) || !upErr.Blocked || upErr.RetryAfter != "60" {
			t.Fatalf("expected blocked 429 UpstreamError, got %T: %v", err, err)
		}
		if hits.Load() != 1 {
			t.Fatalf("expected 1 hit (no retry on 429), got %d", hits.Load())
		}
	})

	t.Run("503 with bounded Retry-After retries once and succeeds", func(t *testing.T) {
		var hits atomic.Int32
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			if hits.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"features": []any{}})
		})
		res, err := client.ListZones(context.Background(), ZoneQueryOptions{Limit: 5})
		if err != nil {
			t.Fatalf("expected success after single retry, got %v", err)
		}
		if hits.Load() != 2 || res.Count != 0 {
			t.Fatalf("expected 2 hits and 0 zones, got hits=%d count=%d", hits.Load(), res.Count)
		}
	})

	t.Run("503 with unbounded Retry-After fails immediately without retry", func(t *testing.T) {
		var hits atomic.Int32
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		_, err := client.ListZones(context.Background(), ZoneQueryOptions{Limit: 5})
		if err == nil || hits.Load() != 1 {
			t.Fatalf("expected 1 hit and error, got hits=%d err=%v", hits.Load(), err)
		}
	})

	t.Run("cross-origin redirect blocked without retry or URL leak", func(t *testing.T) {
		var hits atomic.Int32
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			http.Redirect(w, r, "https://evil.example.invalid/secret-token", http.StatusFound)
		})
		_, err := client.ListNOTAMs(context.Background(), NOTAMQueryOptions{Limit: 5})
		if err == nil {
			t.Fatalf("expected cross-origin redirect error")
		}
		if hits.Load() != 1 {
			t.Fatalf("expected no retry on blocked redirect, got %d hits", hits.Load())
		}
		if strings.Contains(err.Error(), "evil.example.invalid") || strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("redirect target leaked in error: %v", err)
		}
	})

	t.Run("invalid UTF-8 response rejected", func(t *testing.T) {
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte{0x7b, 0xff, 0xfe, 0x7d})
		})
		_, err := client.ListNOTAMs(context.Background(), NOTAMQueryOptions{Limit: 5})
		var upErr *UpstreamError
		if !errors.As(err, &upErr) || !strings.Contains(upErr.Message, "UTF-8") {
			t.Fatalf("expected UTF-8 UpstreamError, got %v", err)
		}
	})
}

func TestClientLive(t *testing.T) {
	if os.Getenv("ENAIRE_DRONES_LIVE") != "1" {
		t.Skip("set ENAIRE_DRONES_LIVE=1 to run live ENAIRE Drones API tests")
	}
	client := NewClient()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	t.Run("madrid center check 1000m", func(t *testing.T) {
		res, err := client.CheckLocation(ctx, 40.4168, -3.7038, 1000)
		if err != nil {
			t.Fatalf("live CheckLocation failed: %v", err)
		}
		t.Logf("Madrid 1km: has_restrictions=%v zones=%d infra=%d notams=%d avisos=%d urban=%d",
			res.HasRestrictions, res.Counts.RestrictedZones, res.Counts.InfrastructureZones,
			res.Counts.NOTAMs, res.Counts.Avisos, res.Counts.UrbanNotices)
		if !res.HasRestrictions || res.Counts.RestrictedZones == 0 {
			t.Fatalf("expected Madrid center 1km to intersect restricted zones (e.g. LER163)")
		}
		if res.Counts.UrbanNotices == 0 {
			t.Fatalf("expected FIR MADRID urban notice")
		}
	})

	t.Run("list active NOTAMs limit 3", func(t *testing.T) {
		res, err := client.ListNOTAMs(ctx, NOTAMQueryOptions{Limit: 3})
		if err != nil {
			t.Fatalf("live ListNOTAMs failed: %v", err)
		}
		t.Logf("NOTAMs returned=%d truncated=%v first=%+v", res.Count, res.Truncated, res.NOTAMs[0].NotamID)
		if res.Count == 0 {
			t.Fatalf("expected at least 1 active NOTAM")
		}
	})

	t.Run("list avisos limit 3", func(t *testing.T) {
		res, err := client.ListAvisos(ctx, AvisoQueryOptions{Limit: 3})
		if err != nil {
			t.Fatalf("live ListAvisos failed: %v", err)
		}
		t.Logf("Avisos returned=%d", res.Count)
		if res.Count == 0 {
			t.Fatalf("expected at least 1 aviso")
		}
	})

	t.Run("list restricted zones limit 3", func(t *testing.T) {
		res, err := client.ListZones(ctx, ZoneQueryOptions{Limit: 3})
		if err != nil {
			t.Fatalf("live ListZones failed: %v", err)
		}
		t.Logf("Zones returned=%d", res.Count)
		if res.Count == 0 {
			t.Fatalf("expected at least 1 restricted zone")
		}
	})

	t.Run("list infra limit 3", func(t *testing.T) {
		res, err := client.ListInfra(ctx, InfraQueryOptions{Limit: 3})
		if err != nil {
			t.Fatalf("live ListInfra failed: %v", err)
		}
		t.Logf("Infra returned=%d truncated=%v", res.Count, res.Truncated)
		if res.Count == 0 {
			t.Fatalf("expected at least 1 infra zone")
		}
	})
}
