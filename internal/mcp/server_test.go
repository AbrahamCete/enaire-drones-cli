package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
	case enaire.LayerAerodromos:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"features": []map[string]any{
				{"attributes": map[string]any{"OBJECTID": 6, "IDENT_TXT": "LEMD", "NAME_TXT": "MADRID-BARAJAS", "TYPE_CODE": "AERODROMO", "WORKHR_CODE": "H24"}},
			},
		})
	case enaire.LayerEACFIZ:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"features": []map[string]any{
				{"attributes": map[string]any{"OBJECTID": 7, "IDENT_TXT": "CTR_LEMD", "NAME_TXT": "MADRID CTR", "TYPE_CODE": "CTR", "WORKHR_CODE": "H24"}},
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
	for _, rawTool := range tools {
		tool := rawTool.(map[string]any)
		ann := tool["annotations"].(map[string]any)
		if ann["readOnlyHint"] != true || ann["destructiveHint"] != false || ann["idempotentHint"] != true || ann["openWorldHint"] != true {
			t.Fatalf("unexpected annotations on %s: %v", tool["name"], ann)
		}
		if tool["name"] == "enaire_check_location" {
			desc := strings.ToLower(tool["description"].(string))
			if !strings.Contains(desc, "aerodrome") || !strings.Contains(desc, "eac") || !strings.Contains(desc, "aviso") {
				t.Fatalf("enaire_check_location description should mention aerodromes, EAC/FIZ, and separate avisos inspection: %s", tool["description"])
			}
		}
	}
}

