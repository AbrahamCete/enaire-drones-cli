package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AbrahamCete/enaire-drones-cli/internal/enaire"
)

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

type blockingWriter struct {
	block <-chan struct{}
}

func (b blockingWriter) Write(p []byte) (int, error) {
	<-b.block
	return len(p), nil
}

func newTestApp(t *testing.T, handler http.HandlerFunc) (*App, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client := enaire.NewClient(
		enaire.WithBaseURL(srv.URL),
		enaire.WithRetryDelay(0),
		enaire.WithNowFunc(func() time.Time { return time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC) }),
	)
	var out, errBuf bytes.Buffer
	app := &App{
		Version: "v0.1.0-test",
		Client:  client,
		Stdin:   strings.NewReader(""),
		Stdout:  &out,
		Stderr:  &errBuf,
	}
	return app, &out, &errBuf
}

func TestEffectiveHumanFlag(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "default false", args: []string{"check", "--lat", "40"}, want: false},
		{name: "bare --human", args: []string{"--human"}, want: true},
		{name: "overridden false", args: []string{"--human", "--human=false"}, want: false},
		{name: "after double dash ignored", args: []string{"--", "--human"}, want: false},
		{name: "single dash true", args: []string{"-human=true"}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := EffectiveHumanFlag(tt.args); got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAppHelpAndVersion(t *testing.T) {
	app, out, errBuf := newTestApp(t, func(w http.ResponseWriter, r *http.Request) {})

	t.Run("no args prints usage", func(t *testing.T) {
		out.Reset()
		errBuf.Reset()
		if code := app.Run(context.Background(), nil); code != ExitOK {
			t.Fatalf("got exit %d, want 0", code)
		}
		if !strings.Contains(out.String(), "enaire-drones") {
			t.Fatalf("unexpected usage: %s", out.String())
		}
	})

	t.Run("L10 help help exits 0", func(t *testing.T) {
		out.Reset()
		errBuf.Reset()
		if code := app.Run(context.Background(), []string{"help", "help"}); code != ExitOK {
			t.Fatalf("L10: help help got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "enaire-drones help") {
			t.Fatalf("unexpected help help output: %s", out.String())
		}
	})

	t.Run("help topic valid", func(t *testing.T) {
		out.Reset()
		errBuf.Reset()
		if code := app.Run(context.Background(), []string{"help", "check"}); code != ExitOK {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "--lat") {
			t.Fatalf("expected --lat in check help: %s", out.String())
		}
	})

	t.Run("help topic invalid", func(t *testing.T) {
		out.Reset()
		errBuf.Reset()
		if code := app.Run(context.Background(), []string{"help", "nonexistent"}); code != ExitUsage {
			t.Fatalf("got exit %d, want 2", code)
		}
	})

	t.Run("version json and human", func(t *testing.T) {
		out.Reset()
		errBuf.Reset()
		if code := app.Run(context.Background(), []string{"version"}); code != ExitOK {
			t.Fatalf("got exit %d, want 0", code)
		}
		var v map[string]string
		if err := json.Unmarshal(out.Bytes(), &v); err != nil || v["version"] != "v0.1.0-test" {
			t.Fatalf("unexpected version JSON: %s (%v)", out.String(), err)
		}

		out.Reset()
		if code := app.Run(context.Background(), []string{"version", "--human"}); code != ExitOK {
			t.Fatalf("got exit %d, want 0", code)
		}
		if !strings.Contains(out.String(), "v0.1.0-test") {
			t.Fatalf("unexpected human version: %s", out.String())
		}
	})

	t.Run("mcp rejects unexpected args", func(t *testing.T) {
		out.Reset()
		errBuf.Reset()
		if code := app.Run(context.Background(), []string{"mcp", "extra"}); code != ExitUsage {
			t.Fatalf("got exit %d, want 2", code)
		}
	})

	t.Run("stdout write error returns ExitUpstream", func(t *testing.T) {
		app.Stdout = errWriter{}
		errBuf.Reset()
		if code := app.Run(context.Background(), []string{"version"}); code != ExitUpstream {
			t.Fatalf("got exit %d, want 1", code)
		}
	})

	t.Run("M08 canceled context unblocks stalled stdout write promptly", func(t *testing.T) {
		block := make(chan struct{})
		defer close(block)
		app.Stdout = blockingWriter{block: block}
		errBuf.Reset()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan int, 1)
		go func() {
			done <- app.Run(ctx, []string{"version"})
		}()
		time.Sleep(30 * time.Millisecond)
		cancel()
		select {
		case code := <-done:
			if code != ExitUpstream {
				t.Fatalf("expected ExitUpstream on canceled write, got %d", code)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatalf("M08: App.Run hung on blocked stdout write after context cancellation")
		}
	})
}

func TestAppCheckCommand(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case enaire.LayerRestrictedZones:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"features": []map[string]any{
					{
						"attributes": map[string]any{
							"OBJECTID":    3505,
							"IDENT_TXT":   "LER163",
							"NAME_TXT":    "PALACIO \x1b[31mREAL\x1b[0m \u202eSPOOF\x7f",
							"TYPE_CODE":   "R-Restringida",
							"WORKHR_CODE": "H24",
							"NIVEL_INF":   "4000ft ALT",
							"NIVEL_SUP":   "UNL",
						},
					},
				},
			})
		case enaire.LayerAerodromos:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"features": []map[string]any{
					{
						"attributes": map[string]any{
							"OBJECTID":    701,
							"IDENT_TXT":   "LEMD",
							"NAME_TXT":    "MADRID-BARAJAS",
							"TYPE_CODE":   "AERODROMO",
							"WORKHR_CODE": "H24",
						},
					},
				},
			})
		case enaire.LayerEACFIZ:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"features": []map[string]any{
					{
						"attributes": map[string]any{
							"OBJECTID":    801,
							"IDENT_TXT":   "CTR_LEMD",
							"NAME_TXT":    "MADRID CTR",
							"TYPE_CODE":   "CTR",
							"WORKHR_CODE": "H24",
						},
					},
				},
			})
		case enaire.LayerAvisos:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"features": []map[string]any{
					{
						"attributes": map[string]any{
							"OBJECTID":  901,
							"IDENT_TXT": "AV01",
							"NAME_TXT":  "PROHIBIDO VFR ZONA",
							"TYPE_CODE": "PROHIBIDO VFR",
						},
					},
				},
			})
		case enaire.LayerUrban:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"features": []map[string]any{
					{"attributes": map[string]any{"OBJECTID": 4, "NAME_TXT": "FIR MADRID", "TYPE_CODE": "MINT", "TIPO": "entorno urbano"}},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"features": []any{}})
		}
	}

	t.Run("negative lon without equals and L13 JSON display-control escaping", func(t *testing.T) {
		app, out, errBuf := newTestApp(t, handler)
		code := app.Run(context.Background(), []string{"check", "--lat", "40.4168", "--lon", "-3.7038", "--radius", "1000"})
		if code != ExitOK {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		// L13: Raw JSON stdout escapes BiDi/DEL while decoded JSON stays identical!
		rawOut := out.String()
		if strings.ContainsRune(rawOut, '\u202e') || strings.ContainsRune(rawOut, '\x7f') {
			t.Fatalf("L13: display control rune leaked literally into JSON stdout: %q", rawOut)
		}
		var res enaire.LocationCheckResult
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, rawOut)
		}
		if res.HasRestrictions == nil || !*res.HasRestrictions || res.Counts.RestrictedZones != 1 || res.Longitude != -3.7038 {
			t.Fatalf("unexpected check result: %+v", res)
		}
		if !strings.ContainsRune(res.RestrictedZones[0].Name, '\u202e') {
			t.Fatalf("L13: decoded JSON string should preserve original value, got %q", res.RestrictedZones[0].Name)
		}

		// L08: sub-meter radius printed accurately as 0.4m, not 0m
		out.Reset()
		errBuf.Reset()
		code = app.Run(context.Background(), []string{"check", "--lat=40.4168", "--lon=-3.7038", "--radius=0.4", "--human"})
		if code != ExitOK {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		humanOut := out.String()
		if strings.Contains(humanOut, "\x1b[") || strings.ContainsRune(humanOut, '\u202e') {
			t.Fatalf("ANSI or BiDi leaked into --human output: %q", humanOut)
		}
		if !strings.Contains(humanOut, "radius 0.4m") {
			t.Fatalf("L08: expected 'radius 0.4m' in human output, got: %s", humanOut)
		}
		if !strings.Contains(humanOut, "LER163") || !strings.Contains(humanOut, "PALACIO REAL SPOOF") {
			t.Fatalf("expected sanitized zone in human output: %s", humanOut)
		}
		if !strings.Contains(humanOut, "Aerodrome Zones") || !strings.Contains(humanOut, "LEMD") {
			t.Fatalf("expected Aerodrome Zones section in human output: %s", humanOut)
		}
		if !strings.Contains(humanOut, "EAC/FIZ") || !strings.Contains(humanOut, "CTR_LEMD") {
			t.Fatalf("expected EAC/FIZ section in human output: %s", humanOut)
		}
		if !strings.Contains(humanOut, "PROHIBIDO VFR") || !strings.Contains(strings.ToLower(humanOut), "do not set has_restrictions") {
			t.Fatalf("expected highlighted avisos warning in human output: %s", humanOut)
		}
	})

	t.Run("zero matches with omitted layers emits explicit null JSON and partial coverage human text", func(t *testing.T) {
		emptyHandler := func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"features": []any{}})
		}
		app, out, errBuf := newTestApp(t, emptyHandler)
		if code := app.Run(context.Background(), []string{"check", "--lat", "40.0", "--lon", "-4.0"}); code != ExitOK {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(out.String(), `"has_restrictions": null`) {
			t.Fatalf("expected explicit null has_restrictions in JSON output:\n%s", out.String())
		}
		if !strings.Contains(out.String(), `"no_matches_in_queried_layers_partial_coverage"`) {
			t.Fatalf("expected partial coverage check_status in JSON output:\n%s", out.String())
		}

		out.Reset()
		errBuf.Reset()
		if code := app.Run(context.Background(), []string{"check", "--lat", "40.0", "--lon", "-4.0", "--human"}); code != ExitOK {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "unknown (partial coverage") {
			t.Fatalf("expected partial coverage status in human output:\n%s", out.String())
		}
	})

	t.Run("out-of-coverage swapped coordinates return exit 2 with swap hint", func(t *testing.T) {
		app, _, errBuf := newTestApp(t, handler)
		code := app.Run(context.Background(), []string{"check", "--lat", "-3.7038", "--lon", "40.4168"})
		if code != ExitUsage {
			t.Fatalf("expected exit %d for swapped coords, got %d (stderr=%s)", ExitUsage, code, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "outside ENAIRE Spain airspace coverage") || !strings.Contains(errBuf.String(), "did you swap --lat and --lon?") {
			t.Fatalf("expected Spain coverage and swap hint in stderr: %s", errBuf.String())
		}
	})

	t.Run("M05 L03 L04 invalid check arguments return exit 2", func(t *testing.T) {
		badCases := [][]string{
			{"check"},
			{"check", "--lat", "40.4168"},
			{"check", "--lon", "-3.7038"},
			{"check", "--lat", "95", "--lon", "-3.7"},
			{"check", "--lat", "90.000000000000001", "--lon", "-3.7"},
			{"check", "--lat", "40", "--lon", "-3.7", "--radius", "-1e-999"},
			{"check", "--lat", "0x1.4p5", "--lon", "-3.7"},
			{"check", "--lat", "9_0", "--lon", "-3.7"},
			{"check", "--lat=", "--lat", "41", "--lon", "-3.7"},
			{"check", "--lat", "", "--lat", "41", "--lon", "-3.7"},
			{"check", "--lat", "NaN", "--lon", "-3.7"},
			{"check", "--lat", "40", "--lon", "--human"},
			{"check", "--lat", "40", "--lon", "-3.7", "--timeout", "0s"},
			{"check", "--lat", "40", "--lon", "-3.7", "extra"},
		}
		for _, args := range badCases {
			app, _, errBuf := newTestApp(t, handler)
			if code := app.Run(context.Background(), args); code != ExitUsage {
				t.Fatalf("args %v: got exit %d, want 2 (stderr=%s)", args, code, errBuf.String())
			}
		}
	})
}

