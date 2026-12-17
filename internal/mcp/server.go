package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/AbrahamCete/enaire-drones-cli/internal/enaire"
)

const (
	defaultProtocolVersion      = "2025-06-18"
	maxFrameBytes               = 10 << 20 // 10 MiB per JSON-RPC line
	maxConcurrentToolCalls      = 4
	maxInflightToolCalls        = 16
	defaultToolTimeout          = 25 * time.Second
	eofDrainTimeout             = 5 * time.Second
	defaultWriteShutdownTimeout = 150 * time.Millisecond
	writerQueueCapacity         = maxInflightToolCalls + 16
	maxJSONValidationDepth      = 64
)

var supportedProtocolVersions = map[string]bool{
	"2024-11-05": true,
	"2025-06-18": true,
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
}

type toolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
	Annotations toolAnnotations `json:"annotations"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type readEvent struct {
	line     []byte
	tooLarge bool
	err      error
}

type queuedWrite struct {
	payload []byte
	onDone  func()
}

type inflightEntry struct {
	token          uint64
	cancel         context.CancelFunc
	clientCanceled *atomic.Bool
}

type serveOptions struct {
	toolTimeout          time.Duration
	eofDrainTimeout      time.Duration
	writeShutdownTimeout time.Duration
}

func defaultServeOptions() serveOptions {
	return serveOptions{
		toolTimeout:          defaultToolTimeout,
		eofDrainTimeout:      eofDrainTimeout,
		writeShutdownTimeout: defaultWriteShutdownTimeout,
	}
}

// ServeStdio runs a strictly read-only MCP JSON-RPC 2.0 server over stdin/stdout.
func ServeStdio(ctx context.Context, client *enaire.Client, version string, stdin io.Reader, stdout io.Writer) error {
	return serveStdio(ctx, client, version, stdin, stdout, defaultServeOptions())
}

func serveStdio(ctx context.Context, client *enaire.Client, version string, stdin io.Reader, stdout io.Writer, opts serveOptions) error {
	if client == nil {
		client = enaire.NewClient()
	}
	if version == "" {
		version = "dev"
	}
	if opts.toolTimeout <= 0 {
		opts.toolTimeout = defaultToolTimeout
	}
	if opts.eofDrainTimeout <= 0 {
		opts.eofDrainTimeout = eofDrainTimeout
	}
	if opts.writeShutdownTimeout <= 0 {
		opts.writeShutdownTimeout = defaultWriteShutdownTimeout
	}

	sessionCtx, sessionCancel := context.WithCancel(ctx)
	defer sessionCancel()

	var writeErrMu sync.Mutex
	var fatalWriteErr error
	setWriteErr := func(err error) {
		writeErrMu.Lock()
		if fatalWriteErr == nil {
			fatalWriteErr = err
		}
		writeErrMu.Unlock()
	}
	getWriteErr := func() error {
		writeErrMu.Lock()
		defer writeErrMu.Unlock()
		return fatalWriteErr
	}

	outCh := make(chan queuedWrite, writerQueueCapacity)
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for item := range outCh {
			_, err := stdout.Write(item.payload)
			if item.onDone != nil {
				item.onDone()
			}
			if err != nil {
				setWriteErr(err)
				sessionCancel()
				// Drain any already-queued callbacks cleanly so reservations never leak (L06).
				for {
					select {
					case rem, ok := <-outCh:
						if !ok {
							return
						}
						if rem.onDone != nil {
							rem.onDone()
						}
					default:
						return
					}
				}
			}
		}
	}()

	// sendWithCallback enqueues resp to the sole writer goroutine.
	// Returns (queued, err). When queued is true, the writer goroutine owns calling onDone (L06).
	sendWithCallback := func(resp rpcResponse, onDone func()) (bool, error) {
		if err := getWriteErr(); err != nil {
			return false, err
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(resp); err != nil {
			return false, err
		}
		item := queuedWrite{payload: buf.Bytes(), onDone: onDone}
		select {
		case outCh <- item:
			return true, nil
		case <-writerDone:
			if err := getWriteErr(); err != nil {
				return false, err
			}
			return false, io.ErrClosedPipe
		case <-sessionCtx.Done():
			return false, getWriteErr()
		}
	}

	send := func(resp rpcResponse) error {
		_, err := sendWithCallback(resp, nil)
		return err
	}

	events := make(chan readEvent, 1)
	go readFrames(sessionCtx, stdin, events)

	var inflightMu sync.Mutex
	inflight := map[string]inflightEntry{}
	var tokenSeq atomic.Uint64
	sem := make(chan struct{}, maxConcurrentToolCalls)
	var wg sync.WaitGroup
	initialized := false

	waitWorkersUntil := func(deadline time.Time, hasBudget bool) {
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		if !hasBudget {
			sessionCancel()
			<-done
			return
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			sessionCancel()
			<-done
			return
		}
		timer := time.NewTimer(rem)
		defer timer.Stop()
		select {
		case <-done:
		case <-ctx.Done():
			sessionCancel()
			<-done
		case <-timer.C:
			sessionCancel()
			<-done
		}
	}

	// M03: Apply a single bounded EOF drain budget across BOTH workers AND final stdout writerDone,
	// reporting delivery failure if queued bytes cannot flush in time while preserving prompt SIGTERM exit.
	shutdown := func(drain time.Duration) error {
		hasBudget := drain > 0 && ctx.Err() == nil
		var deadline time.Time
		if hasBudget {
			deadline = time.Now().Add(drain)
		}
		waitWorkersUntil(deadline, hasBudget)
		close(outCh)

		if hasBudget && sessionCtx.Err() == nil {
			rem := time.Until(deadline)
			if rem > 0 {
				timer := time.NewTimer(rem)
				defer timer.Stop()
				select {
				case <-writerDone:
					return getWriteErr()
				case <-ctx.Done():
					// Prompt SIGTERM fallback below.
				case <-timer.C:
					sessionCancel()
					if err := getWriteErr(); err != nil {
						return err
					}
					return errors.New("EOF drain timed out waiting for stdout writer to flush")
				}
			} else {
				select {
				case <-writerDone:
					return getWriteErr()
				default:
					sessionCancel()
					if err := getWriteErr(); err != nil {
						return err
					}
					return errors.New("EOF drain timed out waiting for stdout writer to flush")
				}
			}
		}

		timer := time.NewTimer(opts.writeShutdownTimeout)
		defer timer.Stop()
		select {
		case <-writerDone:
		case <-timer.C:
		}
		return getWriteErr()
	}

	for {
		var ev readEvent
		var ok bool
		select {
		case <-sessionCtx.Done():
			return shutdown(0)
		case ev, ok = <-events:
			if !ok {
				return shutdown(opts.eofDrainTimeout)
			}
		}

		if ev.err != nil {
			if werr := shutdown(0); werr != nil {
				return werr
			}
			return ev.err
		}
		if ev.tooLarge {
			if err := send(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32600, Message: fmt.Sprintf("invalid request: frame exceeds %d-byte limit", maxFrameBytes)},
			}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		trimmed := trimJSONWhitespace(ev.line)
		if len(trimmed) == 0 {
			continue
		}
		if !utf8.Valid(trimmed) {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error: invalid UTF-8"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}
		if !json.Valid(trimmed) {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error: malformed JSON"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}
		if trimmed[0] != '{' {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: expected JSON object"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		// M04: Single-pass O(N) streaming validation of depth and duplicate keys across the entire
		// JSON frame while checking sessionCtx cancellation periodically.
		if err := validateJSONStructure(sessionCtx, trimmed, maxJSONValidationDepth); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return shutdown(0)
			}
			if serr := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: " + err.Error()}}); serr != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return serr
			}
			continue
		}

		raw, err := parseShallowObject(trimmed)
		if err != nil {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: " + err.Error()}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		var jrpc string
		if rawJrpc, ok := raw["jsonrpc"]; !ok || json.Unmarshal(rawJrpc, &jrpc) != nil || jrpc != "2.0" {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: jsonrpc must be \"2.0\""}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}
		var method string
		if rawMethod, ok := raw["method"]; !ok || json.Unmarshal(rawMethod, &method) != nil || strings.TrimSpace(method) == "" {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: method must be a non-empty string"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		idRaw, hasID := raw["id"]
		if !hasID {
			if method == "notifications/cancelled" {
				if p, ok := raw["params"]; ok {
					if key, ok := parseCancelledNotificationParams(p); ok {
						inflightMu.Lock()
						if entry, exists := inflight[key]; exists {
							entry.clientCanceled.Store(true)
							entry.cancel()
						}
						inflightMu.Unlock()
					}
				}
			}
			continue
		}

		idKey, validID := canonicalRequestID(idRaw)
		if !validID {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: id must be a string or integer"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		inflightMu.Lock()
		_, dupInflight := inflight[idKey]
		inflightMu.Unlock()
		if dupInflight {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: duplicate in-flight request id"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		params, hasParams := raw["params"]

		switch method {
		case "initialize":
			if initialized {
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server already initialized"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			resp, okInit := handleInitialize(idRaw, version, params, hasParams)
			if okInit {
				initialized = true
			}
			if err := send(resp); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}

		case "ping":
			if hasParams {
				if err := validateEmptyObjectParams(params); err != nil {
					if serr := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid ping params: " + err.Error()}}); serr != nil {
						if werr := shutdown(0); werr != nil {
							return werr
						}
						return serr
					}
					continue
				}
			}
			if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Result: map[string]any{}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}

		case "tools/list":
			if !initialized {
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server not initialized"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			if hasParams {
				if err := validateToolsListParams(params); err != nil {
					if serr := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid tools/list params: " + err.Error()}}); serr != nil {
						if werr := shutdown(0); werr != nil {
							return werr
						}
						return serr
					}
					continue
				}
			}
			if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Result: map[string]any{"tools": listTools()}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}

		case "tools/call":
			if !initialized {
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server not initialized"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			if !hasParams {
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: missing params"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}

			reqCtx, cancel := context.WithTimeout(sessionCtx, opts.toolTimeout)
			tok := tokenSeq.Add(1)
			clientCanceled := &atomic.Bool{}

			inflightMu.Lock()
			if _, dup := inflight[idKey]; dup {
				inflightMu.Unlock()
				cancel()
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: duplicate in-flight request id"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			if len(inflight) >= maxInflightToolCalls {
				inflightMu.Unlock()
				cancel()
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32000, Message: "server busy: too many concurrent tool calls"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			inflight[idKey] = inflightEntry{token: tok, cancel: cancel, clientCanceled: clientCanceled}
			inflightMu.Unlock()

			idCopy := append(json.RawMessage(nil), idRaw...)
			paramsCopy := append(json.RawMessage(nil), params...)

			var releaseOnce sync.Once
			releaseID := func() {
				releaseOnce.Do(func() {
					inflightMu.Lock()
					if cur, exists := inflight[idKey]; exists && cur.token == tok {
						delete(inflight, idKey)
					}
					inflightMu.Unlock()
				})
			}

			wg.Add(1)
			go func() {
				defer wg.Done()
				handedToWriter := false
				defer func() {
					cancel()
					if !handedToWriter {
						releaseID()
					}
				}()

				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-reqCtx.Done():
					if !clientCanceled.Load() && sessionCtx.Err() == nil && errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
						queued, _ := sendWithCallback(toolJSONResponse(idCopy, map[string]any{
							"error": map[string]any{
								"code":    "timeout",
								"message": "tool call timed out waiting for execution slot",
							},
						}, true), releaseID)
						handedToWriter = queued
					}
					return
				}

				resp := handleToolCall(reqCtx, client, idCopy, paramsCopy)
				if clientCanceled.Load() || sessionCtx.Err() != nil {
					return
				}
				if errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
					queued, _ := sendWithCallback(toolJSONResponse(idCopy, map[string]any{
						"error": map[string]any{
							"code":    "timeout",
							"message": "tool call timed out",
						},
					}, true), releaseID)
					handedToWriter = queued
					return
				}
				if reqCtx.Err() != nil {
					return
				}
				// L06: Keep active in-flight ID reserved until the sole writer writes or drops the reply.
				queued, _ := sendWithCallback(resp, releaseID)
				handedToWriter = queued
			}()

		default:
			if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", method)}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
		}
	}
}

func readFrames(ctx context.Context, r io.Reader, out chan<- readEvent) {
	defer close(out)
	br := bufio.NewReaderSize(r, 64*1024)
	var buf bytes.Buffer

	for {
		buf.Reset()
		tooLarge := false
		for {
			chunk, err := br.ReadSlice('\n')
			if errors.Is(err, bufio.ErrBufferFull) {
				if !tooLarge {
					if buf.Len()+len(chunk) > maxFrameBytes {
						tooLarge = true
						buf.Reset()
					} else {
						buf.Write(chunk)
					}
				}
				continue
			}
			if !tooLarge {
				if buf.Len()+len(chunk) > maxFrameBytes {
					tooLarge = true
					buf.Reset()
				} else {
					buf.Write(chunk)
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					if tooLarge {
						select {
						case out <- readEvent{tooLarge: true}:
						case <-ctx.Done():
						}
					} else if buf.Len() > 0 {
						line := append([]byte(nil), buf.Bytes()...)
						select {
						case out <- readEvent{line: line}:
						case <-ctx.Done():
						}
					}
					return
				}
				select {
				case out <- readEvent{err: err}:
				case <-ctx.Done():
				}
				return
			}
			ev := readEvent{tooLarge: tooLarge}
			if !tooLarge {
				ev.line = append([]byte(nil), buf.Bytes()...)
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
			break
		}
	}
}

func trimJSONWhitespace(b []byte) []byte {
	start := 0
	for start < len(b) && isJSONWhitespace(b[start]) {
		start++
	}
	end := len(b)
	for end > start && isJSONWhitespace(b[end-1]) {
		end--
	}
	return b[start:end]
}

func isJSONWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

// validateJSONStructure performs a single-pass O(N) streaming token walk to enforce max depth
// and reject duplicate object keys at every nesting level without copying subtrees (M04).
// Periodically observes ctx cancellation so SIGTERM interrupts validation of large frames promptly.
func validateJSONStructure(ctx context.Context, raw []byte, maxDepth int) error {
	type frame struct {
		isObj        bool
		expectingKey bool
		keys         map[string]struct{}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	stack := make([]frame, 0, 16)
	tokens := 0

	for {
		if tokens&255 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		tokens++

		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			if len(stack) != 0 {
				return errors.New("unterminated JSON container")
			}
			return nil
		}
		if err != nil {
			return err
		}

		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{':
				if len(stack) > 0 && stack[len(stack)-1].isObj {
					if stack[len(stack)-1].expectingKey {
						return errors.New("expected string key")
					}
					stack[len(stack)-1].expectingKey = true
				}
				if len(stack) > maxDepth {
					return errors.New("JSON nesting depth exceeded")
				}
				stack = append(stack, frame{isObj: true, expectingKey: true, keys: make(map[string]struct{})})
			case '[':
				if len(stack) > 0 && stack[len(stack)-1].isObj {
					if stack[len(stack)-1].expectingKey {
						return errors.New("expected string key")
					}
					stack[len(stack)-1].expectingKey = true
				}
				if len(stack) > maxDepth {
					return errors.New("JSON nesting depth exceeded")
				}
				stack = append(stack, frame{isObj: false})
			case '}':
				if len(stack) == 0 || !stack[len(stack)-1].isObj {
					return errors.New("unexpected closing brace")
				}
				stack = stack[:len(stack)-1]
			case ']':
				if len(stack) == 0 || stack[len(stack)-1].isObj {
					return errors.New("unexpected closing bracket")
				}
				stack = stack[:len(stack)-1]
			}
			continue
		}

		if len(stack) > 0 && stack[len(stack)-1].isObj {
			top := &stack[len(stack)-1]
			if top.expectingKey {
				key, ok := tok.(string)
				if !ok {
					return errors.New("expected string key")
				}
				if _, dup := top.keys[key]; dup {
					return fmt.Errorf("duplicate key %q", key)
				}
				top.keys[key] = struct{}{}
				top.expectingKey = false
			} else {
				top.expectingKey = true
			}
		}
	}
}

// parseShallowObject decodes a single already-validated JSON object into top-level raw fields.
func parseShallowObject(raw []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, errors.New("expected JSON object")
	}
	return fields, nil
}

// canonicalRequestID canonicalizes MCP JSON-RPC request IDs (string or exact integer) using
// bounded exact-integral parsing so 42e0 / 43.0 / 14.0 match 42 / 43 / 14 (L05).
func canonicalRequestID(raw json.RawMessage) (string, bool) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return "", false
		}
		return "s:" + s, true
	}
	if (trimmed[0] >= '0' && trimmed[0] <= '9') || trimmed[0] == '-' {
		n, err := enaire.ParseExactJSONInt64(trimmed)
		if err != nil {
			return "", false
		}
		return "n:" + strconv.FormatInt(n, 10), true
	}
	return "", false
}

func parseCancelledNotificationParams(raw json.RawMessage) (string, bool) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", false
	}
	fields, err := parseShallowObject(trimmed)
	if err != nil {
		return "", false
	}
	var reqIDRaw json.RawMessage
	var hasReqID bool
	for k, v := range fields {
		switch k {
		case "requestId":
			reqIDRaw = v
			hasReqID = true
		case "reason":
			tv := trimJSONWhitespace(v)
			if len(tv) == 0 || tv[0] != '"' {
				return "", false
			}
			var s string
			if err := json.Unmarshal(tv, &s); err != nil {
				return "", false
			}
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return "", false
			}
		default:
			return "", false
		}
	}
	if !hasReqID {
		return "", false
	}
	return canonicalRequestID(reqIDRaw)
}

func validateMetaObject(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("_meta must be a JSON object")
	}
	fields, err := parseShallowObject(trimmed)
	if err != nil {
		return err
	}
	if pt, ok := fields["progressToken"]; ok && !isValidProgressToken(pt) {
		return errors.New("_meta.progressToken must be a string or integer")
	}
	return nil
}

// isValidProgressToken matches the MCP 2024-11-05 & 2025-06-18 JSON schemas (string | integer) (L05).
func isValidProgressToken(raw json.RawMessage) bool {
	tv := trimJSONWhitespace(raw)
	if len(tv) == 0 {
		return false
	}
	if tv[0] == '"' {
		var s string
		return json.Unmarshal(tv, &s) == nil
	}
	if (tv[0] >= '0' && tv[0] <= '9') || tv[0] == '-' {
		_, err := enaire.ParseExactJSONInt64(tv)
		return err == nil
	}
	return false
}

func validateEmptyObjectParams(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("params must be a JSON object")
	}
	fields, err := parseShallowObject(trimmed)
	if err != nil {
		return err
	}
	for k, v := range fields {
		if k != "_meta" {
			return fmt.Errorf("unexpected parameter %q", k)
		}
		if err := validateMetaObject(v); err != nil {
			return err
		}
	}
	return nil
}

func validateToolsListParams(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("params must be a JSON object")
	}
	fields, err := parseShallowObject(trimmed)
	if err != nil {
		return err
	}
	for k, v := range fields {
		switch k {
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return err
			}
		case "cursor":
			tv := trimJSONWhitespace(v)
			if len(tv) == 0 || tv[0] != '"' {
				return errors.New("cursor must be a string")
			}
			var s string
			if err := json.Unmarshal(tv, &s); err != nil {
				return errors.New("cursor must be a string")
			}
		default:
			return fmt.Errorf("unexpected parameter %q", k)
		}
	}
	return nil
}

func handleInitialize(id json.RawMessage, version string, rawParams json.RawMessage, hasParams bool) (rpcResponse, bool) {
	if !hasParams {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: params object is required"}}, false
	}
	trimmed := trimJSONWhitespace(rawParams)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: expected JSON object"}}, false
	}
	fields, err := parseShallowObject(trimmed)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: " + err.Error()}}, false
	}
	if rawMeta, ok := fields["_meta"]; ok {
		if err := validateMetaObject(rawMeta); err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: " + err.Error()}}, false
		}
	}
	rawProto, okProto := fields["protocolVersion"]
	var protoReq string
	if !okProto || len(trimJSONWhitespace(rawProto)) == 0 || trimJSONWhitespace(rawProto)[0] != '"' || json.Unmarshal(rawProto, &protoReq) != nil || strings.TrimSpace(protoReq) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: protocolVersion must be a non-empty string"}}, false
	}
	rawCaps, okCaps := fields["capabilities"]
	trimmedCaps := trimJSONWhitespace(rawCaps)
	if !okCaps || len(trimmedCaps) == 0 || trimmedCaps[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: capabilities must be a JSON object"}}, false
	}
	rawClient, okClient := fields["clientInfo"]
	trimmedClient := trimJSONWhitespace(rawClient)
	if !okClient || len(trimmedClient) == 0 || trimmedClient[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo must be a JSON object"}}, false
	}
	clientFields, err := parseShallowObject(trimmedClient)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo: " + err.Error()}}, false
	}
	var clientName string
	if rn, ok := clientFields["name"]; !ok || len(trimJSONWhitespace(rn)) == 0 || trimJSONWhitespace(rn)[0] != '"' || json.Unmarshal(rn, &clientName) != nil || strings.TrimSpace(clientName) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.name must be a non-empty string"}}, false
	}
	var clientVer string
	if rv, ok := clientFields["version"]; !ok || len(trimJSONWhitespace(rv)) == 0 || trimJSONWhitespace(rv)[0] != '"' || json.Unmarshal(rv, &clientVer) != nil || strings.TrimSpace(clientVer) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.version must be a non-empty string"}}, false
	}

	proto := defaultProtocolVersion
	if supportedProtocolVersions[protoReq] {
		proto = protoReq
	}
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"protocolVersion": proto,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "enaire-drones-cli", "version": version},
		},
	}, true
}

func listTools() []toolDefinition {
	ro := toolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: false,
		IdempotentHint:  true,
		OpenWorldHint:   true,
	}
	optionalSpatialProps := func() map[string]any {
		return map[string]any{
			"lat":    map[string]any{"type": "number", "minimum": enaire.CoverageMinLat, "maximum": enaire.CoverageMaxLat, "description": "Optional WGS84 latitude within ENAIRE Spain FIR/UIR coverage [19, 45.5] (must be provided together with lon)."},
			"lon":    map[string]any{"type": "number", "minimum": enaire.CoverageMinLon, "maximum": enaire.CoverageMaxLon, "description": "Optional WGS84 longitude within ENAIRE Spain FIR/UIR coverage [-25, 6] (must be provided together with lat)."},
			"radius": map[string]any{"type": "number", "minimum": 0, "maximum": enaire.MaxRadiusMeters, "description": "Optional buffer radius in meters around (lat, lon); requires lat and lon (default 0 = exact point)."},
			"search": map[string]any{"type": "string", "description": "Optional accent-insensitive free-text filter."},
			"limit":  map[string]any{"type": "integer", "minimum": 0, "maximum": enaire.MaxLimit, "description": "Maximum records to return (default 50; 0 returns all scanned records within bounded pagination)."},
		}
	}

	notamProps := optionalSpatialProps()
	notamProps["fir"] = map[string]any{"type": "string", "pattern": `^[A-Za-z]{4}$`, "description": "Optional 4-letter ASCII ICAO FIR filter (e.g. LECM, LECB, GCCC)."}

	zoneProps := optionalSpatialProps()
	zoneProps["type"] = map[string]any{"type": "string", "description": "Optional zone type filter (e.g. R-Restringida, P-Prohibida, TRA, TSA, ENR_5_5)."}

	return []toolDefinition{
		{
			Name:        "enaire_check_location",
			Description: "Query seven verified ENAIRE Drones ArcGIS REST layers (published UAS NOTAMs, operational avisos, restricted UAS zones, aerodrome zones ZG_Aerodromos, controlled/FIZ airspace zones ZG_EAC_FIZ, infrastructure zones, and general urban notices) intersecting a WGS84 coordinate within ENAIRE Spain FIR/UIR coverage (lat [19, 45.5], lon [-25, 6]) and optional meter radius. Informational only: has_restrictions is true when a queried restriction layer matches and null (never false) while omitted layers (aeromodelling, photographic RVF, environmental ENP) remain or a layer is truncated — zero matches NEVER guarantees legality to fly. IMPORTANT: operational avisos (which can include PROHIBIDO VFR, danger areas, and sensitive fauna notices) are reported separately and do NOT flip has_restrictions by themselves; agents and pilots must inspect avisos as well and verify drones.enaire.es / AESA before flight.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"lat", "lon"},
				"properties": map[string]any{
					"lat":    map[string]any{"type": "number", "minimum": enaire.CoverageMinLat, "maximum": enaire.CoverageMaxLat, "description": "WGS84 latitude within ENAIRE Spain FIR/UIR coverage [19, 45.5] (e.g. 40.4168 for Madrid)."},
					"lon":    map[string]any{"type": "number", "minimum": enaire.CoverageMinLon, "maximum": enaire.CoverageMaxLon, "description": "WGS84 longitude within ENAIRE Spain FIR/UIR coverage [-25, 6] (e.g. -3.7038 for Madrid)."},
					"radius": map[string]any{"type": "number", "minimum": 0, "maximum": enaire.MaxRadiusMeters, "description": "Optional buffer radius in meters (default 0 = exact point intersection, max 100000)."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "enaire_list_notams",
			Description: "List published Spanish UAS NOTAMs from ENAIRE (NOTAM_UAS_APP_V3/MapServer/1) with temporal status (in_window, in_window_schedule_unevaluated, future, expired), UTC/Europe/Madrid validity timestamps, item D schedule, and vertical limits.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties":           notamProps,
			},
			Annotations: ro,
		},
		{
			Name:        "enaire_list_avisos",
			Description: "List operational UAS avisos (COATS, PROHIBIDO VFR, danger areas, sensitive fauna zones, etc.) from ENAIRE (Drones_ZG_Aero_V3/MapServer/2). Note: in enaire_check_location, avisos are reported separately and do NOT flip has_restrictions by themselves — always inspect avisos too.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties":           optionalSpatialProps(),
			},
			Annotations: ro,
		},
		{
			Name:        "enaire_list_zones",
			Description: "List restricted UAS geographic zones (R-Restringida, P-Prohibida, TRA, TSA, ENR_5_5) from ENAIRE (Drones_ZG_Aero_V3/MapServer/10).",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties":           zoneProps,
			},
			Annotations: ro,
		},
		{
			Name:        "enaire_list_infra",
			Description: "List infrastructure UAS geographic zones (ADIF, energy, telecoms, critical facilities) from ENAIRE (Drones_ZG_Infra_V0/MapServer/11). Filtered queries paginate deterministically within bounded page limits; partial scans report partial_scan=true and observed_matching.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties":           optionalSpatialProps(),
			},
			Annotations: ro,
		},
	}
}

func parseStrictArgs(raw json.RawMessage, allowed map[string]bool) (map[string]json.RawMessage, error) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	if trimmed[0] != '{' {
		return nil, errors.New("arguments must be a JSON object")
	}
	fields, err := parseShallowObject(trimmed)
	if err != nil {
		return nil, err
	}
	for k, v := range fields {
		if !allowed[k] {
			return nil, fmt.Errorf("unknown argument %q", k)
		}
		if bytes.Equal(trimJSONWhitespace(v), []byte("null")) {
			return nil, fmt.Errorf("argument %q must not be null", k)
		}
	}
	return fields, nil
}

func decodeString(raw json.RawMessage, name string) (string, error) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", fmt.Errorf("argument %q must be a string", name)
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", fmt.Errorf("argument %q must be a string", name)
	}
	return s, nil
}

// decodeDecimalInRange validates exact decimal bounds and nonzero underflow BEFORE float64 conversion (M05).
func decodeDecimalInRange(raw json.RawMessage, minVal, maxVal int64, name string) (float64, error) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] == '"' {
		return 0, fmt.Errorf("argument %q must be a finite number", name)
	}
	v, err := enaire.ParseStrictDecimalInRange(string(trimmed), false, minVal, maxVal, name)
	if err != nil {
		return 0, err
	}
	return v, nil
}

func decodeIntegral(raw json.RawMessage, name string, minVal, maxVal int) (int, error) {
	trimmed := trimJSONWhitespace(raw)
	n, err := enaire.ParseExactJSONInt64(trimmed)
	if err != nil {
		return 0, fmt.Errorf("argument %q must be an integer", name)
	}
	if n < int64(minVal) || n > int64(maxVal) {
		return 0, fmt.Errorf("argument %q must be an integer between %d and %d", name, minVal, maxVal)
	}
	return int(n), nil
}

func decodeOptionalSpatial(fields map[string]json.RawMessage) (*enaire.SpatialQuery, error) {
	latRaw, hasLat := fields["lat"]
	lonRaw, hasLon := fields["lon"]
	radRaw, hasRad := fields["radius"]

	if hasLat != hasLon {
		return nil, errors.New("lat and lon must be provided together")
	}
	if !hasLat && !hasLon {
		if hasRad {
			return nil, errors.New("radius requires both lat and lon")
		}
		return nil, nil
	}
	lat, err := decodeDecimalInRange(latRaw, -90, 90, "lat")
	if err != nil {
		return nil, err
	}
	lon, err := decodeDecimalInRange(lonRaw, -180, 180, "lon")
	if err != nil {
		return nil, err
	}
	if err := enaire.ValidateCoordinates(lat, lon); err != nil {
		return nil, err
	}
	rad := 0.0
	if hasRad {
		rad, err = decodeDecimalInRange(radRaw, 0, int64(enaire.MaxRadiusMeters), "radius")
		if err != nil {
			return nil, err
		}
	}
	return &enaire.SpatialQuery{Lat: lat, Lon: lon, RadiusMeters: rad}, nil
}

func invalidParamsError(id json.RawMessage, msg string) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid arguments: " + msg}}
}

func toolJSONResponse(id json.RawMessage, payload any, isError bool) rpcResponse {
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32603, Message: "failed to encode tool response"}}
	}
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: toolCallResult{
			Content: []toolContent{{Type: "text", Text: string(b)}},
			IsError: isError,
		},
	}
}

func mapDomainError(id json.RawMessage, err error) rpcResponse {
	var valErr *enaire.ValidationError
	if errors.As(err, &valErr) {
		return invalidParamsError(id, valErr.Message)
	}
	// M02: Classify transport/client context deadlines as structured timeout tool errors.
	if errors.Is(err, context.DeadlineExceeded) {
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":    "timeout",
				"message": "request timed out",
			},
		}, true)
	}
	var nfErr *enaire.NotFoundError
	if errors.As(err, &nfErr) {
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":    "not_found",
				"message": nfErr.Message,
			},
		}, true)
	}
	var upErr *enaire.UpstreamError
	if errors.As(err, &upErr) {
		code := "upstream_error"
		if upErr.Blocked {
			code = "rate_limited"
		}
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":        code,
				"message":     upErr.Error(),
				"status_code": upErr.StatusCode,
				"retry_after": upErr.RetryAfter,
			},
		}, true)
	}
	return toolJSONResponse(id, map[string]any{
		"error": map[string]any{
			"code":    "internal_error",
			"message": err.Error(),
		},
	}, true)
}

func handleToolCall(ctx context.Context, client *enaire.Client, id json.RawMessage, rawParams json.RawMessage) rpcResponse {
	trimmed := trimJSONWhitespace(rawParams)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: expected JSON object"}}
	}
	topFields, err := parseShallowObject(trimmed)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()}}
	}
	for k, v := range topFields {
		switch k {
		case "name", "arguments":
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()}}
			}
		default:
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: fmt.Sprintf("invalid tools/call params: unknown field %q", k)}}
		}
	}
	rawName, okName := topFields["name"]
	var toolName string
	if !okName || len(trimJSONWhitespace(rawName)) == 0 || trimJSONWhitespace(rawName)[0] != '"' || json.Unmarshal(rawName, &toolName) != nil || strings.TrimSpace(toolName) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: name must be a non-empty string"}}
	}
	rawArgs := topFields["arguments"]

	switch toolName {
	case "enaire_check_location":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"lat": true, "lon": true, "radius": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		latRaw, okLat := fields["lat"]
		lonRaw, okLon := fields["lon"]
		if !okLat || !okLon {
			return invalidParamsError(id, "lat and lon are required")
		}
		lat, err := decodeDecimalInRange(latRaw, -90, 90, "lat")
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		lon, err := decodeDecimalInRange(lonRaw, -180, 180, "lon")
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		rad := 0.0
		if r, ok := fields["radius"]; ok {
			rad, err = decodeDecimalInRange(r, 0, int64(enaire.MaxRadiusMeters), "radius")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		res, err := client.CheckLocation(ctx, lat, lon, rad)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, res, false)

	case "enaire_list_notams":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"lat": true, "lon": true, "radius": true, "fir": true, "search": true, "limit": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		spatial, err := decodeOptionalSpatial(fields)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		opts := enaire.NOTAMQueryOptions{Spatial: spatial, Limit: enaire.DefaultListLimit}
		if r, ok := fields["fir"]; ok {
			opts.FIR, err = decodeString(r, "fir")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			// L02: Match schema ^[A-Za-z]{4}$ strictly (ASCII letters, no whitespace).
			if _, err := enaire.ValidateFIRStrict(opts.FIR); err != nil {
				return mapDomainError(id, err)
			}
		}
		if r, ok := fields["search"]; ok {
			opts.Search, err = decodeString(r, "search")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if strings.TrimSpace(opts.Search) == "" {
				return invalidParamsError(id, "search must not be empty")
			}
			if err := enaire.ValidateSearch(opts.Search); err != nil {
				return mapDomainError(id, err)
			}
		}
		if r, ok := fields["limit"]; ok {
			opts.Limit, err = decodeIntegral(r, "limit", 0, enaire.MaxLimit)
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		res, err := client.ListNOTAMs(ctx, opts)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, res, false)

	case "enaire_list_avisos":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"lat": true, "lon": true, "radius": true, "search": true, "limit": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		spatial, err := decodeOptionalSpatial(fields)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		opts := enaire.AvisoQueryOptions{Spatial: spatial, Limit: enaire.DefaultListLimit}
		if r, ok := fields["search"]; ok {
			opts.Search, err = decodeString(r, "search")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if strings.TrimSpace(opts.Search) == "" {
				return invalidParamsError(id, "search must not be empty")
			}
			if err := enaire.ValidateSearch(opts.Search); err != nil {
				return mapDomainError(id, err)
			}
		}
		if r, ok := fields["limit"]; ok {
			opts.Limit, err = decodeIntegral(r, "limit", 0, enaire.MaxLimit)
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		res, err := client.ListAvisos(ctx, opts)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, res, false)

	case "enaire_list_zones":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"lat": true, "lon": true, "radius": true, "type": true, "search": true, "limit": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		spatial, err := decodeOptionalSpatial(fields)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		opts := enaire.ZoneQueryOptions{Spatial: spatial, Limit: enaire.DefaultListLimit}
		if r, ok := fields["type"]; ok {
			opts.Type, err = decodeString(r, "type")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if strings.TrimSpace(opts.Type) == "" {
				return invalidParamsError(id, "type must not be empty")
			}
			if err := enaire.ValidateZoneType(opts.Type); err != nil {
				return mapDomainError(id, err)
			}
		}
		if r, ok := fields["search"]; ok {
			opts.Search, err = decodeString(r, "search")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if strings.TrimSpace(opts.Search) == "" {
				return invalidParamsError(id, "search must not be empty")
			}
			if err := enaire.ValidateSearch(opts.Search); err != nil {
				return mapDomainError(id, err)
			}
		}
		if r, ok := fields["limit"]; ok {
			opts.Limit, err = decodeIntegral(r, "limit", 0, enaire.MaxLimit)
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		res, err := client.ListZones(ctx, opts)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, res, false)

	case "enaire_list_infra":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"lat": true, "lon": true, "radius": true, "search": true, "limit": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		spatial, err := decodeOptionalSpatial(fields)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		opts := enaire.InfraQueryOptions{Spatial: spatial, Limit: enaire.DefaultListLimit}
		if r, ok := fields["search"]; ok {
			opts.Search, err = decodeString(r, "search")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if strings.TrimSpace(opts.Search) == "" {
				return invalidParamsError(id, "search must not be empty")
			}
			if err := enaire.ValidateSearch(opts.Search); err != nil {
				return mapDomainError(id, err)
			}
		}
		if r, ok := fields["limit"]; ok {
			opts.Limit, err = decodeIntegral(r, "limit", 0, enaire.MaxLimit)
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		res, err := client.ListInfra(ctx, opts)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, res, false)

	default:
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", toolName)}}
	}
}
