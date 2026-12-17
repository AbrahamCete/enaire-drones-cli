package enaire

import (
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
	LayerAvisos          = "/NSF/Drones_ZG_Aero_V3/MapServer/2/query"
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

func (c *Client) buildQueryURL(layerPath, outFields string, spatial *SpatialQuery, recordCount int) string {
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
	if recordCount > 0 {
		q.Set("resultRecordCount", strconv.Itoa(recordCount))
	}
	return c.baseURL + layerPath + "?" + q.Encode()
}

func fetchArcGISLayer[T any](ctx context.Context, c *Client, layerPath, outFields, routeLabel string, spatial *SpatialQuery, recordCount int) ([]arcGISFeature[T], bool, error) {
	endpoint := c.buildQueryURL(layerPath, outFields, spatial, recordCount)
	body, err := c.getJSONObject(ctx, endpoint, routeLabel)
	if err != nil {
		return nil, false, err
	}
	var parsed arcGISResponse[T]
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, false, &UpstreamError{Message: fmt.Sprintf("ENAIRE Drones endpoint (%s) returned invalid JSON schema", routeLabel)}
	}
	if parsed.Error != nil {
		msg := strings.TrimSpace(parsed.Error.Message)
		if msg == "" {
			msg = "ArcGIS query failed"
		}
		return nil, false, &UpstreamError{
			StatusCode: parsed.Error.Code,
			Message:    fmt.Sprintf("ENAIRE Drones ArcGIS error on %s (code %d): %s", routeLabel, parsed.Error.Code, msg),
		}
	}
	return parsed.Features, parsed.ExceededTransferLimit, nil
}

// CheckLocation queries all 5 verified ENAIRE Drones layers concurrently for one WGS84 coordinate and radius.
func (c *Client) CheckLocation(ctx context.Context, lat, lon, radiusMeters float64) (*LocationCheckResult, error) {
	if err := ValidateCoordinates(lat, lon); err != nil {
		return nil, err
	}
	if err := ValidateRadius(radiusMeters); err != nil {
		return nil, err
	}

	spatial := &SpatialQuery{Lat: lat, Lon: lon, RadiusMeters: radiusMeters}
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg sync.WaitGroup

		notamFeats []arcGISFeature[rawNOTAM]
		notamTrunc bool
		notamErr   error

		avisoFeats []arcGISFeature[rawAvisoOrZone]
		avisoTrunc bool
		avisoErr   error

		zoneFeats []arcGISFeature[rawAvisoOrZone]
		zoneTrunc bool
		zoneErr   error

		infraFeats []arcGISFeature[rawInfra]
		infraTrunc bool
		infraErr   error

		urbanFeats []arcGISFeature[rawUrban]
		urbanTrunc bool
		urbanErr   error
	)

	wg.Add(5)
	go func() {
		defer wg.Done()
		notamFeats, notamTrunc, notamErr = fetchArcGISLayer[rawNOTAM](reqCtx, c, LayerNOTAMs, notamOutFields, "notams", spatial, 0)
		if notamErr != nil {
			cancel()
		}
	}()
	go func() {
		defer wg.Done()
		avisoFeats, avisoTrunc, avisoErr = fetchArcGISLayer[rawAvisoOrZone](reqCtx, c, LayerAvisos, avisoOutFields, "avisos", spatial, 0)
		if avisoErr != nil {
			cancel()
		}
	}()
	go func() {
		defer wg.Done()
		zoneFeats, zoneTrunc, zoneErr = fetchArcGISLayer[rawAvisoOrZone](reqCtx, c, LayerRestrictedZones, zoneOutFields, "restricted_zones", spatial, 0)
		if zoneErr != nil {
			cancel()
		}
	}()
	go func() {
		defer wg.Done()
		infraFeats, infraTrunc, infraErr = fetchArcGISLayer[rawInfra](reqCtx, c, LayerInfra, infraOutFields, "infrastructure_zones", spatial, 0)
		if infraErr != nil {
			cancel()
		}
	}()
	go func() {
		defer wg.Done()
		urbanFeats, urbanTrunc, urbanErr = fetchArcGISLayer[rawUrban](reqCtx, c, LayerUrban, urbanOutFields, "urban_notices", spatial, 0)
		if urbanErr != nil {
			cancel()
		}
	}()
	wg.Wait()

	for _, err := range []error{notamErr, avisoErr, zoneErr, infraErr, urbanErr} {
		if err != nil {
			return nil, err
		}
	}

	notams := normalizeNOTAMs(notamFeats)
	avisos := normalizeAvisos(avisoFeats)
	zones := normalizeZones(zoneFeats)
	infra := normalizeInfra(infraFeats)
	urban := normalizeUrban(urbanFeats)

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
	if infraTrunc {
		truncatedLayers = append(truncatedLayers, "infrastructure_zones")
	}
	if urbanTrunc {
		truncatedLayers = append(truncatedLayers, "urban_notices")
	}

	var warnings []string
	if len(truncatedLayers) > 0 {
		warnings = append(warnings, fmt.Sprintf("ArcGIS transfer limit exceeded on layer(s): %s; reduce --radius for complete results", strings.Join(truncatedLayers, ", ")))
	}

	hasRestrictions := len(notams) > 0 || len(avisos) > 0 || len(zones) > 0 || len(infra) > 0

	return &LocationCheckResult{
		Latitude:              lat,
		Longitude:             lon,
		RadiusMeters:          radiusMeters,
		RetrievedAt:           c.nowFunc().In(locMadrid).Format(time.RFC3339),
		HasRestrictions:       hasRestrictions,
		UrbanNoticeApplicable: len(urban) > 0,
		Counts: LocationCheckCounts{
			NOTAMs:              len(notams),
			Avisos:              len(avisos),
			RestrictedZones:     len(zones),
			InfrastructureZones: len(infra),
			UrbanNotices:        len(urban),
		},
		Truncated:           len(truncatedLayers) > 0,
		TruncatedLayers:     truncatedLayers,
		NOTAMs:              notams,
		Avisos:              avisos,
		RestrictedZones:     zones,
		InfrastructureZones: infra,
		UrbanNotices:        urban,
		Warnings:            warnings,
		Disclaimer:          LegalDisclaimer,
		Source:              sourceENAIRE,
	}, nil
}