func TestMCPToolCallsAndValidation(t *testing.T) {
	var hits atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		mockStandardHandler(w, r)
	}

	// M05, L02, L05 pre-I/O invalid calls must fail with -32602 and zero HTTP hits.
	badResps := runMCPTranscript(t, handler,
		initLine,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"enaire_check_location","arguments":{"lat":90.000000000000001,"lon":-3.7}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"enaire_check_location","arguments":{"lat":40.4,"lon":180.000000000000001}}}`,
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"enaire_check_location","arguments":{"lat":40.4,"lon":-3.7,"radius":100000.000000000001}}}`,
		`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"enaire_check_location","arguments":{"lat":1e-4000,"lon":-3.7}}}`,
		`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"lat":40.4,"lon":-3.7,"radius":-1e-999}}}`,
		`{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"fir":"LE\u017fM"}}}`,
		`{"jsonrpc":"2.0","id":16,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"fir":" LECM "}}}`,
		`{"jsonrpc":"2.0","id":17,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"limit":1.5}}}`,
		`{"jsonrpc":"2.0","id":18,"method":"tools/call","params":{"name":"enaire_list_zones","arguments":{"unknown":true}}}`,
		`{"jsonrpc":"2.0","id":19,"method":"tools/call","params":{"name":"unknown_tool","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":191,"method":"tools/call","params":{"name":"enaire_check_location","arguments":{"lat":-3.7038,"lon":40.4168}}}`,
		`{"jsonrpc":"2.0","id":192,"method":"tools/call","params":{"name":"enaire_check_location","arguments":{"lat":0,"lon":0}}}`,
	)
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP hits on pre-I/O invalid calls, got %d", hits.Load())
	}
	var swappedErr string
	for i := 1; i < len(badResps); i++ {
		errObj, _ := badResps[i]["error"].(map[string]any)
		if errObj == nil || int(errObj["code"].(float64)) != -32602 {
			t.Fatalf("resp[%d]: expected -32602, got %v", i, badResps[i])
		}
		if idNum, ok := badResps[i]["id"].(float64); ok && int(idNum) == 191 {
			swappedErr, _ = errObj["message"].(string)
		}
	}
	if !strings.Contains(swappedErr, "outside ENAIRE Spain airspace coverage") || !strings.Contains(swappedErr, "did you swap --lat and --lon?") {
		t.Fatalf("expected coverage + swap hint on swapped MCP coords (id=191), got %q", swappedErr)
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
	t.Run("duplicate keys, M04 deep nesting, and L05 numeric IDs / progressToken", func(t *testing.T) {
		resps := runMCPTranscript(t, mockStandardHandler,
			initLine,
			`{"jsonrpc":"2.0","id":1,"method":"ping","id":2}`,
			`{"jsonrpc":"2.0","id":2,"method":"ping","params":{"_meta":{"progressToken":1.5}}}`,
			`{"jsonrpc":"2.0","id":42e0,"method":"ping","params":{"_meta":{"progressToken":7}}}`,
			`{"jsonrpc":"2.0","id":43.0,"method":"ping"}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"limit":5,"limit":10}}}`,
			`{"jsonrpc":"2.0","id":4,"method":"ping","params":{"_meta":{"deep":`+strings.Repeat("[", 70)+`1`+strings.Repeat("]", 70)+`}}}`,
			`[1,2,3]`,
			`{not-json`,
		)
		if len(resps) != 9 {
			t.Fatalf("expected 9 responses, got %d: %v", len(resps), resps)
		}
		if int(resps[1]["error"].(map[string]any)["code"].(float64)) != -32600 {
			t.Fatalf("expected -32600 on duplicate envelope key: %v", resps[1])
		}
		// L05: fractional progressToken 1.5 rejected with -32602
		if int(resps[2]["error"].(map[string]any)["code"].(float64)) != -32602 {
			t.Fatalf("L05: expected -32602 on fractional progressToken 1.5: %v", resps[2])
		}
		// L05: integral numeric IDs 42e0 and 43.0 accepted
		if resps[3]["error"] != nil || resps[4]["error"] != nil {
			t.Fatalf("L05: expected 42e0 and 43.0 integral IDs to succeed: %v %v", resps[3], resps[4])
		}
		if int(resps[5]["error"].(map[string]any)["code"].(float64)) != -32600 {
			t.Fatalf("expected -32600 on duplicate arguments key caught in single-pass validator: %v", resps[5])
		}
		if int(resps[6]["error"].(map[string]any)["code"].(float64)) != -32600 {
			t.Fatalf("M04: expected -32600 on depth > 64: %v", resps[6])
		}
		if int(resps[7]["error"].(map[string]any)["code"].(float64)) != -32600 {
			t.Fatalf("expected -32600 on JSON array frame: %v", resps[7])
		}
		if int(resps[8]["error"].(map[string]any)["code"].(float64)) != -32700 {
			t.Fatalf("expected -32700 on malformed JSON: %v", resps[8])
		}
	})

	// M02: Transport/client context.DeadlineExceeded inside mapDomainError maps to "timeout", not "internal_error".
	t.Run("M02 mapDomainError classifies DeadlineExceeded as timeout", func(t *testing.T) {
		resp := mapDomainError(json.RawMessage("9"), context.DeadlineExceeded)
		res := resp.Result.(toolCallResult)
		if !res.IsError || !strings.Contains(res.Content[0].Text, `"timeout"`) {
			t.Fatalf("M02: expected structured timeout error, got %+v", resp)
		}
	})

	// L05: notifications/cancelled with 14.0 cancels in-flight request ID 14!
	t.Run("L05 deadline returns timeout while 14.0 cancellation suppresses reply for id 14", func(t *testing.T) {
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
			`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"limit":1}}}`,
			`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":14.0}}`,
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

		var got100, got14 bool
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
				txt := res["content"].([]any)[0].(map[string]any)["text"].(string)
				if res["isError"] != true || !strings.Contains(txt, `"timeout"`) {
					t.Fatalf("expected timeout tool error for id 100: %v", m)
				}
			}
			if int(idFloat) == 14 {
				got14 = true
			}
		}
		if !got100 {
			t.Fatalf("expected timeout response for id 100; stdout=%s", out.String())
		}
		if got14 {
			t.Fatalf("L05: expected 14.0 cancellation to suppress reply for id 14; stdout=%s", out.String())
		}
	})

	// M03: EOF drain bounds a blocked stdout writer and returns a delivery error within eofDrainTimeout.
	t.Run("M03 EOF drain bounds blocked stdout writer", func(t *testing.T) {
		blockCh := make(chan struct{})
		defer close(blockCh)
		stalledOut := &blockingWriter{block: blockCh}

		in := strings.NewReader(initLine + "\n")
		opts := serveOptions{
			toolTimeout:          time.Second,
			eofDrainTimeout:      120 * time.Millisecond,
			writeShutdownTimeout: 50 * time.Millisecond,
		}
		start := time.Now()
		err := serveStdio(context.Background(), enaire.NewClient(), "v0.1.0-test", in, stalledOut, opts)
		elapsed := time.Since(start)
		if err == nil {
			t.Fatalf("M03: expected delivery error when EOF drain times out on blocked stdout")
		}
		if elapsed > 1*time.Second {
			t.Fatalf("M03: EOF drain did not bound blocked writer (took %v)", elapsed)
		}
	})

	// L06: A queued but unsent reply still protects its request ID against duplicate reuse.
	t.Run("L06 queued unsent reply keeps request id reserved until writer finishes", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			mockStandardHandler(w, r)
		}))
		t.Cleanup(srv.Close)
		client := enaire.NewClient(enaire.WithBaseURL(srv.URL), enaire.WithRetryDelay(0))

		// Gate writer: allow initialize response (write #1), then stall write #2 (ping) so
		// tool call #1's reply sits in outCh queued behind ping!
		gate := newGatedWriter(1)
		pr, pw := io.Pipe()
		defer pr.Close()

		done := make(chan error, 1)
		go func() {
			done <- serveStdio(context.Background(), client, "v0.1.0-test", pr, gate, defaultServeOptions())
		}()

		_, _ = io.WriteString(pw, initLine+"\n")
		gate.WaitForWriteCount(1)
		// Send ping (blocks inside stdout.Write on write #2)
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","id":2,"method":"ping"}`+"\n")
		gate.WaitForBlocked()
		// Send first tools/call with id 10 (its HTTP GET completes quickly and reply is queued in outCh!)
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"limit":1}}}`+"\n")
		// Wait briefly for HTTP GET #1 to finish and enqueue its reply
		deadline := time.Now().Add(time.Second)
		for hits.Load() < 1 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(30 * time.Millisecond)
		// Now send duplicate tools/call with id 10 BEFORE writer unblocks — MUST be rejected with -32600!
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"enaire_list_notams","arguments":{"limit":1}}}`+"\n")
		time.Sleep(40 * time.Millisecond)

		gate.Release()
		_ = pw.Close()
		if err := <-done; err != nil {
			t.Fatalf("serveStdio failed: %v", err)
		}

		if hits.Load() != 1 {
			t.Fatalf("L06: expected exactly 1 upstream GET (duplicate id 10 rejected while queued), got %d", hits.Load())
		}
		if !strings.Contains(gate.String(), "duplicate in-flight request id") {
			t.Fatalf("L06: expected duplicate in-flight request id error in output: %s", gate.String())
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

type gatedWriter struct {
	mu          sync.Mutex
	buf         bytes.Buffer
	passCount   int
	writes      int
	blockedOnce sync.Once
	blockedCh   chan struct{}
	releaseOnce sync.Once
	releaseCh   chan struct{}
}

func newGatedWriter(passCount int) *gatedWriter {
	return &gatedWriter{
		passCount: passCount,
		blockedCh: make(chan struct{}),
		releaseCh: make(chan struct{}),
	}
}

func (g *gatedWriter) Write(p []byte) (int, error) {
	g.mu.Lock()
	idx := g.writes
	g.mu.Unlock()
	if idx == g.passCount {
		g.blockedOnce.Do(func() { close(g.blockedCh) })
		<-g.releaseCh
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.writes++
	return g.buf.Write(p)
}

func (g *gatedWriter) WaitForWriteCount(n int) {
	for {
		g.mu.Lock()
		w := g.writes
		g.mu.Unlock()
		if w >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (g *gatedWriter) WaitForBlocked() { <-g.blockedCh }
func (g *gatedWriter) Release()        { g.releaseOnce.Do(func() { close(g.releaseCh) }) }
func (g *gatedWriter) String() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.buf.String()
}
