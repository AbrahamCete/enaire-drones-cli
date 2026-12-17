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
							"NAME_TXT":    "PALACIO \x1b[31mREAL\x1b[0m \u202eSPOOF",
							"TYPE_CODE":   "R-Restringida",
							"WORKHR_CODE": "H24",
							"NIVEL_INF":   "4000ft ALT",
							"NIVEL_SUP":   "UNL",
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

	t.Run("negative lon without equals works in json and human", func(t *testing.T) {
		app, out, errBuf := newTestApp(t, handler)
		code := app.Run(context.Background(), []string{"check", "--lat", "40.4168", "--lon", "-3.7038", "--radius", "1000"})
		if code != ExitOK {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		var res enaire.LocationCheckResult
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, out.String())
		}
		if !res.HasRestrictions || res.Counts.RestrictedZones != 1 || res.Longitude != -3.7038 {
			t.Fatalf("unexpected check result: %+v", res)
		}

		out.Reset()
		errBuf.Reset()
		code = app.Run(context.Background(), []string{"check", "--lat=40.4168", "--lon=-3.7038", "--radius=1000", "--human"})
		if code != ExitOK {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		humanOut := out.String()
		if strings.Contains(humanOut, "\x1b[") || strings.ContainsRune(humanOut, '\u202e') {
			t.Fatalf("ANSI or BiDi leaked into --human output: %q", humanOut)
		}
		if !strings.Contains(humanOut, "LER163") || !strings.Contains(humanOut, "PALACIO REAL SPOOF") {
			t.Fatalf("expected sanitized zone in human output: %s", humanOut)
		}
	})

	t.Run("invalid check arguments return exit 2", func(t *testing.T) {
		badCases := [][]string{
			{"check"},
			{"check", "--lat", "40.4168"},
			{"check", "--lon", "-3.7038"},
			{"check", "--lat", "95", "--lon", "-3.7"},
			{"check", "--lat", "40", "--lon", "-3.7", "--radius", "-5"},
			{"check", "--lat", "NaN", "--lon", "-3.7"},
			{"check", "--lat", "", "--lon", "-3.7"},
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
					{"attributes": map[string]any{"OBJECTID": 1, "notamId": "V0001/26", "fir": "LECM", "itemE": "TEST UAS ACTIVITY", "FLYING_LEVELS_DESC": "SFC / 120M AGL"}},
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

	okCases := [][]string{
		{"notams", "--fir", "LECM", "--limit", "5"},
		{"notams", "--fir", "LECM", "--human"},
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

	// Partial spatial flags rejected with ExitUsage
	badSpatial := [][]string{
		{"notams", "--lat", "40.4"},
		{"avisos", "--lon", "-3.7"},
		{"zonas", "--radius", "500"},
		{"infra", "--limit", "-1"},
	}
	for _, args := range badSpatial {
		app, _, _ := newTestApp(t, handler)
		if code := app.Run(context.Background(), args); code != ExitUsage {
			t.Fatalf("args %v: got exit %d, want 2", args, code)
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