// ListNOTAMs returns active UAS NOTAMs, optionally filtered by spatial point+radius, FIR, search, and limit.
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

	recordCount := 0
	if fir == "" && opts.Search == "" && opts.Limit > 0 {
		recordCount = opts.Limit
	}
	feats, exceeded, err := fetchArcGISLayer[rawNOTAM](ctx, c, LayerNOTAMs, notamOutFields, "notams", opts.Spatial, recordCount)
	if err != nil {
		return nil, err
	}
	all := normalizeNOTAMs(feats)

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

	totalMatching := len(filtered)
	truncated := exceeded
	if opts.Limit > 0 && len(filtered) > opts.Limit {
		filtered = filtered[:opts.Limit]
		truncated = true
	}

	var warnings []string
	if exceeded {
		warnings = append(warnings, "ArcGIS transfer limit reached; results are partial (narrow with --lat/--lon or --radius)")
	}

	return &NOTAMListResult{
		Layer:                 "NOTAM/NOTAM_UAS_APP_V3/MapServer/1",
		RetrievedAt:           c.nowFunc().In(locMadrid).Format(time.RFC3339),
		Spatial:               opts.Spatial,
		FilterFIR:             fir,
		FilterSearch:          strings.TrimSpace(opts.Search),
		TotalMatching:         totalMatching,
		Count:                 len(filtered),
		Truncated:             truncated,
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

	recordCount := 0
	if opts.Search == "" && opts.Limit > 0 {
		recordCount = opts.Limit
	}
	feats, exceeded, err := fetchArcGISLayer[rawAvisoOrZone](ctx, c, LayerAvisos, avisoOutFields, "avisos", opts.Spatial, recordCount)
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

	totalMatching := len(filtered)
	truncated := exceeded
	if opts.Limit > 0 && len(filtered) > opts.Limit {
		filtered = filtered[:opts.Limit]
		truncated = true
	}

	var warnings []string
	if exceeded {
		warnings = append(warnings, "ArcGIS transfer limit reached; results are partial (narrow with --lat/--lon or --radius)")
	}

	return &AvisoListResult{
		Layer:                 "NSF/Drones_ZG_Aero_V3/MapServer/2",
		RetrievedAt:           c.nowFunc().In(locMadrid).Format(time.RFC3339),
		Spatial:               opts.Spatial,
		FilterSearch:          strings.TrimSpace(opts.Search),
		TotalMatching:         totalMatching,
		Count:                 len(filtered),
		Truncated:             truncated,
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

	recordCount := 0
	if opts.Type == "" && opts.Search == "" && opts.Limit > 0 {
		recordCount = opts.Limit
	}
	feats, exceeded, err := fetchArcGISLayer[rawAvisoOrZone](ctx, c, LayerRestrictedZones, zoneOutFields, "restricted_zones", opts.Spatial, recordCount)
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

	totalMatching := len(filtered)
	truncated := exceeded
	if opts.Limit > 0 && len(filtered) > opts.Limit {
		filtered = filtered[:opts.Limit]
		truncated = true
	}

	var warnings []string
	if exceeded {
		warnings = append(warnings, "ArcGIS transfer limit reached; results are partial (narrow with --lat/--lon or --radius)")
	}

	return &ZoneListResult{
		Layer:                 "NSF/Drones_ZG_Aero_V3/MapServer/10",
		RetrievedAt:           c.nowFunc().In(locMadrid).Format(time.RFC3339),
		Spatial:               opts.Spatial,
		FilterType:            strings.TrimSpace(opts.Type),
		FilterSearch:          strings.TrimSpace(opts.Search),
		TotalMatching:         totalMatching,
		Count:                 len(filtered),
		Truncated:             truncated,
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

	recordCount := 0
	if opts.Search == "" && opts.Limit > 0 {
		recordCount = opts.Limit
	}
	feats, exceeded, err := fetchArcGISLayer[rawInfra](ctx, c, LayerInfra, infraOutFields, "infrastructure_zones", opts.Spatial, recordCount)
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

	totalMatching := len(filtered)
	truncated := exceeded
	if opts.Limit > 0 && len(filtered) > opts.Limit {
		filtered = filtered[:opts.Limit]
		truncated = true
	}

	var warnings []string
	if exceeded {
		warnings = append(warnings, "ArcGIS transfer limit reached on ZG_Infraestructuras (~14,000+ records); use --lat/--lon (and --radius) for complete local coverage")
	}

	return &InfraListResult{
		Layer:                 "NSF/Drones_ZG_Infra_V0/MapServer/11",
		RetrievedAt:           c.nowFunc().In(locMadrid).Format(time.RFC3339),
		Spatial:               opts.Spatial,
		FilterSearch:          strings.TrimSpace(opts.Search),
		TotalMatching:         totalMatching,
		Count:                 len(filtered),
		Truncated:             truncated,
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
