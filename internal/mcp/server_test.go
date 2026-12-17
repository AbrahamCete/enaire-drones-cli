package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AbrahamCete/enaire-drones-cli/internal/enaire"
)

func runMCPTranscript(t *testing.T, handler http.HandlerFunc, lines ...string) []map[string]any {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client := enaire.NewClient(
		enaire.WithBaseURL(srv.URL),
		enaire.WithRetryDelay(0),
		enaire.WithNowFunc(func() time.Time { return time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC) }),
	)
	in := strings.NewReader(strings.Join(lines, "\n") + "\n")
	var out bytes.Buffer
	if err := ServeStdio(context.Background(), client, "v0.1.0-test", in, &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	var resps []map[string]any
	for _, rawLine := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(rawLine) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(rawLine), &m); err != nil {
			t.Fatalf("invalid JSON response line %q: %v", rawLine, err)
		}
		resps = append(resps, m)
	}
	return resps
}

const initLine = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test-client","version":"1.0"}}}`

func mockStandardHandler(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case enaire.LayerNOTAMs:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"features": []map[string]any{
				{"attributes": map[string]any{"OBJECTID": 1, "notamId": "V0001/26", "fir": "LECM", "itemE": "TEST UAS"}},
			},
		})
	case enaire.LayerAvisos:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"features": []map[string]any{
				{"attributes": map[string]any{"OBJECTID": 2, "IDENT_TXT": "Alalpardo", "TYPE_CODE": "COATS"}},
			},
		})
	case enaire.LayerRestrictedZones:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"features": []map[string]any{
				{"attributes": map[string]any{"OBJECTID": 3, "IDENT_TXT": "LER163", "NAME_TXT": "PALACIO REAL", "TYPE_CODE": "R-Restringida", "WORKHR_CODE": "H24"}},
			},
		})
	case enaire.LayerInfra:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"features": []map[string]any{
				{"attributes": map[string]any{"OBJECTID": 4, "identifier": "INF0224", "type": "CONDITIONAL", "type_code": "ADIF", "lower": 0, "upper": 120, "lowerReference": "AGL", "upperReference": "AGL"}},
			},
		})
	case enaire.LayerUrban:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"features": []map[string]any{
				{"attributes": map[string]any{"OBJECTID": 5, "NAME_TXT": "FIR MADRID", "TYPE_CODE": "MINT", "TIPO": "entorno urbano"}},
			},
		})
	default:
		http.NotFound(w, r)
	}
}