func TestAppListCommands(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case enaire.LayerNOTAMs:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"features": []map[string]any{
					{
						"attributes": map[string]any{
							"OBJECTID":           1,
							"notamId":            "V59700/26",
							"fir":                "LECM",
							"itemB":              1825237800000, // 2027-11-03 (future)
							"itemC":              1827916200000,
							"itemD":              "WED FRI 1030-1400",
							"itemE":              "FUTURE UAS EXERCISE",
							"FLYING_LEVELS_DESC": "SFC / 120M AGL",
						},
					},
				},
			})
		case enaire.LayerAvisos:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"features": []map[string]any{
					{"attributes": map[string]any{"OBJECTID": 2, "IDENT_TXT": "Alalpardo", "TYPE_CODE": "COATS", "REMARKS_TXT": "Aviso prueba"}},
				},
			})
		case enaire.LayerRestrictedZones:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"features": []map[string]any{
					{"attributes": map[string]any{"OBJECTID": 3, "IDENT_TXT": "LER163", "NAME_TXT": "PALACIO REAL", "TYPE_CODE": "R-Restringida", "WORKHR_CODE": "H24", "NIVEL_INF": "4000ft ALT", "NIVEL_SUP": "UNL"}},
				},
			})
		case enaire.LayerInfra:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"exceededTransferLimit": true,
				"features": []map[string]any{
					{"attributes": map[string]any{"OBJECTID": 4, "identifier": "INF0224", "type": "CONDITIONAL", "type_code": "ADIF", "lower": 0, "upper": 120, "lowerReference": "AGL", "upperReference": "AGL"}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}

	t.Run("H02 notams --human labels Published and prints start/end/schedule", func(t *testing.T) {
		app, out, errBuf := newTestApp(t, handler)
		if code := app.Run(context.Background(), []string{"notams", "--fir", "LECM", "--human"}); code != ExitOK {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		txt := out.String()
		if strings.Contains(txt, "Active UAS NOTAMs") {
			t.Fatalf("H02: must not call future NOTAMs Active: %s", txt)
		}
		if !strings.Contains(txt, "Published UAS NOTAMs") || !strings.Contains(txt, "future") || !strings.Contains(txt, "WED FRI") {
			t.Fatalf("H02: expected Published header, future status, and itemD schedule: %s", txt)
		}
	})

	t.Run("H04 partial infra empty search does not falsely say no zones match", func(t *testing.T) {
		app, out, errBuf := newTestApp(t, handler)
		if code := app.Run(context.Background(), []string{"infra", "--search", "NONEXISTENT", "--human"}); code != ExitOK {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		txt := out.String()
		if strings.Contains(txt, "No infrastructure zones match the current filters.") {
			t.Fatalf("H04: partial scan must not emit global no-match claim: %s", txt)
		}
		if !strings.Contains(txt, "partial") {
			t.Fatalf("H04: expected partial-page diagnostic: %s", txt)
		}
	})

	okCases := [][]string{
		{"notams", "--fir", "LECM", "--limit", "5"},
		{"avisos", "--search", "alalpardo"},
		{"avisos", "--human"},
		{"zonas", "--type", "R-Restringida"},
		{"zonas", "--human"},
		{"infra", "--lat", "40.4168", "--lon", "-3.7038", "--radius", "500"},
		{"infra", "--human"},
	}
	for _, args := range okCases {
		app, out, errBuf := newTestApp(t, handler)
		if code := app.Run(context.Background(), args); code != ExitOK {
			t.Fatalf("args %v: got exit %d, want 0; stderr=%s", args, code, errBuf.String())
		}
		if out.Len() == 0 {
			t.Fatalf("args %v: expected non-empty stdout", args)
		}
	}

	// L03, L04, L02, M05 regressions on list commands
	badListArgs := [][]string{
		{"notams", "--lat", "40.4"},
		{"avisos", "--lon", "-3.7"},
		{"zonas", "--radius", "500"},
		{"infra", "--limit", "-1"},
		{"notams", "--limit", "010"},
		{"notams", "--limit", "0x10"},
		{"notams", "--fir=", "--fir=LECM"},
		{"notams", "--search=", "--search=ABC"},
		{"notams", "--fir", "LE\u017fM"},
		{"notams", "--lat", "40", "--lon", "-3", "--radius", "-1e-999"},
	}
	for _, args := range badListArgs {
		app, _, errBuf := newTestApp(t, handler)
		if code := app.Run(context.Background(), args); code != ExitUsage {
			t.Fatalf("args %v: got exit %d, want 2 (stderr=%s)", args, code, errBuf.String())
		}
	}
}

func TestErrorClassificationAndEscaping(t *testing.T) {
	var buf bytes.Buffer
	code := WriteError(&buf, false, &enaire.ValidationError{Message: "bad \u202e\x7f input"})
	if code != ExitUsage {
		t.Fatalf("got %d, want %d", code, ExitUsage)
	}
	if strings.ContainsRune(buf.String(), '\u202e') || strings.ContainsRune(buf.String(), '\x7f') {
		t.Fatalf("control chars not escaped in JSON stderr: %q", buf.String())
	}

	buf.Reset()
	if code := WriteError(&buf, false, &enaire.NotFoundError{Message: "missing"}); code != ExitNotFound {
		t.Fatalf("got %d, want %d", code, ExitNotFound)
	}

	buf.Reset()
	if code := WriteError(&buf, false, &enaire.UpstreamError{StatusCode: 429, Blocked: true, RetryAfter: "30"}); code != ExitUpstream {
		t.Fatalf("got %d, want %d", code, ExitUpstream)
	}
	if !strings.Contains(buf.String(), `"rate_limited"`) {
		t.Fatalf("expected rate_limited code: %s", buf.String())
	}
}
