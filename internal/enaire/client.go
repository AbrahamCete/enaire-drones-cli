package enaire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// DefaultBaseURL is the official ENAIRE Drones ArcGIS REST services root.
	DefaultBaseURL = "https://servais.enaire.es/insignias/rest/services"

	// Verified read-only ArcGIS REST layer query paths under DefaultBaseURL.
	LayerNOTAMs          = "/NOTAM/NOTAM_UAS_APP_V3/MapServer/1/query"
	LayerEACFIZ          = "/NSF/Drones_ZG_Aero_V3/MapServer/1/query"
	LayerAvisos          = "/NSF/Drones_ZG_Aero_V3/MapServer/2/query"
	LayerAerodromos      = "/NSF/Drones_ZG_Aero_V3/MapServer/6/query"
	LayerRestrictedZones = "/NSF/Drones_ZG_Aero_V3/MapServer/10/query"
	LayerInfra           = "/NSF/Drones_ZG_Infra_V0/MapServer/11/query"
	LayerUrban           = "/NSF/Drones_ZG_Urbano_V0/MapServer/11/query"

	notamOutFields = "OBJECTID,GFID,notamId,fir,itemA,itemB,itemBstr,itemC,itemCstr,itemD,itemE,itemF,itemG,qcode,icaroCreationTime,LOWER_VAL,UPPER_VAL,LOWER_VAL_AGL,incidenceType,areaSactaName,FLYING_LEVELS_DESC,DESCRIPTION"
	avisoOutFields = "OBJECTID,GFID,IDENT_TXT,NAME_TXT,TYPE_CODE,ACTIVITY,WORKHR_CODE,WORKHRRMK_TXT,NIVEL_INF,NIVEL_SUP,DISTVERTLOWER_VAL,DISTVERTLOWER_UOM,DISTVERTLOWER_CODE,DISTVERTUPPER_VAL,DISTVERTUPPER_UOM,DISTVERTUPPER_CODE,LOWER_VAL,UPPER_VAL,LASTMOD_DATE,REMARKS_TXT,REMARKS_TXT_en"
	zoneOutFields  = "OBJECTID,GFID,IDENT_TXT,NAME_TXT,TYPE_CODE,ACTIVITY,WORKHR_CODE,WORKHRRMK_TXT,NIVEL_INF,NIVEL_SUP,DISTVERTLOWER_VAL,DISTVERTLOWER_UOM,DISTVERTLOWER_CODE,DISTVERTUPPER_VAL,DISTVERTUPPER_UOM,DISTVERTUPPER_CODE,LOWER_VAL,UPPER_VAL,PHONE,EMAIL,URL,CONTACTO,LASTMOD_DATE,REMARKS_TXT,REMARKS_TXT_en"
	infraOutFields = "OBJECTID,GFID,identifier,name,type,type_code,reasons,otherReasonInfo,purpose,lower,upper,lowerReference,upperReference,name_authority,contactName,email,phone,siteURL,CONTACTO,REMARKS_TXT,REMARKS_TXT_en"
	urbanOutFields = "OBJECTID,NAME_TXT,TYPE_CODE,TIPO,REMARKS_TXT,REMARKS_TXT_en"

	defaultHTTPTimeout = 25 * time.Second
	defaultRetryDelay  = 400 * time.Millisecond
	maxRetryAfterSecs  = 5
	maxRetryAfterDelay = time.Duration(maxRetryAfterSecs) * time.Second
	maxRedirects       = 4
	maxResponseBytes   = 32 << 20 // 32 MiB decompressed cap
	maxPaginationPages = 6        // covers >24k infra records (4k/page) deterministically while remaining bounded
	userAgent          = "enaire-drones-cli/0.1 (+https://github.com/AbrahamCete/enaire-drones-cli)"
)

type nonRetryableError struct {
	err error
}

func (e *nonRetryableError) Error() string { return e.err.Error() }
func (e *nonRetryableError) Unwrap() error { return e.err }

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithBaseURL overrides the upstream ArcGIS services root (loopback-only when coming from env).
func WithBaseURL(raw string) ClientOption {
	return func(c *Client) {
		c.baseURL = strings.TrimRight(strings.TrimSpace(raw), "/")
	}
}