func TestMCPHandshakeAndToolsList(t *testing.T) {
	resps := runMCPTranscript(t, mockStandardHandler,
		`{"jsonrpc":"2.0","id":0,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":99,"method":"tools/list"}`,
		initLine,
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{"_meta":{"progressToken":"pt-1"}}}`,
	)
	if len(resps) != 5 {
		t.Fatalf("expected 5 responses, got %d: %v", len(resps), resps)
	}
	if resps[0]["error"] != nil {
		t.Fatalf("expected pre-init ping to succeed, got %v", resps[0])
	}
	if errObj, _ := resps[1]["error"].(map[string]any); errObj == nil || int(errObj["code"].(float64)) != -32600 {
		t.Fatalf("expected -32600 before initialize, got %v", resps[1])
	}
	if resps[2]["error"] != nil {
		t.Fatalf("expected initialize to succeed, got %v", resps[2])
	}
	if errObj, _ := resps[3]["error"].(map[string]any); errObj == nil || int(errObj["code"].(float64)) != -32600 {
		t.Fatalf("expected duplicate initialize -32600, got %v", resps[3])
	}
	result := resps[4]["result"].(map[string]any)
	tools := result["tools"].([]any)
	if len(tools) != 5 {
		t.Fatalf("expected 5 tools, got %d", len(tools))
	}
	wantNames := map[string]bool{
		"enaire_check_location": false,
		"enaire_list_notams":    false,
		"enaire_list_avisos":    false,
		"enaire_list_zones":     false,
		"enaire_list_infra":     false,
	}
	for _, rawTool := range tools {
		tool := rawTool.(map[string]any)
		name := tool["name"].(string)
		if _, ok := wantNames[name]; !ok {
			t.Fatalf("unexpected tool %q", name)
		}
		wantNames[name] = true
		ann := tool["annotations"].(map[string]any)
		if ann["readOnlyHint"] != true || ann["destructiveHint"] != false || ann["idempotentHint"] != true || ann["openWorldHint"] != true {
			t.Fatalf("unexpected annotations on %s: %v", name, ann)
		}
	}
	for name, seen := range wantNames {
		if !seen {
			t.Fatalf("missing tool %q", name)
		}
	}
}

func TestMCPToolCallsAndValidation(t *testing.T) {
	var hits atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		mockStandardHandler(w, r)
	}

	// Invalid calls must fail pre-I/O with -32602 and zero HTTP hits.
	badResps := runMCPTranscript(t, handler,
		initLine,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"enaire_check_location","arguments":{"lat":95,"lon":-3.7}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"enaire_check_location","arguments":{"lat":40.4,"lon":-3.7,"radius":-1}}}`,
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"lat":40.4}}}`,
		`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"limit":1.5}}}`,
		`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"fir":"INVALID"}}}`,
		`{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"enaire_list_zones","arguments":{"unknown":true}}}`,
		`{"jsonrpc":"2.0","id":16,"method":"tools/call","params":{"name":"unknown_tool","arguments":{}}}`,
	)
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP hits on pre-I/O invalid calls, got %d", hits.Load())
	}
	for i := 1; i < len(badResps); i++ {
		errObj, _ := badResps[i]["error"].(map[string]any)
		if errObj == nil || int(errObj["code"].(float64)) != -32602 {
			t.Fatalf("resp[%d]: expected -32602, got %v", i, badResps[i])
		}
	}

	// Valid calls across all 5 tools
	okResps := runMCPTranscript(t, handler,
		initLine,
		`{"jsonrpc":"2.0","id":20,"method":"tools/call","params":{"name":"enaire_check_location","arguments":{"lat":40.4168,"lon":-3.7038,"radius":1000}}}`,
		`{"jsonrpc":"2.0","id":21,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"fir":"LECM","limit":5}}}`,
		`{"jsonrpc":"2.0","id":22,"method":"tools/call","params":{"name":"enaire_list_avisos","arguments":{"search":"alalpardo","limit":5}}}`,
		`{"jsonrpc":"2.0","id":23,"method":"tools/call","params":{"name":"enaire_list_zones","arguments":{"type":"R-Restringida","limit":5}}}`,
		`{"jsonrpc":"2.0","id":24,"method":"tools/call","params":{"name":"enaire_list_infra","arguments":{"lat":40.4168,"lon":-3.7038,"radius":1000,"limit":5}}}`,
	)
	if len(okResps) != 6 {
		t.Fatalf("expected 6 responses, got %d", len(okResps))
	}
	for i := 1; i < len(okResps); i++ {
		if okResps[i]["error"] != nil {
			t.Fatalf("resp[%d] unexpected RPC error: %v", i, okResps[i])
		}
		res := okResps[i]["result"].(map[string]any)
		if res["isError"] == true {
			t.Fatalf("resp[%d] unexpected tool error: %v", i, res)
		}
	}
}

func TestMCPProtocolHardening(t *testing.T) {
	t.Run("duplicate keys and malformed frames", func(t *testing.T) {
		resps := runMCPTranscript(t, mockStandardHandler,
			initLine,
			`{"jsonrpc":"2.0","id":1,"method":"ping","id":2}`,
			`{"jsonrpc":"2.0","id":2,"method":"ping","params":{"_meta":{"progressToken":true}}}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"limit":5,"limit":10}}}`,
			`[1,2,3]`,
			`{not-json`,
		)
		if len(resps) != 6 {
			t.Fatalf("expected 6 responses, got %d", len(resps))
		}
		if int(resps[1]["error"].(map[string]any)["code"].(float64)) != -32600 {
			t.Fatalf("expected -32600 on duplicate envelope key: %v", resps[1])
		}
		if int(resps[2]["error"].(map[string]any)["code"].(float64)) != -32602 {
			t.Fatalf("expected -32602 on boolean progressToken: %v", resps[2])
		}
		if int(resps[3]["error"].(map[string]any)["code"].(float64)) != -32602 {
			t.Fatalf("expected -32602 on duplicate arguments key: %v", resps[3])
		}
		if int(resps[4]["error"].(map[string]any)["code"].(float64)) != -32600 {
			t.Fatalf("expected -32600 on JSON array frame: %v", resps[4])
		}
		if int(resps[5]["error"].(map[string]any)["code"].(float64)) != -32700 {
			t.Fatalf("expected -32700 on malformed JSON: %v", resps[5])
		}
	})

	t.Run("deadline returns structured timeout error while client cancellation suppresses reply", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(2 * time.Second):
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(srv.Close)
		client := enaire.NewClient(enaire.WithBaseURL(srv.URL), enaire.WithRetryDelay(0))

		in := strings.NewReader(strings.Join([]string{
			initLine,
			`{"jsonrpc":"2.0","id":100,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"limit":1}}}`,
			`{"jsonrpc":"2.0","id":101,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"limit":1}}}`,
			`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":101}}`,
		}, "\n") + "\n")
		var out bytes.Buffer
		opts := serveOptions{
			toolTimeout:          120 * time.Millisecond,
			eofDrainTimeout:      1 * time.Second,
			writeShutdownTimeout: 100 * time.Millisecond,
		}
		if err := serveStdio(context.Background(), client, "v0.1.0-test", in, &out, opts); err != nil {
			t.Fatalf("serveStdio failed: %v", err)
		}

		var got100, got101 bool
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if line == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("bad JSON %q: %v", line, err)
			}
			idFloat, _ := m["id"].(float64)
			if int(idFloat) == 100 {
				got100 = true
				res := m["result"].(map[string]any)
				if res["isError"] != true {
					t.Fatalf("expected timeout isError=true for id 100: %v", m)
				}
				txt := res["content"].([]any)[0].(map[string]any)["text"].(string)
				if !strings.Contains(txt, `"timeout"`) {
					t.Fatalf("expected timeout code in id 100 reply: %s", txt)
				}
			}
			if int(idFloat) == 101 {
				got101 = true
			}
		}
		if !got100 {
			t.Fatalf("expected timeout response for id 100; stdout=%s", out.String())
		}
		if got101 {
			t.Fatalf("expected no response for client-canceled id 101; stdout=%s", out.String())
		}
	})

	t.Run("context cancel exits promptly even when stdout is stalled", func(t *testing.T) {
		blockCh := make(chan struct{})
		defer close(blockCh)
		stalledOut := &blockingWriter{block: blockCh}

		pr, pw := io.Pipe()
		defer pr.Close()
		go func() {
			_, _ = io.WriteString(pw, initLine+"\n")
		}()

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			opts := serveOptions{
				toolTimeout:          time.Second,
				eofDrainTimeout:      time.Second,
				writeShutdownTimeout: 50 * time.Millisecond,
			}
			done <- serveStdio(ctx, enaire.NewClient(), "v0.1.0-test", pr, stalledOut, opts)
		}()

		time.Sleep(40 * time.Millisecond)
		cancel()
		_ = pw.Close()

		select {
		case <-done:
		case <-time.After(1 * time.Second):
			t.Fatalf("serveStdio hung on stalled stdout after context cancel")
		}
	})
}

type blockingWriter struct {
	block <-chan struct{}
}

func (b *blockingWriter) Write(p []byte) (int, error) {
	<-b.block
	return len(p), nil
}
