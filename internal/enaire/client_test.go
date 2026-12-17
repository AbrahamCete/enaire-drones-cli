package enaire

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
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
		{name: "localhost with path and trailing slash canonicalized", input: "https://LOCALHOST:8443/insignias/rest/services/", want: "https://localhost:8443/insignias/rest/services"},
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
		name         string
		lat          float64
		lon          float64
		wantErr      bool
		wantContains string
		wantSwapHint bool
	}{
		{name: "madrid center", lat: 40.4168, lon: -3.7038},
		{name: "canarias tenerife", lat: 28.4636, lon: -16.2518},
		{name: "menorca east", lat: 39.95, lon: 4.32},
		{name: "coverage south-west corner", lat: CoverageMinLat, lon: CoverageMinLon},
		{name: "coverage north-east corner", lat: CoverageMaxLat, lon: CoverageMaxLon},
		{name: "equator prime meridian outside coverage", lat: 0, lon: 0, wantErr: true, wantContains: "outside ENAIRE Spain airspace coverage"},
		{name: "wgs84 extreme outside coverage", lat: -90, lon: 180, wantErr: true, wantContains: "outside ENAIRE Spain airspace coverage"},
		{name: "new york outside coverage", lat: 40.7128, lon: -74.0060, wantErr: true, wantContains: "outside ENAIRE Spain airspace coverage"},
		{name: "london outside coverage", lat: 51.5074, lon: -0.1278, wantErr: true, wantContains: "outside ENAIRE Spain airspace coverage"},
		{name: "swapped madrid coords trigger swap hint", lat: -3.7038, lon: 40.4168, wantErr: true, wantContains: "outside ENAIRE Spain airspace coverage", wantSwapHint: true},
		{name: "swapped barcelona coords trigger swap hint", lat: 2.1734, lon: 41.3851, wantErr: true, wantContains: "outside ENAIRE Spain airspace coverage", wantSwapHint: true},
		{name: "swapped tenerife coords trigger swap hint", lat: -16.2518, lon: 28.4636, wantErr: true, wantContains: "outside ENAIRE Spain airspace coverage", wantSwapHint: true},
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
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for (%v, %v)", tt.lat, tt.lon)
				}
				var valErr *ValidationError
				if !errors.As(err, &valErr) {
					t.Fatalf("expected *ValidationError, got %T: %v", err, err)
				}
				if tt.wantContains != "" && !strings.Contains(err.Error(), tt.wantContains) {
					t.Fatalf("expected error containing %q, got %q", tt.wantContains, err.Error())
				}
				hasHint := strings.Contains(err.Error(), "did you swap --lat and --lon?")
				if tt.wantSwapHint && !hasHint {
					t.Fatalf("expected swap hint in error, got %q", err.Error())
				}
				if !tt.wantSwapHint && hasHint {
					t.Fatalf("unexpected swap hint in error: %q", err.Error())
				}
				return
			}
			if err != nil {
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

// Regression tests for M05 & L04: exact decimal range/underflow checks and base-10 integer parsing.
func TestParseStrictDecimalAndBase10Int(t *testing.T) {
	decTests := []struct {
		name    string
		raw     string
		min     int64
		max     int64
		want    float64
		wantErr bool
	}{
		{name: "valid lat", raw: "40.4168", min: -90, max: 90, want: 40.4168},
		{name: "valid negative lon", raw: "-3.7038", min: -180, max: 180, want: -3.7038},
		{name: "valid submeter radius", raw: "0.4", min: 0, max: 100000, want: 0.4},
		{name: "valid scientific in range", raw: "1e3", min: 0, max: 100000, want: 1000},
		{name: "valid exact max 90", raw: "90", min: -90, max: 90, want: 90},
		{name: "valid exact negative zero", raw: "-0.0", min: 0, max: 100000, want: 0},
		{name: "M05 lat slightly above 90 rejected", raw: "90.000000000000001", min: -90, max: 90, wantErr: true},
		{name: "M05 lon slightly above 180 rejected", raw: "180.000000000000001", min: -180, max: 180, wantErr: true},
		{name: "M05 radius slightly above 100000 rejected", raw: "100000.000000000001", min: 0, max: 100000, wantErr: true},
		{name: "M05 negative underflow radius rejected", raw: "-1e-999", min: 0, max: 100000, wantErr: true},
		{name: "M05 positive underflow lat rejected", raw: "1e-4000", min: -90, max: 90, wantErr: true},
		{name: "L04 hex float rejected", raw: "0x1.4p5", min: -90, max: 90, wantErr: true},
		{name: "L04 underscore rejected", raw: "9_0", min: -90, max: 90, wantErr: true},
		{name: "L04 leading zero rejected", raw: "010", min: 0, max: 100000, wantErr: true},
	}
	for _, tt := range decTests {
		t.Run("dec_"+tt.name, func(t *testing.T) {
			got, err := ParseStrictDecimalInRange(tt.raw, false, tt.min, tt.max, "val")
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %v", tt.raw, got)
				}
				return
			}
			if err != nil || math.Abs(got-tt.want) > 1e-9 {
				t.Fatalf("got (%v, %v), want (%v, nil)", got, err, tt.want)
			}
		})
	}

	intTests := []struct {
		name    string
		raw     string
		want    int
		wantErr bool
	}{
		{name: "zero", raw: "0", want: 0},
		{name: "fifty", raw: "50", want: 50},
		{name: "L04 octal leading zero rejected", raw: "010", wantErr: true},
		{name: "L04 hex rejected", raw: "0x10", wantErr: true},
		{name: "L04 underscore rejected", raw: "1_0", wantErr: true},
		{name: "negative rejected", raw: "-1", wantErr: true},
		{name: "above max rejected", raw: "5001", wantErr: true},
	}
	for _, tt := range intTests {
		t.Run("int_"+tt.name, func(t *testing.T) {
			got, err := ParseBase10Int(tt.raw, 0, MaxLimit, "limit")
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %d", tt.raw, got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got (%d, %v), want (%d, nil)", got, err, tt.want)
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
		{name: "L02 unicode long-s rejected", input: "LE\u017fM", wantErr: true},
		{name: "L02 unicode dotless-i rejected", input: "LEC\u0131", wantErr: true},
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

	if _, err := ValidateFIRStrict(" LECM "); err == nil {
		t.Fatalf("expected ValidateFIRStrict to reject surrounding whitespace")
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
		{name: "fractional zero exact int", token: "43.0", want: 43},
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
		{name: "underflow rejected", token: "1e-4000", wantErr: true},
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

// Regression tests for L07 (nonzero milliseconds) and M06 (HTML cleanup preserving comparisons/quoted '>').
func TestNormalizeEpochAndHTML(t *testing.T) {
	// Whole seconds stay unchanged
	ms := int64(1790834400000)
	utc, madrid := formatEpochMillis(&ms)
	if utc != "2026-10-01T06:00:00Z" || madrid != "2026-10-01T08:00:00+02:00" {
		t.Fatalf("unexpected whole-second timestamps: utc=%q madrid=%q", utc, madrid)
	}

	// L07: Nonzero milliseconds preserved in both UTC and Europe/Madrid
	msFrac := int64(1711846799123)
	utcF, madridF := formatEpochMillis(&msFrac)
	if utcF != "2024-03-31T00:59:59.123Z" || madridF != "2024-03-31T01:59:59.123+01:00" {
		t.Fatalf("L07 milliseconds lost: utc=%q madrid=%q", utcF, madridF)
	}

	// Null epoch
	utcN, madridN := formatEpochMillis(nil)
	if utcN != "" || madridN != "" {
		t.Fatalf("expected empty timestamps for nil epoch")
	}

	// M06: HTML stripping preserves literal comparisons & quoted '>' inside attributes
	htmlTests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "standard markup and entity",
			in:   `Se encuentra en una <b>Zona Geográfica</b>.<p>Contacto: <a href="https://example.com">ADIF</a> &amp; ENAIRE</p>`,
			want: `Se encuentra en una Zona Geográfica . Contacto: ADIF & ENAIRE`,
		},
		{
			name: "M06 literal less-than comparison preserved",
			in:   `Fly only if 10 < altitude < 20.`,
			want: `Fly only if 10 < altitude < 20.`,
		},
		{
			name: "M06 mixed paragraph and comparisons preserved",
			in:   `<p>Altitude < 120 m. Verify before flight.</p> Maintain > 10 m.`,
			want: `Altitude < 120 m. Verify before flight. Maintain > 10 m.`,
		},
		{
			name: "M06 quoted > in anchor attribute skipped cleanly",
			in:   `<a title="a > b" href="https://example.com">Contact</a>`,
			want: `Contact`,
		},
		{
			name: "M06 unterminated tag preserved",
			in:   `Check <notclosed safety rule`,
			want: `Check <notclosed safety rule`,
		},
	}
	for _, tt := range htmlTests {
		t.Run(tt.name, func(t *testing.T) {
			got := stripHTML(tt.in)
			if got != tt.want {
				t.Fatalf("stripHTML(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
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

// Regression test for H01: strict ArcGIS feature-set validation.
func TestArcGISContractStrictValidation(t *testing.T) {
	badPayloads := []struct {
		name string
		body string
	}{
		{name: "missing features key", body: `{"count":7}`},
		{name: "null features", body: `{"features":null}`},
		{name: "non-array features", body: `{"features":{}}`},
		{name: "case-folded Features alias", body: `{"Features":[]}`},
		{name: "duplicate features key", body: `{"features":[{"attributes":{"OBJECTID":1}}],"features":[]}`},
		{name: "features plus Features alias", body: `{"features":[{"attributes":{"OBJECTID":1}}],"Features":[]}`},
		{name: "error overridden by null", body: `{"error":{"code":500,"message":"boom"},"error":null}`},
		{name: "error null without features", body: `{"error":null}`},
		{name: "error and features together", body: `{"error":{"code":400,"message":"bad"},"features":[]}`},
		{name: "null feature element", body: `{"features":[null]}`},
		{name: "feature missing attributes", body: `{"features":[{}]}`},
		{name: "feature null attributes", body: `{"features":[{"attributes":null}]}`},
		{name: "feature missing OBJECTID", body: `{"features":[{"attributes":{"notamId":"V1/26"}}]}`},
		{name: "feature null OBJECTID", body: `{"features":[{"attributes":{"OBJECTID":null}}]}`},
		{name: "non-boolean exceededTransferLimit", body: `{"exceededTransferLimit":"yes","features":[]}`},
	}

	for _, tt := range badPayloads {
		t.Run(tt.name, func(t *testing.T) {
			_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tt.body))
			})
			_, err := client.ListNOTAMs(context.Background(), NOTAMQueryOptions{Limit: 5})
			var upErr *UpstreamError
			if !errors.As(err, &upErr) {
				t.Fatalf("expected *UpstreamError for payload %s, got %T: %v", tt.body, err, err)
			}
		})
	}

	t.Run("empty features with extra metadata stays valid", func(t *testing.T) {
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"displayFieldName":"notamId","features":[],"exceededTransferLimit":false}`))
		})
		res, err := client.ListNOTAMs(context.Background(), NOTAMQueryOptions{Limit: 5})
		if err != nil || res.Count != 0 {
			t.Fatalf("expected valid empty result, got res=%+v err=%v", res, err)
		}
	})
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
						"itemB":              1790834400000, // 2026-10-01 (future relative to 2026-06-15)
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
						"itemB":     1780313820000, // 2026-06-01 (in_window relative to 2026-06-15)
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

	if _, err := client.ListNOTAMs(context.Background(), NOTAMQueryOptions{FIR: "BAD"}); err == nil {
		t.Fatalf("expected validation error for bad FIR")
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP hits on pre-I/O validation error, got %d", hits.Load())
	}

	lat, lon, rad := 40.4168, -3.7038, 1000.0
	res, err := client.ListNOTAMs(context.Background(), NOTAMQueryOptions{
		Spatial: &SpatialQuery{Lat: lat, Lon: lon, RadiusMeters: rad},
		FIR:     "lecm",
		Limit:   10,
	})
	if err != nil {
		t.Fatalf("ListNOTAMs failed: %v", err)
	}
	if res.Count != 1 || res.TotalMatching == nil || *res.TotalMatching != 1 {
		t.Fatalf("expected 1 LECM NOTAM with exact TotalMatching=1, got %+v", res)
	}
	if res.NOTAMs[0].NotamID != "V27836/26" || res.NOTAMs[0].TemporalStatus != "in_window" {
		t.Fatalf("unexpected NOTAM: %+v", res.NOTAMs[0])
	}
}

// Regression test for H04: deterministic resultOffset pagination finds matches on later pages
// and partial scans omit total_matching instead of falsely reporting 0 of 0.
func TestClientPaginationAndPartialCounts(t *testing.T) {
	t.Run("H04 paginated infra search finds match on page 2", func(t *testing.T) {
		var pagesSeen atomic.Int32
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			pagesSeen.Add(1)
			off, _ := strconv.Atoi(r.URL.Query().Get("resultOffset"))
			if off == 0 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"exceededTransferLimit": true,
					"features": []map[string]any{
						{"attributes": map[string]any{"OBJECTID": 1, "identifier": "INF0001", "type_code": "ADIF"}},
						{"attributes": map[string]any{"OBJECTID": 2, "identifier": "INF0002", "type_code": "ADIF"}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"exceededTransferLimit": false,
				"features": []map[string]any{
					{"attributes": map[string]any{"OBJECTID": 14144, "identifier": "INF0824", "type_code": "Banco_España", "type": "REQ_AUTHORIZATION", "lower": 0, "upper": 95, "lowerReference": "AGL", "upperReference": "AGL"}},
				},
			})
		})

		res, err := client.ListInfra(context.Background(), InfraQueryOptions{Search: "INF0824", Limit: 50})
		if err != nil {
			t.Fatalf("ListInfra failed: %v", err)
		}
		if pagesSeen.Load() != 2 {
			t.Fatalf("expected 2 pages fetched, got %d", pagesSeen.Load())
		}
		if res.PartialScan || res.Count != 1 || res.TotalMatching == nil || *res.TotalMatching != 1 {
			t.Fatalf("expected complete scan finding INF0824, got %+v", res)
		}
		if res.InfraZones[0].ObjectID != 14144 {
			t.Fatalf("expected OBJECTID 14144, got %d", res.InfraZones[0].ObjectID)
		}
	})

	t.Run("H04 unfiltered limit=1 with exceededTransferLimit omits total_matching", func(t *testing.T) {
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"exceededTransferLimit": true,
				"features": []map[string]any{
					{"attributes": map[string]any{"OBJECTID": 1, "notamId": "V1/26", "fir": "LECM"}},
				},
			})
		})
		res, err := client.ListNOTAMs(context.Background(), NOTAMQueryOptions{Limit: 1})
		if err != nil {
			t.Fatalf("ListNOTAMs failed: %v", err)
		}
		if !res.PartialScan || !res.ExceededTransferLimit || res.TotalMatching != nil || res.ObservedMatching != 1 {
			t.Fatalf("expected partial_scan=true and TotalMatching=nil, got %+v", res)
		}
	})
}

// Regression tests for H02 (future/advisory NOTAMs), H03 (incomplete checks -> null has_restrictions),
// M01 (sibling cancel cause), and PR #351 review fixes (aerodrome/EAC_FIZ layers, partial coverage null, avisos warning).
func TestClientCheckLocation(t *testing.T) {
	t.Run("with restrictions and urban notice", func(t *testing.T) {
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case LayerNOTAMs, LayerAvisos, LayerAerodromos, LayerEACFIZ:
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
		if res.HasRestrictions == nil || !*res.HasRestrictions {
			t.Fatalf("expected has_restrictions=true: %+v", res)
		}
		if res.CheckStatus != "restrictions_found_partial" {
			t.Fatalf("expected check_status=restrictions_found_partial, got %q", res.CheckStatus)
		}
		if res.UrbanNoticeApplicable == nil || !*res.UrbanNoticeApplicable {
			t.Fatalf("expected urban_notice_applicable=true")
		}
		if len(res.QueriedLayers) != 7 || len(res.OmittedLayers) == 0 {
			t.Fatalf("expected 7 queried layers and non-empty omitted layers, got queried=%v omitted=%v", res.QueriedLayers, res.OmittedLayers)
		}
		for _, omitted := range res.OmittedLayers {
			if omitted == "aerodromes_ctr_atz" {
				t.Fatalf("aerodromes_ctr_atz must be removed from omitted_layers now that ZG_Aerodromos and ZG_EAC_FIZ are queried")
			}
		}
	})

	t.Run("aerodrome zone match sets has_restrictions=true even when restricted_zones is empty", func(t *testing.T) {
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == LayerAerodromos {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"features": []map[string]any{
						{"attributes": map[string]any{"OBJECTID": 701, "IDENT_TXT": "LEMD", "NAME_TXT": "ADOLFO SUAREZ MADRID-BARAJAS", "TYPE_CODE": "AERODROMO", "WORKHR_CODE": "H24"}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"features": []any{}})
		})

		res, err := client.CheckLocation(context.Background(), 40.4722, -3.5608, 0)
		if err != nil {
			t.Fatalf("CheckLocation failed: %v", err)
		}
		if res.HasRestrictions == nil || !*res.HasRestrictions {
			t.Fatalf("expected has_restrictions=true on aerodrome match, got %+v", res)
		}
		if res.CheckStatus != "restrictions_found" {
			t.Fatalf("expected check_status=restrictions_found, got %q", res.CheckStatus)
		}
		if res.Counts.AerodromeZones != 1 || len(res.AerodromeZones) != 1 || res.AerodromeZones[0].Ident != "LEMD" {
			t.Fatalf("expected 1 LEMD aerodrome zone, got counts=%+v zones=%+v", res.Counts, res.AerodromeZones)
		}
	})

	t.Run("eac_fiz zone match sets has_restrictions=true", func(t *testing.T) {
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == LayerEACFIZ {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"features": []map[string]any{
						{"attributes": map[string]any{"OBJECTID": 801, "IDENT_TXT": "CTR_LEMD", "NAME_TXT": "MADRID CTR", "TYPE_CODE": "CTR", "WORKHR_CODE": "H24"}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"features": []any{}})
		})

		res, err := client.CheckLocation(context.Background(), 40.4722, -3.5608, 0)
		if err != nil {
			t.Fatalf("CheckLocation failed: %v", err)
		}
		if res.HasRestrictions == nil || !*res.HasRestrictions {
			t.Fatalf("expected has_restrictions=true on EAC/FIZ match, got %+v", res)
		}
		if res.Counts.EACFIZZones != 1 || len(res.EACFIZZones) != 1 || res.EACFIZZones[0].Ident != "CTR_LEMD" {
			t.Fatalf("expected 1 CTR_LEMD EAC/FIZ zone, got counts=%+v zones=%+v", res.Counts, res.EACFIZZones)
		}
	})

	t.Run("zero matches with omitted layers emits explicit JSON null has_restrictions and partial coverage status", func(t *testing.T) {
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"features": []any{}})
		})

		res, err := client.CheckLocation(context.Background(), 40.0, -4.0, 0)
		if err != nil {
			t.Fatalf("CheckLocation failed: %v", err)
		}
		if res.HasRestrictions != nil {
			t.Fatalf("must never return has_restrictions=false while omitted_layers is non-empty, got %v", *res.HasRestrictions)
		}
		if res.CheckStatus != "no_matches_in_queried_layers_partial_coverage" {
			t.Fatalf("expected check_status=no_matches_in_queried_layers_partial_coverage, got %q", res.CheckStatus)
		}
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("json.Marshal failed: %v", err)
		}
		if !strings.Contains(string(raw), `"has_restrictions":null`) {
			t.Fatalf("expected explicit null has_restrictions in JSON, got %s", string(raw))
		}
		foundPartialWarn := false
		for _, w := range res.Warnings {
			if strings.Contains(strings.ToLower(w), "omitted") || strings.Contains(strings.ToLower(w), "partial") {
				foundPartialWarn = true
			}
		}
		if !foundPartialWarn {
			t.Fatalf("expected warning explaining partial coverage / omitted layers, got %v", res.Warnings)
		}
	})

	t.Run("avisos only yields null has_restrictions and explicit aviso inspection warning", func(t *testing.T) {
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == LayerAvisos {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"features": []map[string]any{
						{"attributes": map[string]any{"OBJECTID": 91, "IDENT_TXT": "AV01", "NAME_TXT": "PROHIBIDO VFR ZONA", "TYPE_CODE": "PROHIBIDO VFR"}},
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
		if res.HasRestrictions != nil {
			t.Fatalf("expected has_restrictions=nil for avisos-only with omitted layers, got %v", *res.HasRestrictions)
		}
		if res.CheckStatus != "notices_or_future_only_partial_coverage" {
			t.Fatalf("expected check_status=notices_or_future_only_partial_coverage, got %q", res.CheckStatus)
		}
		foundAvisoWarn := false
		for _, w := range res.Warnings {
			if strings.Contains(strings.ToLower(w), "aviso") && strings.Contains(strings.ToLower(w), "has_restrictions") {
				foundAvisoWarn = true
			}
		}
		if !foundAvisoWarn {
			t.Fatalf("expected explicit warning highlighting avisos do not flip has_restrictions, got %v", res.Warnings)
		}
	})

	t.Run("H02 future-only NOTAM does not set has_restrictions=true or false under partial coverage", func(t *testing.T) {
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == LayerNOTAMs {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"features": []map[string]any{
						{
							"attributes": map[string]any{
								"OBJECTID": 55,
								"notamId":  "V99999/30",
								"fir":      "LECM",
								"itemB":    1893456000000, // 2030-01-01T00:00:00Z
								"itemC":    1896134400000,
								"itemD":    "WED FRI 1030-1400",
								"itemE":    "FUTURE EXERCISE",
							},
						},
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
		if res.HasRestrictions != nil {
			t.Fatalf("H02+partial coverage: future-only NOTAM must yield nil has_restrictions (neither true nor false), got %v", *res.HasRestrictions)
		}
		if res.CheckStatus != "notices_or_future_only_partial_coverage" || res.Counts.NOTAMsFuture != 1 {
			t.Fatalf("expected notices_or_future_only_partial_coverage with 1 future NOTAM: %+v", res)
		}
		if res.NOTAMs[0].TemporalStatus != "future" {
			t.Fatalf("expected temporal_status=future, got %q", res.NOTAMs[0].TemporalStatus)
		}
	})

	t.Run("H03 empty truncated aerodrome or restricted layer yields null has_restrictions and radius-0 honest warning", func(t *testing.T) {
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == LayerRestrictedZones || r.URL.Path == LayerAerodromos || r.URL.Path == LayerEACFIZ || r.URL.Path == LayerUrban {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"exceededTransferLimit": true,
					"features":              []any{},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"features": []any{}})
		})

		res, err := client.CheckLocation(context.Background(), 40.0, -4.0, 0)
		if err != nil {
			t.Fatalf("CheckLocation failed: %v", err)
		}
		if res.HasRestrictions != nil {
			t.Fatalf("H03: expected nil (unknown) has_restrictions on incomplete check, got %v", *res.HasRestrictions)
		}
		if res.UrbanNoticeApplicable != nil {
			t.Fatalf("H03: expected nil (unknown) urban_notice_applicable on incomplete urban layer, got %v", *res.UrbanNoticeApplicable)
		}
		if res.CheckStatus != "incomplete" {
			t.Fatalf("expected check_status=incomplete, got %q", res.CheckStatus)
		}
		truncJoined := strings.Join(res.TruncatedLayers, ",")
		if !strings.Contains(truncJoined, "aerodrome_zones") || !strings.Contains(truncJoined, "eac_fiz_zones") {
			t.Fatalf("expected aerodrome_zones and eac_fiz_zones in truncated_layers, got %v", res.TruncatedLayers)
		}
		for _, w := range res.Warnings {
			if strings.Contains(strings.ToLower(w), "reduc") {
				t.Fatalf("H03: warning at radius 0 must not tell user to reduce radius: %q", w)
			}
		}
	})

	t.Run("out-of-coverage swapped coords fail pre-IO with zero HTTP hits", func(t *testing.T) {
		var hits atomic.Int32
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"features": []any{}})
		})
		_, err := client.CheckLocation(context.Background(), -3.7038, 40.4168, 0)
		var valErr *ValidationError
		if !errors.As(err, &valErr) {
			t.Fatalf("expected *ValidationError for swapped coords, got %T: %v", err, err)
		}
		if !strings.Contains(err.Error(), "did you swap --lat and --lon?") {
			t.Fatalf("expected swap hint, got %q", err.Error())
		}
		if hits.Load() != 0 {
			t.Fatalf("expected 0 HTTP hits on out-of-coverage coords, got %d", hits.Load())
		}
	})

	t.Run("M01 later layer 429 with Retry-After is not masked by sibling cancellation", func(t *testing.T) {
		_, client := newMockENAIREServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == LayerUrban {
				time.Sleep(30 * time.Millisecond)
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			select {
			case <-time.After(300 * time.Millisecond):
				_ = json.NewEncoder(w).Encode(map[string]any{"features": []any{}})
			case <-r.Context().Done():
			}
		})

		_, err := client.CheckLocation(context.Background(), 40.4168, -3.7038, 1000)
		var upErr *UpstreamError
		if !errors.As(err, &upErr) {
			t.Fatalf("M01: expected *UpstreamError (429), got %T: %v", err, err)
		}
		if !upErr.Blocked || upErr.StatusCode != 429 || upErr.RetryAfter != "60" {
			t.Fatalf("M01: lost 429/Retry-After details: %+v", upErr)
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

func TestLive(t *testing.T) {
	if os.Getenv("ENAIRE_DRONES_LIVE") != "1" {
		t.Skip("set ENAIRE_DRONES_LIVE=1 to run live ENAIRE Drones API tests")
	}
	client := NewClient()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	t.Run("madrid barajas aerodrome check exact point", func(t *testing.T) {
		res, err := client.CheckLocation(ctx, 40.4722, -3.5608, 0)
		if err != nil {
			t.Fatalf("live Barajas CheckLocation failed: %v", err)
		}
		t.Logf("Barajas 0m: status=%s has_restrictions=%v restricted=%d aerodromes=%d eac_fiz=%d infra=%d notams=%d avisos=%d urban=%d",
			res.CheckStatus, res.HasRestrictions != nil && *res.HasRestrictions,
			res.Counts.RestrictedZones, res.Counts.AerodromeZones, res.Counts.EACFIZZones,
			res.Counts.InfrastructureZones, res.Counts.NOTAMs, res.Counts.Avisos, res.Counts.UrbanNotices)
		if res.HasRestrictions == nil || !*res.HasRestrictions {
			t.Fatalf("expected Barajas (40.4722, -3.5608) to report has_restrictions=true")
		}
		if res.Counts.AerodromeZones == 0 {
			t.Fatalf("expected Barajas (40.4722, -3.5608) to intersect ZG_Aeródromos (layer 6)")
		}
	})

	t.Run("madrid center check 1000m", func(t *testing.T) {
		res, err := client.CheckLocation(ctx, 40.4168, -3.7038, 1000)
		if err != nil {
			t.Fatalf("live CheckLocation failed: %v", err)
		}
		t.Logf("Madrid 1km: status=%s has_restrictions=%v zones=%d aerodromes=%d eac_fiz=%d infra=%d notams=%d avisos=%d urban=%d",
			res.CheckStatus, res.HasRestrictions != nil && *res.HasRestrictions,
			res.Counts.RestrictedZones, res.Counts.AerodromeZones, res.Counts.EACFIZZones,
			res.Counts.InfrastructureZones, res.Counts.NOTAMs, res.Counts.Avisos, res.Counts.UrbanNotices)
		if res.HasRestrictions == nil || !*res.HasRestrictions || res.Counts.RestrictedZones == 0 {
			t.Fatalf("expected Madrid center 1km to intersect restricted zones (e.g. LER163)")
		}
		if res.Counts.UrbanNotices == 0 {
			t.Fatalf("expected FIR MADRID urban notice")
		}
	})

	t.Run("list published NOTAMs limit 3", func(t *testing.T) {
		res, err := client.ListNOTAMs(ctx, NOTAMQueryOptions{Limit: 3})
		if err != nil {
			t.Fatalf("live ListNOTAMs failed: %v", err)
		}
		if res.Count != len(res.NOTAMs) {
			t.Fatalf("count mismatch: Count=%d len=%d", res.Count, len(res.NOTAMs))
		}
		if len(res.NOTAMs) == 0 {
			t.Fatalf("expected at least 1 published NOTAM")
		}
		t.Logf("NOTAMs returned=%d partial=%v first=%s status=%s", res.Count, res.PartialScan, res.NOTAMs[0].NotamID, res.NOTAMs[0].TemporalStatus)
	})

	t.Run("list avisos limit 3", func(t *testing.T) {
		res, err := client.ListAvisos(ctx, AvisoQueryOptions{Limit: 3})
		if err != nil {
			t.Fatalf("live ListAvisos failed: %v", err)
		}
		if res.Count != len(res.Avisos) || len(res.Avisos) == 0 {
			t.Fatalf("expected at least 1 aviso, got count=%d len=%d", res.Count, len(res.Avisos))
		}
		t.Logf("Avisos returned=%d", res.Count)
	})

	t.Run("list restricted zones limit 3", func(t *testing.T) {
		res, err := client.ListZones(ctx, ZoneQueryOptions{Limit: 3})
		if err != nil {
			t.Fatalf("live ListZones failed: %v", err)
		}
		if res.Count != len(res.Zones) || len(res.Zones) == 0 {
			t.Fatalf("expected at least 1 restricted zone, got count=%d len=%d", res.Count, len(res.Zones))
		}
		t.Logf("Zones returned=%d", res.Count)
	})

	t.Run("list infra national search INF0824 finds object 14144", func(t *testing.T) {
		res, err := client.ListInfra(ctx, InfraQueryOptions{Search: "INF0824", Limit: 10})
		if err != nil {
			t.Fatalf("live ListInfra INF0824 failed: %v", err)
		}
		t.Logf("Infra INF0824: count=%d partial=%v", res.Count, res.PartialScan)
		found14144 := false
		for _, z := range res.InfraZones {
			if z.ObjectID == 14144 {
				found14144 = true
			}
		}
		if !found14144 {
			t.Fatalf("H04 live regression: expected national search INF0824 to find OBJECTID 14144, got %+v", res.InfraZones)
		}
	})
}