// WithHTTPClient injects a custom *http.Client (tests/custom transport).
func WithHTTPClient(hc *http.Client) ClientOption {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithRetryDelay overrides the transient retry backoff (0 disables sleep in tests).
func WithRetryDelay(d time.Duration) ClientOption {
	return func(c *Client) {
		if d >= 0 {
			c.retryDelay = d
		}
	}
}

// WithNowFunc overrides the clock for deterministic tests.
func WithNowFunc(fn func() time.Time) ClientOption {
	return func(c *Client) {
		if fn != nil {
			c.nowFunc = fn
		}
	}
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// ValidateLoopbackBaseURL strictly validates an ENAIRE_DRONES_BASE_URL override for local testing only.
// Rejects non-loopback hosts, Unicode lookalikes, unbracketed IPv6 authorities, IPv6 zones,
// userinfo, queries, ForceQuery, fragments, empty ports, and invalid ports.
func ValidateLoopbackBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &ValidationError{Message: "ENAIRE_DRONES_BASE_URL must not be empty"}
	}
	if strings.Contains(trimmed, "#") {
		return "", &ValidationError{Message: "ENAIRE_DRONES_BASE_URL must not contain a fragment"}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", &ValidationError{Message: "ENAIRE_DRONES_BASE_URL is not a valid URL"}
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", &ValidationError{Message: "ENAIRE_DRONES_BASE_URL must use http or https"}
	}
	if u.User != nil {
		return "", &ValidationError{Message: "ENAIRE_DRONES_BASE_URL must not include credentials"}
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", &ValidationError{Message: "ENAIRE_DRONES_BASE_URL must not include query parameters"}
	}
	if u.Fragment != "" {
		return "", &ValidationError{Message: "ENAIRE_DRONES_BASE_URL must not include a fragment"}
	}
	if u.Host == "" {
		return "", &ValidationError{Message: "ENAIRE_DRONES_BASE_URL must include a loopback host"}
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", &ValidationError{Message: "ENAIRE_DRONES_BASE_URL must not contain an empty port"}
	}
	if strings.Count(u.Host, ":") > 1 && !strings.HasPrefix(u.Host, "[") {
		return "", &ValidationError{Message: "ENAIRE_DRONES_BASE_URL IPv6 addresses must be enclosed in brackets"}
	}
	host := u.Hostname()
	port := u.Port()
	if port != "" {
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 {
			return "", &ValidationError{Message: "ENAIRE_DRONES_BASE_URL has an invalid port"}
		}
	}
	if !isLoopbackHost(host) {
		return "", &ValidationError{Message: "ENAIRE_DRONES_BASE_URL is restricted to loopback hosts (localhost, 127.0.0.1, ::1)"}
	}
	canonicalHost := host
	if equalFoldASCII(host, "localhost") {
		canonicalHost = "localhost"
	}
	if port != "" {
		u.Host = net.JoinHostPort(canonicalHost, port)
	} else if strings.Contains(canonicalHost, ":") {
		u.Host = "[" + canonicalHost + "]"
	} else {
		u.Host = canonicalHost
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func isLoopbackHost(host string) bool {
	if equalFoldASCII(host, "localhost") {
		return true
	}
	if strings.Contains(host, "%") {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Client is a hardened read-only HTTP GET client for ENAIRE Drones ArcGIS REST layers.
type Client struct {
	baseURL    string
	httpClient *http.Client
	retryDelay time.Duration
	nowFunc    func() time.Time
}

// NewClient constructs a hardened read-only ENAIRE Drones client.
func NewClient(opts ...ClientOption) *Client {
	c := &Client{
		baseURL:    DefaultBaseURL,
		retryDelay: defaultRetryDelay,
		nowFunc:    time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	if c.httpClient == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		if parsedBase, err := url.Parse(c.baseURL); err == nil && isLoopbackHost(parsedBase.Hostname()) {
			tr.Proxy = nil
		}
		c.httpClient = &http.Client{
			Transport:     tr,
			CheckRedirect: makeRedirectChecker(c.baseURL),
		}
	} else {
		cloned := *c.httpClient
		cloned.CheckRedirect = makeRedirectChecker(c.baseURL)
		c.httpClient = &cloned
	}
	return c
}

func canonicalPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if equalFoldASCII(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func makeRedirectChecker(baseRaw string) func(req *http.Request, via []*http.Request) error {
	baseU, _ := url.Parse(baseRaw)
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream exceeded redirect limit"}}
		}
		orig := baseU
		if orig == nil && len(via) > 0 {
			orig = via[0].URL
		}
		if orig == nil || req.URL == nil {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect target could not be verified"}}
		}
		if !equalFoldASCII(orig.Scheme, req.URL.Scheme) {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream attempted cross-scheme redirect (blocked)"}}
		}
		if !equalFoldASCII(orig.Hostname(), req.URL.Hostname()) || canonicalPort(orig) != canonicalPort(req.URL) {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream attempted cross-origin redirect (blocked)"}}
		}
		if req.URL.User != nil {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect contained credentials (blocked)"}}
		}
		return nil
	}
}

func (c *Client) buildQueryURL(layerPath, outFields string, spatial *SpatialQuery, recordCount, offset int, ordered bool) string {
	q := url.Values{}
	q.Set("f", "json")
	q.Set("returnGeometry", "false")
	q.Set("outFields", outFields)
	if spatial != nil {
		q.Set("geometry", fmt.Sprintf("%s,%s", formatFloatCompact(spatial.Lon), formatFloatCompact(spatial.Lat)))
		q.Set("geometryType", "esriGeometryPoint")
		q.Set("inSR", "4326")
		q.Set("spatialRel", "esriSpatialRelIntersects")
		if spatial.RadiusMeters > 0 {
			q.Set("distance", formatFloatCompact(spatial.RadiusMeters))
			q.Set("units", "esriSRUnit_Meter")
		}
	} else {
		q.Set("where", "1=1")
	}
	if ordered || offset > 0 {
		q.Set("orderByFields", "OBJECTID ASC")
	}
	if offset > 0 {
		q.Set("resultOffset", strconv.Itoa(offset))
	}
	if recordCount > 0 {
		q.Set("resultRecordCount", strconv.Itoa(recordCount))
	}
	return c.baseURL + layerPath + "?" + q.Encode()
}

// decodeJSONObjectStrict decodes a JSON object checking exact duplicate keys and rejecting trailing tokens.
func decodeJSONObjectStrict(raw []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("expected JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("expected string key")
		}
		if _, dup := fields[key]; dup {
			return nil, fmt.Errorf("duplicate key %q", key)
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		fields[key] = val
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, errors.New("unterminated JSON object")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("unexpected trailing tokens")
	}
	return fields, nil
}

// parseArcGISResponse strictly validates an ArcGIS feature-set or error JSON response (H01).
// Rejects missing/null features, duplicate/case-folded aliases of recognized keys, null feature rows,
// missing/null attributes, and missing/non-integral OBJECTID, while allowing empty [] and extra metadata.
func parseArcGISResponse[T any](body []byte, routeLabel string) ([]arcGISFeature[T], []int64, bool, error) {
	top, err := decodeJSONObjectStrict(body)
	if err != nil {
		return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned invalid JSON object", routeLabel)}
	}

	var (
		hasError    bool
		errorRaw    json.RawMessage
		hasFeatures bool
		featuresRaw json.RawMessage
		hasExceeded bool
		exceededRaw json.RawMessage
	)

	for k, v := range top {
		lower := strings.ToLower(k)
		switch lower {
		case "error":
			if hasError || k != "error" {
				return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned ambiguous error field", routeLabel)}
			}
			hasError = true
			errorRaw = trimJSONWhitespace(v)
		case "features":
			if hasFeatures || k != "features" {
				return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned ambiguous features field", routeLabel)}
			}
			hasFeatures = true
			featuresRaw = trimJSONWhitespace(v)
		case "exceededtransferlimit":
			if hasExceeded || k != "exceededTransferLimit" {
				return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned ambiguous exceededTransferLimit field", routeLabel)}
			}
			hasExceeded = true
			exceededRaw = trimJSONWhitespace(v)
		}
	}

	if hasError {
		if hasFeatures || len(errorRaw) == 0 || errorRaw[0] != '{' {
			return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned malformed error response", routeLabel)}
		}
		if _, err := decodeJSONObjectStrict(errorRaw); err != nil {
			return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned malformed error object", routeLabel)}
		}
		var arcErr arcGISError
		if err := json.Unmarshal(errorRaw, &arcErr); err != nil {
			return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned unreadable ArcGIS error", routeLabel)}
		}
		msg := strings.TrimSpace(arcErr.Message)
		if msg == "" {
			msg = "ArcGIS query failed"
		}
		return nil, nil, false, &UpstreamError{
			StatusCode: arcErr.Code,
			Message:    fmt.Sprintf("ENAIRE Drones ArcGIS error on %s (code %d): %s", routeLabel, arcErr.Code, msg),
		}
	}

	if !hasFeatures || len(featuresRaw) == 0 || featuresRaw[0] != '[' {
		return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned missing or non-array features field", routeLabel)}
	}

	exceeded := false
	if hasExceeded {
		if bytes.Equal(exceededRaw, []byte("true")) {
			exceeded = true
		} else if !bytes.Equal(exceededRaw, []byte("false")) {
			return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned non-boolean exceededTransferLimit", routeLabel)}
		}
	}

	var rawElems []json.RawMessage
	if err := json.Unmarshal(featuresRaw, &rawElems); err != nil {
		return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned malformed features array", routeLabel)}
	}

	features := make([]arcGISFeature[T], 0, len(rawElems))
	objectIDs := make([]int64, 0, len(rawElems))

	for idx, el := range rawElems {
		trimmedEl := trimJSONWhitespace(el)
		if len(trimmedEl) == 0 || trimmedEl[0] != '{' {
			return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned non-object feature at index %d", routeLabel, idx)}
		}
		featFields, err := decodeJSONObjectStrict(trimmedEl)
		if err != nil {
			return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned malformed feature at index %d", routeLabel, idx)}
		}
		var (
			hasAttrs bool
			attrsRaw json.RawMessage
		)
		for k, v := range featFields {
			if strings.EqualFold(k, "attributes") {
				if hasAttrs || k != "attributes" {
					return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned ambiguous attributes field at index %d", routeLabel, idx)}
				}
				hasAttrs = true
				attrsRaw = trimJSONWhitespace(v)
			}
		}
		if !hasAttrs || len(attrsRaw) == 0 || attrsRaw[0] != '{' {
			return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned missing or null attributes at index %d", routeLabel, idx)}
		}
		attrFields, err := decodeJSONObjectStrict(attrsRaw)
		if err != nil {
			return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned malformed attributes at index %d", routeLabel, idx)}
		}
		var (
			hasOID bool
			oidRaw json.RawMessage
		)
		for k, v := range attrFields {
			if strings.EqualFold(k, "OBJECTID") {
				if hasOID || k != "OBJECTID" {
					return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned ambiguous OBJECTID at index %d", routeLabel, idx)}
				}
				hasOID = true
				oidRaw = trimJSONWhitespace(v)
			}
		}
		if !hasOID {
			return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned feature missing OBJECTID at index %d", routeLabel, idx)}
		}
		oid, err := ParseExactJSONInt64(oidRaw)
		if err != nil {
			return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned invalid OBJECTID at index %d", routeLabel, idx)}
		}

		var attrs T
		if err := json.Unmarshal(attrsRaw, &attrs); err != nil {
			return nil, nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned invalid attribute types at index %d", routeLabel, idx)}
		}
		features = append(features, arcGISFeature[T]{Attributes: attrs})
		objectIDs = append(objectIDs, oid)
	}

	return features, objectIDs, exceeded, nil
}

func fetchArcGISPage[T any](ctx context.Context, c *Client, layerPath, outFields, routeLabel string, spatial *SpatialQuery, recordCount, offset int, ordered bool) ([]arcGISFeature[T], []int64, bool, error) {
	endpoint := c.buildQueryURL(layerPath, outFields, spatial, recordCount, offset, ordered)
	body, err := c.getJSONObject(ctx, endpoint, routeLabel)
	if err != nil {
		return nil, nil, false, err
	}
	return parseArcGISResponse[T](body, routeLabel)
}

// fetchArcGISLayerPaginated fetches up to maxPaginationPages deterministically using
// orderByFields=OBJECTID ASC and resultOffset when needed (H04).
// If paginate is false, fetches a single page (e.g. fast --limit N without local filters).
// Returns (features, partialScan, exceededTransferLimit, error).
func fetchArcGISLayerPaginated[T any](ctx context.Context, c *Client, layerPath, outFields, routeLabel string, spatial *SpatialQuery, targetLimit int, hasLocalFilter bool) ([]arcGISFeature[T], bool, bool, error) {
	// Fast single-page path when no local filter is set and caller requested a small explicit limit.
	recordCount := 0
	if !hasLocalFilter && targetLimit > 0 {
		recordCount = targetLimit
	}

	all := make([]arcGISFeature[T], 0)
	seen := make(map[int64]struct{})
	offset := 0
	anyExceeded := false

	for page := 0; page < maxPaginationPages; page++ {
		reqCount := 0
		if recordCount > 0 {
			remaining := recordCount - len(all)
			if remaining <= 0 {
				break
			}
			reqCount = remaining
		}
		feats, oids, exceeded, err := fetchArcGISPage[T](ctx, c, layerPath, outFields, routeLabel, spatial, reqCount, offset, true)
		if err != nil {
			return nil, false, false, err
		}
		if exceeded {
			anyExceeded = true
		}

		added := 0
		for i, f := range feats {
			if _, exists := seen[oids[i]]; !exists {
				seen[oids[i]] = struct{}{}
				all = append(all, f)
				added++
			}
		}

		// Complete scan reached if ArcGIS did not exceed transfer limit.
		if !exceeded {
			return all, false, anyExceeded, nil
		}

		// If caller asked for an explicit unfiltered limit and we already gathered enough rows,
		// stop early; mark partialScan=true because upstream reported more records beyond this slice.
		if !hasLocalFilter && targetLimit > 0 && len(all) >= targetLimit {
			return all, true, true, nil
		}

		// Guard against non-advancing or empty pages on a server that ignores resultOffset.
		if len(feats) == 0 || added == 0 {
			return all, true, true, nil
		}

		offset += len(feats)
	}

	// Reached maxPaginationPages while exceededTransferLimit remained true.
	return all, true, true, nil
}

// CheckLocation queries the seven verified ENAIRE Drones layers concurrently for one WGS84 coordinate and radius.
func (c *Client) CheckLocation(ctx context.Context, lat, lon, radiusMeters float64) (*LocationCheckResult, error) {
	if err := ValidateCoordinates(lat, lon); err != nil {
		return nil, err
	}
	if err := ValidateRadius(radiusMeters); err != nil {
		return nil, err
	}

	spatial := &SpatialQuery{Lat: lat, Lon: lon, RadiusMeters: radiusMeters}
	reqCtx, cancelCause := context.WithCancelCause(ctx)
	defer cancelCause(nil)

	var (
		errMu        sync.Mutex
		firstRealErr error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		// Preserve the first non-cancellation failure so a sibling's context.Canceled never masks
		// a 429/403/5xx/ArcGIS error or Retry-After advice (M01).
		if firstRealErr == nil || (errors.Is(firstRealErr, context.Canceled) && !errors.Is(err, context.Canceled)) {
			firstRealErr = err
		}
		errMu.Unlock()
		cancelCause(err)
	}

	var (
		wg sync.WaitGroup

		notamFeats []arcGISFeature[rawNOTAM]
		notamTrunc bool

		avisoFeats []arcGISFeature[rawAvisoOrZone]
		avisoTrunc bool

		zoneFeats []arcGISFeature[rawAvisoOrZone]
		zoneTrunc bool

		aerodromeFeats []arcGISFeature[rawAvisoOrZone]
		aerodromeTrunc bool

		eacFIZFeats []arcGISFeature[rawAvisoOrZone]
		eacFIZTrunc bool

		infraFeats []arcGISFeature[rawInfra]
		infraTrunc bool

		urbanFeats []arcGISFeature[rawUrban]
		urbanTrunc bool
	)

	wg.Add(7)
	go func() {
		defer wg.Done()
		f, _, trunc, err := fetchArcGISPage[rawNOTAM](reqCtx, c, LayerNOTAMs, notamOutFields, "notams", spatial, 0, 0, false)
		if err != nil {
			recordErr(err)
			return
		}
		notamFeats, notamTrunc = f, trunc
	}()
	go func() {
		defer wg.Done()
		f, _, trunc, err := fetchArcGISPage[rawAvisoOrZone](reqCtx, c, LayerAvisos, avisoOutFields, "avisos", spatial, 0, 0, false)
		if err != nil {
			recordErr(err)
			return
		}
		avisoFeats, avisoTrunc = f, trunc
	}()
	go func() {
		defer wg.Done()
		f, _, trunc, err := fetchArcGISPage[rawAvisoOrZone](reqCtx, c, LayerRestrictedZones, zoneOutFields, "restricted_zones", spatial, 0, 0, false)
		if err != nil {
			recordErr(err)
			return
		}
		zoneFeats, zoneTrunc = f, trunc
	}()
	go func() {
		defer wg.Done()
		f, _, trunc, err := fetchArcGISPage[rawAvisoOrZone](reqCtx, c, LayerAerodromos, zoneOutFields, "aerodrome_zones", spatial, 0, 0, false)
		if err != nil {
			recordErr(err)
			return
		}
		aerodromeFeats, aerodromeTrunc = f, trunc
	}()
	go func() {
		defer wg.Done()
		f, _, trunc, err := fetchArcGISPage[rawAvisoOrZone](reqCtx, c, LayerEACFIZ, zoneOutFields, "eac_fiz_zones", spatial, 0, 0, false)
		if err != nil {
			recordErr(err)
			return
		}
		eacFIZFeats, eacFIZTrunc = f, trunc
	}()
	go func() {
		defer wg.Done()
		f, _, trunc, err := fetchArcGISPage[rawInfra](reqCtx, c, LayerInfra, infraOutFields, "infrastructure_zones", spatial, 0, 0, false)
		if err != nil {
			recordErr(err)
			return
		}
		infraFeats, infraTrunc = f, trunc
	}()
	go func() {
		defer wg.Done()
		f, _, trunc, err := fetchArcGISPage[rawUrban](reqCtx, c, LayerUrban, urbanOutFields, "urban_notices", spatial, 0, 0, false)
		if err != nil {
			recordErr(err)
			return
		}
		urbanFeats, urbanTrunc = f, trunc
	}()
	wg.Wait()

	if firstRealErr != nil {
		if ctx.Err() != nil && errors.Is(firstRealErr, context.Canceled) {
			return nil, ctx.Err()
		}
		return nil, firstRealErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	now := c.nowFunc()
	notams := normalizeNOTAMs(notamFeats, now)
	avisos := normalizeAvisos(avisoFeats)
	zones := normalizeZones(zoneFeats)
	aerodromeZones := normalizeZones(aerodromeFeats)
	eacFIZZones := normalizeZones(eacFIZFeats)
	infra := normalizeInfra(infraFeats)
	urban := normalizeUrban(urbanFeats)

	var (
		notamsInWindow            int
		notamsScheduleUnevaluated int
		notamsFuture              int
		notamsExpired             int
		notamsCurrentOrUnknown    int
	)
	for _, n := range notams {
		switch n.TemporalStatus {
		case "in_window":
			notamsInWindow++
			notamsCurrentOrUnknown++
		case "in_window_schedule_unevaluated":
			notamsScheduleUnevaluated++
			notamsCurrentOrUnknown++
		case "future":
			notamsFuture++
		case "expired":
			notamsExpired++
		default:
			notamsCurrentOrUnknown++
		}
	}

	var truncatedLayers []string
	if notamTrunc {
		truncatedLayers = append(truncatedLayers, "notams")
	}
	if avisoTrunc {
		truncatedLayers = append(truncatedLayers, "avisos")
	}
	if zoneTrunc {
		truncatedLayers = append(truncatedLayers, "restricted_zones")
	}
	if aerodromeTrunc {
		truncatedLayers = append(truncatedLayers, "aerodrome_zones")
	}
	if eacFIZTrunc {
		truncatedLayers = append(truncatedLayers, "eac_fiz_zones")
	}
	if infraTrunc {
		truncatedLayers = append(truncatedLayers, "infrastructure_zones")
	}
	if urbanTrunc {
		truncatedLayers = append(truncatedLayers, "urban_notices")
	}

	queriedCopy := append([]string(nil), QueriedCheckLayers...)
	omittedCopy := append([]string(nil), OmittedCheckLayers...)

	var warnings []string
	if len(truncatedLayers) > 0 {
		if radiusMeters == 0 {
			warnings = append(warnings, fmt.Sprintf("ArcGIS transfer limit exceeded on layer(s): %s; results are incomplete even at exact point (radius 0m)", strings.Join(truncatedLayers, ", ")))
		} else {
			warnings = append(warnings, fmt.Sprintf("ArcGIS transfer limit exceeded on layer(s): %s; results are incomplete (try reducing --radius)", strings.Join(truncatedLayers, ", ")))
		}
	}
	if notamsScheduleUnevaluated > 0 {
		warnings = append(warnings, fmt.Sprintf("%d intersecting NOTAM(s) have an active date window with an item D schedule that is not automatically evaluated", notamsScheduleUnevaluated))
	}
	if len(avisos) > 0 {
		warnings = append(warnings, fmt.Sprintf("%d operational aviso(s) intersect this area (may include PROHIBIDO VFR, danger areas, or sensitive fauna notices); avisos are reported separately and do not set has_restrictions by themselves — inspect avisos carefully", len(avisos)))
	}

	// Do not equate future/expired NOTAMs or advisory avisos with current restrictions,
	// and never assert has_restrictions=false while any restriction-bearing layer is truncated
	// OR while unqueried safety/regulatory layers remain in omitted_layers (serialize null instead).
	restrictionFound := len(zones) > 0 || len(aerodromeZones) > 0 || len(eacFIZZones) > 0 || len(infra) > 0 || notamsCurrentOrUnknown > 0
	restrictionLayerIncomplete := zoneTrunc || aerodromeTrunc || eacFIZTrunc || infraTrunc || notamTrunc
	hasOmittedLayers := len(omittedCopy) > 0
	var hasRestrictions *bool
	if restrictionFound {
		v := true
		hasRestrictions = &v
	} else if !restrictionLayerIncomplete && !hasOmittedLayers {
		v := false
		hasRestrictions = &v
	}

	if !restrictionFound && hasOmittedLayers {
		warnings = append(warnings, fmt.Sprintf("No restrictions matched in the %d queried layers, but unqueried layers remain omitted (%s); has_restrictions is null (unknown) and never guarantees flight authorization", len(queriedCopy), strings.Join(omittedCopy, ", ")))
	}

	var urbanApplicable *bool
	if len(urban) > 0 {
		v := true
		urbanApplicable = &v
	} else if !urbanTrunc {
		v := false
		urbanApplicable = &v
	}

	checkStatus := "no_matches_in_queried_layers"
	if hasOmittedLayers {
		checkStatus = "no_matches_in_queried_layers_partial_coverage"
	}
	switch {
	case restrictionFound && len(truncatedLayers) > 0:
		checkStatus = "restrictions_found_partial"
	case restrictionFound:
		checkStatus = "restrictions_found"
	case restrictionLayerIncomplete || avisoTrunc || urbanTrunc:
		checkStatus = "incomplete"
	case notamsFuture > 0 || len(avisos) > 0:
		if hasOmittedLayers {
			checkStatus = "notices_or_future_only_partial_coverage"
		} else {
			checkStatus = "notices_or_future_only"
		}
	}

	return &LocationCheckResult{
		Latitude:              lat,
		Longitude:             lon,
		RadiusMeters:          radiusMeters,
		RetrievedAt:           now.In(locMadrid).Format(time.RFC3339),
		CheckStatus:           checkStatus,
		HasRestrictions:       hasRestrictions,
		UrbanNoticeApplicable: urbanApplicable,
		QueriedLayers:         queriedCopy,
		OmittedLayers:         omittedCopy,
		Counts: LocationCheckCounts{
			NOTAMs:                    len(notams),
			NOTAMsInWindow:            notamsInWindow,
			NOTAMsScheduleUnevaluated: notamsScheduleUnevaluated,
			NOTAMsFuture:              notamsFuture,
			NOTAMsExpired:             notamsExpired,
			Avisos:                    len(avisos),
			RestrictedZones:           len(zones),
			AerodromeZones:            len(aerodromeZones),
			EACFIZZones:               len(eacFIZZones),
			InfrastructureZones:       len(infra),
			UrbanNotices:              len(urban),
		},
		Truncated:           len(truncatedLayers) > 0,
		TruncatedLayers:     truncatedLayers,
		NOTAMs:              notams,
		Avisos:              avisos,
		RestrictedZones:     zones,
		AerodromeZones:      aerodromeZones,
		EACFIZZones:         eacFIZZones,
		InfrastructureZones: infra,
		UrbanNotices:        urban,
		Warnings:            warnings,
		Disclaimer:          LegalDisclaimer,
		Source:              sourceENAIRE,
	}, nil
}

// ListNOTAMs returns published UAS NOTAMs, optionally filtered by spatial point+radius, FIR, search, and limit.
func (c *Client) ListNOTAMs(ctx context.Context, opts NOTAMQueryOptions) (*NOTAMListResult, error) {
	if err := ValidateSpatialQuery(opts.Spatial); err != nil {
		return nil, err
	}
	var fir string
	if opts.FIR != "" {
		var err error
		fir, err = ValidateFIR(opts.FIR)
		if err != nil {
			return nil, err
		}
	}
	if err := ValidateSearch(opts.Search); err != nil {
		return nil, err
	}
	if err := ValidateLimit(opts.Limit); err != nil {
		return nil, err
	}

	hasFilter := fir != "" || opts.Search != ""
	feats, partialScan, exceeded, err := fetchArcGISLayerPaginated[rawNOTAM](ctx, c, LayerNOTAMs, notamOutFields, "notams", opts.Spatial, opts.Limit, hasFilter)
	if err != nil {
		return nil, err
	}
	now := c.nowFunc()
	all := normalizeNOTAMs(feats, now)

	filtered := make([]NOTAM, 0, len(all))
	for _, n := range all {
		if fir != "" && !strings.EqualFold(n.FIR, fir) {
			continue
		}
		if opts.Search != "" && !matchesFolded(opts.Search, n.NotamID, n.FIR, n.ItemA, n.ItemE, n.AreaName, n.QCode) {
			continue
		}
		filtered = append(filtered, n)
	}

	observed := len(filtered)
	var totalMatching *int
	if !partialScan {
		v := observed
		totalMatching = &v
	}
	limitApplied := false
	if opts.Limit > 0 && len(filtered) > opts.Limit {
		filtered = filtered[:opts.Limit]
		limitApplied = true
	}

	var warnings []string
	if partialScan {
		warnings = append(warnings, "Upstream scan was partial (ArcGIS transfer limit reached); observed_matching is a lower bound over scanned records only")
	}

	return &NOTAMListResult{
		Layer:                 "NOTAM/NOTAM_UAS_APP_V3/MapServer/1",
		RetrievedAt:           now.In(locMadrid).Format(time.RFC3339),
		Spatial:               opts.Spatial,
		FilterFIR:             fir,
		FilterSearch:          strings.TrimSpace(opts.Search),
		TotalMatching:         totalMatching,
		ObservedMatching:      observed,
		Count:                 len(filtered),
		PartialScan:           partialScan,
		LimitApplied:          limitApplied,
		Truncated:             partialScan || limitApplied,
		ExceededTransferLimit: exceeded,
		NOTAMs:                filtered,
		Warnings:              warnings,
		Source:                sourceENAIRE,
	}, nil
}

// ListAvisos returns operational UAS avisos, optionally filtered by spatial point+radius, search, and limit.
func (c *Client) ListAvisos(ctx context.Context, opts AvisoQueryOptions) (*AvisoListResult, error) {
	if err := ValidateSpatialQuery(opts.Spatial); err != nil {
		return nil, err
	}
	if err := ValidateSearch(opts.Search); err != nil {
		return nil, err
	}
	if err := ValidateLimit(opts.Limit); err != nil {
		return nil, err
	}

	hasFilter := opts.Search != ""
	feats, partialScan, exceeded, err := fetchArcGISLayerPaginated[rawAvisoOrZone](ctx, c, LayerAvisos, avisoOutFields, "avisos", opts.Spatial, opts.Limit, hasFilter)
	if err != nil {
		return nil, err
	}
	all := normalizeAvisos(feats)

	filtered := make([]Aviso, 0, len(all))
	for _, a := range all {
		if opts.Search != "" && !matchesFolded(opts.Search, a.Ident, a.Name, a.TypeCode, a.Activity, a.Remarks) {
			continue
		}
		filtered = append(filtered, a)
	}

	observed := len(filtered)
	var totalMatching *int
	if !partialScan {
		v := observed
		totalMatching = &v
	}
	limitApplied := false
	if opts.Limit > 0 && len(filtered) > opts.Limit {
		filtered = filtered[:opts.Limit]
		limitApplied = true
	}

	var warnings []string
	if partialScan {
		warnings = append(warnings, "Upstream scan was partial (ArcGIS transfer limit reached); observed_matching is a lower bound over scanned records only")
	}

	return &AvisoListResult{
		Layer:                 "NSF/Drones_ZG_Aero_V3/MapServer/2",
		RetrievedAt:           c.nowFunc().In(locMadrid).Format(time.RFC3339),
		Spatial:               opts.Spatial,
		FilterSearch:          strings.TrimSpace(opts.Search),
		TotalMatching:         totalMatching,
		ObservedMatching:      observed,
		Count:                 len(filtered),
		PartialScan:           partialScan,
		LimitApplied:          limitApplied,
		Truncated:             partialScan || limitApplied,
		ExceededTransferLimit: exceeded,
		Avisos:                filtered,
		Warnings:              warnings,
		Source:                sourceENAIRE,
	}, nil
}

// ListZones returns restricted UAS geographic zones, optionally filtered by spatial query, type, search, and limit.
func (c *Client) ListZones(ctx context.Context, opts ZoneQueryOptions) (*ZoneListResult, error) {
	if err := ValidateSpatialQuery(opts.Spatial); err != nil {
		return nil, err
	}
	if err := ValidateZoneType(opts.Type); err != nil {
		return nil, err
	}
	if err := ValidateSearch(opts.Search); err != nil {
		return nil, err
	}
	if err := ValidateLimit(opts.Limit); err != nil {
		return nil, err
	}

	hasFilter := opts.Type != "" || opts.Search != ""
	feats, partialScan, exceeded, err := fetchArcGISLayerPaginated[rawAvisoOrZone](ctx, c, LayerRestrictedZones, zoneOutFields, "restricted_zones", opts.Spatial, opts.Limit, hasFilter)
	if err != nil {
		return nil, err
	}
	all := normalizeZones(feats)

	filtered := make([]RestrictedZone, 0, len(all))
	for _, z := range all {
		if opts.Type != "" && !matchesFolded(opts.Type, z.TypeCode) {
			continue
		}
		if opts.Search != "" && !matchesFolded(opts.Search, z.Ident, z.Name, z.TypeCode, z.Activity, z.Remarks) {
			continue
		}
		filtered = append(filtered, z)
	}

	observed := len(filtered)
	var totalMatching *int
	if !partialScan {
		v := observed
		totalMatching = &v
	}
	limitApplied := false
	if opts.Limit > 0 && len(filtered) > opts.Limit {
		filtered = filtered[:opts.Limit]
		limitApplied = true
	}

	var warnings []string
	if partialScan {
		warnings = append(warnings, "Upstream scan was partial (ArcGIS transfer limit reached); observed_matching is a lower bound over scanned records only")
	}

	return &ZoneListResult{
		Layer:                 "NSF/Drones_ZG_Aero_V3/MapServer/10",
		RetrievedAt:           c.nowFunc().In(locMadrid).Format(time.RFC3339),
		Spatial:               opts.Spatial,
		FilterType:            strings.TrimSpace(opts.Type),
		FilterSearch:          strings.TrimSpace(opts.Search),
		TotalMatching:         totalMatching,
		ObservedMatching:      observed,
		Count:                 len(filtered),
		PartialScan:           partialScan,
		LimitApplied:          limitApplied,
		Truncated:             partialScan || limitApplied,
		ExceededTransferLimit: exceeded,
		Zones:                 filtered,
		Warnings:              warnings,
		Source:                sourceENAIRE,
	}, nil
}

// ListInfra returns infrastructure UAS geographic zones, optionally filtered by spatial query, search, and limit.
func (c *Client) ListInfra(ctx context.Context, opts InfraQueryOptions) (*InfraListResult, error) {
	if err := ValidateSpatialQuery(opts.Spatial); err != nil {
		return nil, err
	}
	if err := ValidateSearch(opts.Search); err != nil {
		return nil, err
	}
	if err := ValidateLimit(opts.Limit); err != nil {
		return nil, err
	}

	hasFilter := opts.Search != ""
	feats, partialScan, exceeded, err := fetchArcGISLayerPaginated[rawInfra](ctx, c, LayerInfra, infraOutFields, "infrastructure_zones", opts.Spatial, opts.Limit, hasFilter)
	if err != nil {
		return nil, err
	}
	all := normalizeInfra(feats)

	filtered := make([]InfraZone, 0, len(all))
	for _, z := range all {
		if opts.Search != "" && !matchesFolded(opts.Search, z.Identifier, z.Name, z.TypeCode, z.Type, z.Authority, z.OtherReasonInfo, z.Remarks) {
			continue
		}
		filtered = append(filtered, z)
	}

	observed := len(filtered)
	var totalMatching *int
	if !partialScan {
		v := observed
		totalMatching = &v
	}
	limitApplied := false
	if opts.Limit > 0 && len(filtered) > opts.Limit {
		filtered = filtered[:opts.Limit]
		limitApplied = true
	}

	var warnings []string
	if partialScan {
		warnings = append(warnings, "Upstream scan was partial on ZG_Infraestructuras (ArcGIS transfer limit reached); observed_matching is a lower bound over scanned records only")
	}

	return &InfraListResult{
		Layer:                 "NSF/Drones_ZG_Infra_V0/MapServer/11",
		RetrievedAt:           c.nowFunc().In(locMadrid).Format(time.RFC3339),
		Spatial:               opts.Spatial,
		FilterSearch:          strings.TrimSpace(opts.Search),
		TotalMatching:         totalMatching,
		ObservedMatching:      observed,
		Count:                 len(filtered),
		PartialScan:           partialScan,
		LimitApplied:          limitApplied,
		Truncated:             partialScan || limitApplied,
		ExceededTransferLimit: exceeded,
		InfraZones:            filtered,
		Warnings:              warnings,
		Source:                sourceENAIRE,
	}, nil
}

func (c *Client) getJSONObject(ctx context.Context, endpoint, routeLabel string) ([]byte, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultHTTPTimeout)
		defer cancel()
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		body, retryWait, err := c.doSingleGET(ctx, endpoint, routeLabel)
		if err == nil {
			return body, nil
		}
		lastErr = err

		var nr *nonRetryableError
		if errors.As(err, &nr) {
			return nil, nr.err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt == 0 {
			wait := retryWait
			if wait < 0 {
				return nil, err
			}
			if wait == 0 {
				wait = c.retryDelay
			}
			if wait > 0 {
				if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= wait {
					return nil, err
				}
				timer := time.NewTimer(wait)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				}
			}
		}
	}
	return nil, lastErr
}

func (c *Client) doSingleGET(ctx context.Context, endpoint, routeLabel string) ([]byte, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("failed to build request for %s", routeLabel)}}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, -1, ctx.Err()
		}
		var nr *nonRetryableError
		if errors.As(err, &nr) {
			return nil, -1, nr
		}
		if isMalformedRedirectError(err) {
			return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("upstream returned malformed redirect target on %s", routeLabel)}}
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return nil, 0, context.DeadlineExceeded
		}
		return nil, 0, &UpstreamError{Message: fmt.Sprintf("network error fetching %s", routeLabel)}
	}
	defer resp.Body.Close()

	// Classify 403/429 immediately at headers without reading body or retrying.
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		ra := strings.TrimSpace(resp.Header.Get("Retry-After"))
		return nil, -1, &nonRetryableError{err: &UpstreamError{
			StatusCode: resp.StatusCode,
			Blocked:    true,
			RetryAfter: ra,
			Message:    fmt.Sprintf("ENAIRE Drones blocked or rate-limited %s (HTTP %d)", routeLabel, resp.StatusCode),
		}}
	}

	if resp.StatusCode == http.StatusServiceUnavailable {
		ra := strings.TrimSpace(resp.Header.Get("Retry-After"))
		wait, ok := parseBoundedRetryAfter(ra, c.nowFunc())
		if !ok {
			return nil, -1, &nonRetryableError{err: &UpstreamError{
				StatusCode: resp.StatusCode,
				RetryAfter: ra,
				Message:    fmt.Sprintf("ENAIRE Drones service unavailable on %s (HTTP 503)", routeLabel),
			}}
		}
		return nil, wait, &UpstreamError{
			StatusCode: resp.StatusCode,
			RetryAfter: ra,
			Message:    fmt.Sprintf("ENAIRE Drones service unavailable on %s (HTTP 503)", routeLabel),
		}
	}

	if resp.StatusCode == http.StatusInternalServerError || resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusGatewayTimeout {
		return nil, 0, &UpstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("ENAIRE Drones upstream server error on %s (HTTP %d)", routeLabel, resp.StatusCode),
		}
	}

	if resp.StatusCode != http.StatusOK {
		return nil, -1, &nonRetryableError{err: &UpstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("ENAIRE Drones returned unexpected HTTP %d on %s", resp.StatusCode, routeLabel),
		}}
	}

	limited := io.LimitReader(resp.Body, maxResponseBytes+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		if ctx.Err() != nil {
			return nil, -1, ctx.Err()
		}
		return nil, 0, &UpstreamError{Message: fmt.Sprintf("interrupted response reading %s", routeLabel)}
	}
	if len(body) > maxResponseBytes {
		return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones response for %s exceeded %d-byte safety limit", routeLabel, maxResponseBytes)}}
	}
	if !utf8.Valid(body) {
		return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones response for %s contained invalid UTF-8", routeLabel)}}
	}

	trimmed := trimJSONWhitespace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones response for %s was not a valid JSON object", routeLabel)}}
	}
	return trimmed, 0, nil
}

func trimJSONWhitespace(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\t' || b[start] == '\r' || b[start] == '\n') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\r' || b[end-1] == '\n') {
		end--
	}
	return b[start:end]
}

func isMalformedRedirectError(err error) bool {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		msg := strings.ToLower(urlErr.Err.Error())
		if strings.Contains(msg, "location") || strings.Contains(msg, "invalid url escape") || strings.Contains(msg, "missing protocol scheme") || strings.Contains(msg, "invalid port") {
			return true
		}
	}
	return false
}

// parseBoundedRetryAfter parses RFC 9110 Retry-After (unsigned delay-seconds or HTTP-date).
func parseBoundedRetryAfter(val string, now time.Time) (time.Duration, bool) {
	if val == "" {
		return 0, true
	}
	allDigits := true
	for i := 0; i < len(val); i++ {
		if val[i] < '0' || val[i] > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		secs, err := strconv.ParseUint(val, 10, 64)
		if err != nil || secs > maxRetryAfterSecs {
			return -1, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(val); err == nil {
		d := t.Sub(now)
		if d < 0 {
			return 0, true
		}
		if d > maxRetryAfterDelay {
			return -1, false
		}
		return d, true
	}
	return -1, false
}
