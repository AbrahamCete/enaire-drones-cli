package enaire

import (
	"bytes"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
)

const (
	sourceENAIRE = "ENAIRE Drones — ArcGIS REST (servais.enaire.es)"

	// MaxRadiusMeters is the maximum spatial query radius (100 km).
	MaxRadiusMeters = 100000.0

	// MaxLimit is the maximum record limit allowed per query.
	MaxLimit = 5000

	// DefaultListLimit is the default maximum number of items returned by list queries.
	DefaultListLimit = 50

	// ENAIRE Spain FIR/UIR coverage bounds matching Drones_ZG_Aero_V3 MapServer fullExtent (WGS84),
	// covering the Iberian Peninsula, Balearic Islands, Canary Islands, Ceuta, and Melilla.
	CoverageMinLat = 19.0
	CoverageMaxLat = 45.5
	CoverageMinLon = -25.0
	CoverageMaxLon = 6.0

	// LegalDisclaimer states the informational-only scope of the seven queried ENAIRE Drones layers.
	LegalDisclaimer = "Informational summary of seven queried ENAIRE Drones layers (published UAS NOTAMs, operational avisos, restricted UAS zones, aerodrome zones, EAC/FIZ controlled airspace zones, infrastructure zones, and general urban notices). has_restrictions=null or zero matches in queried layers NEVER guarantees it is legal to fly: aeromodelling, photographic-restriction (RVF), protected natural area (ENP), local, and AESA regulatory checks remain omitted, and operational avisos (e.g. PROHIBIDO VFR, danger areas) are reported separately without flipping has_restrictions. Always verify official ENAIRE Drones (drones.enaire.es) and AESA rules before flight."
)

// QueriedCheckLayers lists the seven ArcGIS layers inspected by CheckLocation.
var QueriedCheckLayers = []string{
	"notams",
	"avisos",
	"restricted_zones",
	"aerodrome_zones",
	"eac_fiz_zones",
	"infrastructure_zones",
	"urban_notices",
}

// OmittedCheckLayers lists notable ENAIRE Drones / regulatory layers NOT queried by CheckLocation.
var OmittedCheckLayers = []string{
	"aeromodelling",
	"photographic_restriction_rvf",
	"protected_natural_areas_enp",
}

// SpatialQuery defines an EPSG:4326 point + optional radius (in meters) query.
type SpatialQuery struct {
	Lat          float64 `json:"latitude"`
	Lon          float64 `json:"longitude"`
	RadiusMeters float64 `json:"radius_meters"`
}

// NOTAM represents one normalized published UAS NOTAM from NOTAM/NOTAM_UAS_APP_V3/MapServer/1.
type NOTAM struct {
	ObjectID         int64  `json:"object_id"`
	GFID             string `json:"gfid,omitempty"`
	NotamID          string `json:"notam_id"`
	FIR              string `json:"fir,omitempty"`
	TemporalStatus   string `json:"temporal_status"`
	ItemA            string `json:"item_a,omitempty"`
	ItemB            string `json:"item_b,omitempty"`
	ItemC            string `json:"item_c,omitempty"`
	ItemD            string `json:"item_d,omitempty"`
	ItemE            string `json:"item_e,omitempty"`
	ItemF            string `json:"item_f,omitempty"`
	ItemG            string `json:"item_g,omitempty"`
	QCode            string `json:"qcode,omitempty"`
	AreaName         string `json:"area_name,omitempty"`
	IncidenceType    string `json:"incidence_type,omitempty"`
	FlyingLevels     string `json:"flying_levels,omitempty"`
	LowerVal         *int   `json:"lower_val,omitempty"`
	UpperVal         *int   `json:"upper_val,omitempty"`
	LowerValAGL      *int   `json:"lower_val_agl,omitempty"`
	ValidFromUTC     string `json:"valid_from_utc,omitempty"`
	ValidFromMadrid  string `json:"valid_from_madrid,omitempty"`
	ValidUntilUTC    string `json:"valid_until_utc,omitempty"`
	ValidUntilMadrid string `json:"valid_until_madrid,omitempty"`
	CreatedAtUTC     string `json:"created_at_utc,omitempty"`
	CreatedAtMadrid  string `json:"created_at_madrid,omitempty"`
}

// Aviso represents one operational UAS aviso from NSF/Drones_ZG_Aero_V3/MapServer/2.
type Aviso struct {
	ObjectID          int64  `json:"object_id"`
	GFID              string `json:"gfid,omitempty"`
	Ident             string `json:"ident,omitempty"`
	Name              string `json:"name,omitempty"`
	TypeCode          string `json:"type_code,omitempty"`
	Activity          string `json:"activity,omitempty"`
	WorkHoursCode     string `json:"work_hours_code,omitempty"`
	WorkHoursRemarks  string `json:"work_hours_remarks,omitempty"`
	LowerLimit        string `json:"lower_limit,omitempty"`
	UpperLimit        string `json:"upper_limit,omitempty"`
	Remarks           string `json:"remarks,omitempty"`
	RemarksEN         string `json:"remarks_en,omitempty"`
	LastModifiedUTC   string `json:"last_modified_utc,omitempty"`
	LastModifiedLocal string `json:"last_modified_madrid,omitempty"`
}

// RestrictedZone represents one restricted UAS geographic zone from NSF/Drones_ZG_Aero_V3/MapServer/10.
type RestrictedZone struct {
	ObjectID          int64  `json:"object_id"`
	GFID              string `json:"gfid,omitempty"`
	Ident             string `json:"ident,omitempty"`
	Name              string `json:"name,omitempty"`
	TypeCode          string `json:"type_code,omitempty"`
	Activity          string `json:"activity,omitempty"`
	WorkHoursCode     string `json:"work_hours_code,omitempty"`
	WorkHoursRemarks  string `json:"work_hours_remarks,omitempty"`
	LowerLimit        string `json:"lower_limit,omitempty"`
	UpperLimit        string `json:"upper_limit,omitempty"`
	Phone             string `json:"phone,omitempty"`
	Email             string `json:"email,omitempty"`
	URL               string `json:"url,omitempty"`
	Contact           string `json:"contact,omitempty"`
	Remarks           string `json:"remarks,omitempty"`
	RemarksEN         string `json:"remarks_en,omitempty"`
	LastModifiedUTC   string `json:"last_modified_utc,omitempty"`
	LastModifiedLocal string `json:"last_modified_madrid,omitempty"`
}

// InfraZone represents one infrastructure UAS geographic zone from NSF/Drones_ZG_Infra_V0/MapServer/11.
type InfraZone struct {
	ObjectID        int64    `json:"object_id"`
	GFID            string   `json:"gfid,omitempty"`
	Identifier      string   `json:"identifier,omitempty"`
	Name            string   `json:"name,omitempty"`
	Type            string   `json:"type,omitempty"`
	TypeCode        string   `json:"type_code,omitempty"`
	Reasons         string   `json:"reasons,omitempty"`
	OtherReasonInfo string   `json:"other_reason_info,omitempty"`
	Purpose         string   `json:"purpose,omitempty"`
	LowerMeters     *float64 `json:"lower_meters,omitempty"`
	UpperMeters     *float64 `json:"upper_meters,omitempty"`
	LowerReference  string   `json:"lower_reference,omitempty"`
	UpperReference  string   `json:"upper_reference,omitempty"`
	LowerLimit      string   `json:"lower_limit,omitempty"`
	UpperLimit      string   `json:"upper_limit,omitempty"`
	Authority       string   `json:"authority,omitempty"`
	ContactName     string   `json:"contact_name,omitempty"`
	Email           string   `json:"email,omitempty"`
	Phone           string   `json:"phone,omitempty"`
	SiteURL         string   `json:"site_url,omitempty"`
	Contact         string   `json:"contact,omitempty"`
	Remarks         string   `json:"remarks,omitempty"`
	RemarksEN       string   `json:"remarks_en,omitempty"`
}

// UrbanNotice represents a region-wide general urban-environment notice from NSF/Drones_ZG_Urbano_V0/MapServer/11.
type UrbanNotice struct {
	ObjectID  int64  `json:"object_id"`
	Name      string `json:"name,omitempty"`
	TypeCode  string `json:"type_code,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Remarks   string `json:"remarks,omitempty"`
	RemarksEN string `json:"remarks_en,omitempty"`
}

// LocationCheckCounts summarizes the count of intersecting features per queried layer.
type LocationCheckCounts struct {
	NOTAMs                    int `json:"notams"`
	NOTAMsInWindow            int `json:"notams_in_window"`
	NOTAMsScheduleUnevaluated int `json:"notams_schedule_unevaluated"`
	NOTAMsFuture              int `json:"notams_future"`
	NOTAMsExpired             int `json:"notams_expired"`
	Avisos                    int `json:"avisos"`
	RestrictedZones           int `json:"restricted_zones"`
	AerodromeZones            int `json:"aerodrome_zones"`
	EACFIZZones               int `json:"eac_fiz_zones"`
	InfrastructureZones       int `json:"infrastructure_zones"`
	UrbanNotices              int `json:"urban_notices"`
}

// LocationCheckResult consolidates the seven queried ENAIRE Drones layer intersections for a coordinate and radius.
// HasRestrictions and UrbanNoticeApplicable are pointers so incomplete/truncated or partial-coverage checks serialize as explicit null (unknown) rather than false.
type LocationCheckResult struct {
	Latitude              float64             `json:"latitude"`
	Longitude             float64             `json:"longitude"`
	RadiusMeters          float64             `json:"radius_meters"`
	RetrievedAt           string              `json:"retrieved_at"`
	CheckStatus           string              `json:"check_status"`
	HasRestrictions       *bool               `json:"has_restrictions"`
	UrbanNoticeApplicable *bool               `json:"urban_notice_applicable"`
	QueriedLayers         []string            `json:"queried_layers"`
	OmittedLayers         []string            `json:"omitted_layers"`
	Counts                LocationCheckCounts `json:"counts"`
	Truncated             bool                `json:"truncated"`
	TruncatedLayers       []string            `json:"truncated_layers,omitempty"`
	NOTAMs                []NOTAM             `json:"notams"`
	Avisos                []Aviso             `json:"avisos"`
	RestrictedZones       []RestrictedZone    `json:"restricted_zones"`
	AerodromeZones        []RestrictedZone    `json:"aerodrome_zones"`
	EACFIZZones           []RestrictedZone    `json:"eac_fiz_zones"`
	InfrastructureZones   []InfraZone         `json:"infrastructure_zones"`
	UrbanNotices          []UrbanNotice       `json:"urban_notices"`
	Warnings              []string            `json:"warnings,omitempty"`
	Disclaimer            string              `json:"disclaimer"`
	Source                string              `json:"source"`
}

// NOTAMListResult is the normalized response for listing published UAS NOTAMs.
type NOTAMListResult struct {
	Layer                 string        `json:"layer"`
	RetrievedAt           string        `json:"retrieved_at"`
	Spatial               *SpatialQuery `json:"spatial,omitempty"`
	FilterFIR             string        `json:"filter_fir,omitempty"`
	FilterSearch          string        `json:"filter_search,omitempty"`
	TotalMatching         *int          `json:"total_matching,omitempty"`
	ObservedMatching      int           `json:"observed_matching"`
	Count                 int           `json:"count"`
	PartialScan           bool          `json:"partial_scan"`
	LimitApplied          bool          `json:"limit_applied"`
	Truncated             bool          `json:"truncated"`
	ExceededTransferLimit bool          `json:"exceeded_transfer_limit"`
	NOTAMs                []NOTAM       `json:"notams"`
	Warnings              []string      `json:"warnings,omitempty"`
	Source                string        `json:"source"`
}

// AvisoListResult is the normalized response for listing operational avisos.
type AvisoListResult struct {
	Layer                 string        `json:"layer"`
	RetrievedAt           string        `json:"retrieved_at"`
	Spatial               *SpatialQuery `json:"spatial,omitempty"`
	FilterSearch          string        `json:"filter_search,omitempty"`
	TotalMatching         *int          `json:"total_matching,omitempty"`
	ObservedMatching      int           `json:"observed_matching"`
	Count                 int           `json:"count"`
	PartialScan           bool          `json:"partial_scan"`
	LimitApplied          bool          `json:"limit_applied"`
	Truncated             bool          `json:"truncated"`
	ExceededTransferLimit bool          `json:"exceeded_transfer_limit"`
	Avisos                []Aviso       `json:"avisos"`
	Warnings              []string      `json:"warnings,omitempty"`
	Source                string        `json:"source"`
}

// ZoneListResult is the normalized response for listing restricted UAS zones.
type ZoneListResult struct {
	Layer                 string           `json:"layer"`
	RetrievedAt           string           `json:"retrieved_at"`
	Spatial               *SpatialQuery    `json:"spatial,omitempty"`
	FilterType            string           `json:"filter_type,omitempty"`
	FilterSearch          string           `json:"filter_search,omitempty"`
	TotalMatching         *int             `json:"total_matching,omitempty"`
	ObservedMatching      int              `json:"observed_matching"`
	Count                 int              `json:"count"`
	PartialScan           bool             `json:"partial_scan"`
	LimitApplied          bool             `json:"limit_applied"`
	Truncated             bool             `json:"truncated"`
	ExceededTransferLimit bool             `json:"exceeded_transfer_limit"`
	Zones                 []RestrictedZone `json:"zones"`
	Warnings              []string         `json:"warnings,omitempty"`
	Source                string           `json:"source"`
}

// InfraListResult is the normalized response for listing infrastructure UAS zones.
type InfraListResult struct {
	Layer                 string        `json:"layer"`
	RetrievedAt           string        `json:"retrieved_at"`
	Spatial               *SpatialQuery `json:"spatial,omitempty"`
	FilterSearch          string        `json:"filter_search,omitempty"`
	TotalMatching         *int          `json:"total_matching,omitempty"`
	ObservedMatching      int           `json:"observed_matching"`
	Count                 int           `json:"count"`
	PartialScan           bool          `json:"partial_scan"`
	LimitApplied          bool          `json:"limit_applied"`
	Truncated             bool          `json:"truncated"`
	ExceededTransferLimit bool          `json:"exceeded_transfer_limit"`
	InfraZones            []InfraZone   `json:"infrastructure_zones"`
	Warnings              []string      `json:"warnings,omitempty"`
	Source                string        `json:"source"`
}

// Query option structs.
type NOTAMQueryOptions struct {
	Spatial *SpatialQuery
	FIR     string
	Search  string
	Limit   int
}

type AvisoQueryOptions struct {
	Spatial *SpatialQuery
	Search  string
	Limit   int
}

type ZoneQueryOptions struct {
	Spatial *SpatialQuery
	Type    string
	Search  string
	Limit   int
}

type InfraQueryOptions struct {
	Spatial *SpatialQuery
	Search  string
	Limit   int
}

// ValidationError signals invalid caller arguments (CLI exit 2, MCP -32602).
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// NotFoundError signals that a requested resource was not found (CLI exit 3, reserved).
type NotFoundError struct {
	Message string
}

func (e *NotFoundError) Error() string { return e.Message }

// UpstreamError signals network, HTTP, ArcGIS error, rate-limit, redirect, or malformed upstream failures (CLI exit 1).
type UpstreamError struct {
	StatusCode int
	Blocked    bool
	RetryAfter string
	Message    string
}

func (e *UpstreamError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Blocked {
		return fmt.Sprintf("upstream rate-limited or blocked request (HTTP %d)", e.StatusCode)
	}
	return fmt.Sprintf("upstream error (HTTP %d)", e.StatusCode)
}

// Raw ArcGIS REST payloads.
type arcGISError struct {
	Code    int      `json:"code"`
	Message string   `json:"message"`
	Details []string `json:"details"`
}

type arcGISFeature[T any] struct {
	Attributes T
}

type rawNOTAM struct {
	ObjectID          int64   `json:"OBJECTID"`
	GFID              *string `json:"GFID"`
	NotamID           *string `json:"notamId"`
	FIR               *string `json:"fir"`
	ItemA             *string `json:"itemA"`
	ItemB             *int64  `json:"itemB"`
	ItemBStr          *string `json:"itemBstr"`
	ItemC             *int64  `json:"itemC"`
	ItemCStr          *string `json:"itemCstr"`
	ItemD             *string `json:"itemD"`
	ItemE             *string `json:"itemE"`
	ItemF             *string `json:"itemF"`
	ItemG             *string `json:"itemG"`
	QCode             *string `json:"qcode"`
	IcaroCreationTime *int64  `json:"icaroCreationTime"`
	LowerVal          *int    `json:"LOWER_VAL"`
	UpperVal          *int    `json:"UPPER_VAL"`
	LowerValAGL       *int    `json:"LOWER_VAL_AGL"`
	IncidenceType     *string `json:"incidenceType"`
	AreaSactaName     *string `json:"areaSactaName"`
	FlyingLevelsDesc  *string `json:"FLYING_LEVELS_DESC"`
	Description       *string `json:"DESCRIPTION"`
}

type rawAvisoOrZone struct {
	ObjectID          int64    `json:"OBJECTID"`
	GFID              *string  `json:"GFID"`
	IdentTxt          *string  `json:"IDENT_TXT"`
	NameTxt           *string  `json:"NAME_TXT"`
	TypeCode          *string  `json:"TYPE_CODE"`
	Activity          *string  `json:"ACTIVITY"`
	WorkhrCode        *string  `json:"WORKHR_CODE"`
	WorkhrRmkTxt      *string  `json:"WORKHRRMK_TXT"`
	NivelInf          *string  `json:"NIVEL_INF"`
	NivelSup          *string  `json:"NIVEL_SUP"`
	DistVertLowerVal  *float64 `json:"DISTVERTLOWER_VAL"`
	DistVertLowerUOM  *string  `json:"DISTVERTLOWER_UOM"`
	DistVertLowerCode *string  `json:"DISTVERTLOWER_CODE"`
	DistVertUpperVal  *float64 `json:"DISTVERTUPPER_VAL"`
	DistVertUpperUOM  *string  `json:"DISTVERTUPPER_UOM"`
	DistVertUpperCode *string  `json:"DISTVERTUPPER_CODE"`
	LowerVal          *float64 `json:"LOWER_VAL"`
	UpperVal          *float64 `json:"UPPER_VAL"`
	Phone             *string  `json:"PHONE"`
	Email             *string  `json:"EMAIL"`
	URL               *string  `json:"URL"`
	Contacto          *string  `json:"CONTACTO"`
	LastModDate       *int64   `json:"LASTMOD_DATE"`
	RemarksTxt        *string  `json:"REMARKS_TXT"`
	RemarksTxtEN      *string  `json:"REMARKS_TXT_en"`
}

type rawInfra struct {
	ObjectID        int64    `json:"OBJECTID"`
	GFID            *string  `json:"GFID"`
	Identifier      *string  `json:"identifier"`
	Name            *string  `json:"name"`
	Type            *string  `json:"type"`
	TypeCode        *string  `json:"type_code"`
	Reasons         *string  `json:"reasons"`
	OtherReasonInfo *string  `json:"otherReasonInfo"`
	Purpose         *string  `json:"purpose"`
	Lower           *float64 `json:"lower"`
	Upper           *float64 `json:"upper"`
	LowerReference  *string  `json:"lowerReference"`
	UpperReference  *string  `json:"upperReference"`
	NameAuthority   *string  `json:"name_authority"`
	ContactName     *string  `json:"contactName"`
	Email           *string  `json:"email"`
	Phone           *string  `json:"phone"`
	SiteURL         *string  `json:"siteURL"`
	Contacto        *string  `json:"CONTACTO"`
	RemarksTxt      *string  `json:"REMARKS_TXT"`
	RemarksTxtEN    *string  `json:"REMARKS_TXT_en"`
}

type rawUrban struct {
	ObjectID     int64   `json:"OBJECTID"`
	NameTxt      *string `json:"NAME_TXT"`
	TypeCode     *string `json:"TYPE_CODE"`
	Tipo         *string `json:"TIPO"`
	RemarksTxt   *string `json:"REMARKS_TXT"`
	RemarksTxtEN *string `json:"REMARKS_TXT_en"`
}

// ParseExactJSONInt64 validates strict RFC 8259 JSON number grammar and parses an exact
// int64 without float64 precision loss, underflow-to-zero, or overflow wrap.
func ParseExactJSONInt64(trimmed []byte) (int64, error) {
	if len(trimmed) == 0 || len(trimmed) > 64 {
		return 0, fmt.Errorf("invalid integer token")
	}
	if !isStrictJSONNumber(trimmed) {
		return 0, fmt.Errorf("expected valid JSON number")
	}
	if !bytes.ContainsAny(trimmed, ".eE") {
		v, err := strconv.ParseInt(string(trimmed), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("integer out of range")
		}
		return v, nil
	}
	s := string(trimmed)
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		exp, err := strconv.Atoi(s[idx+1:])
		if err != nil || exp > 30 || exp < -30 {
			return 0, fmt.Errorf("integer exponent out of supported range")
		}
	}
	rat, ok := new(big.Rat).SetString(s)
	if !ok {
		return 0, fmt.Errorf("invalid numeric token")
	}
	if !rat.IsInt() {
		return 0, fmt.Errorf("number is not an integer")
	}
	num := rat.Num()
	if !num.IsInt64() {
		return 0, fmt.Errorf("integer out of int64 range")
	}
	return num.Int64(), nil
}

// ParseExactJSONFloat64 validates strict RFC 8259 JSON number grammar and parses a finite float64,
// rejecting nonzero underflow to zero (e.g. 1e-4000, -1e-999) and exponent DoS.
func ParseExactJSONFloat64(trimmed []byte) (float64, error) {
	v, _, err := parseExactDecimal(trimmed, false)
	return v, err
}

// ParseStrictDecimalInRange parses a strict base-10 decimal token (rejecting hex, underscores,
// leading zeros like 010, NaN/Inf, and nonzero underflow to zero) and validates exact decimal
// bounds [minVal, maxVal] via *big.Rat BEFORE float64 rounding (M05, L04).
func ParseStrictDecimalInRange(raw string, allowLeadingPlus bool, minVal, maxVal int64, name string) (float64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, &ValidationError{Message: fmt.Sprintf("%s must not be empty", name)}
	}
	v, rat, err := parseExactDecimal([]byte(trimmed), allowLeadingPlus)
	if err != nil {
		return 0, &ValidationError{Message: fmt.Sprintf("invalid %s %q: %s", name, raw, err.Error())}
	}
	minRat := big.NewRat(minVal, 1)
	maxRat := big.NewRat(maxVal, 1)
	if rat.Cmp(minRat) < 0 || rat.Cmp(maxRat) > 0 {
		return 0, &ValidationError{Message: fmt.Sprintf("%s %q out of range [%d, %d]", name, raw, minVal, maxVal)}
	}
	return v, nil
}

// ParseBase10Int parses an explicit base-10 integer within [minVal, maxVal], rejecting octal
// leading zeros (010), hex (0x10), underscores (1_0), signs when minVal >= 0, and overflow (L04).
func ParseBase10Int(raw string, minVal, maxVal int, name string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, &ValidationError{Message: fmt.Sprintf("%s must not be empty", name)}
	}
	if len(trimmed) > 32 {
		return 0, &ValidationError{Message: fmt.Sprintf("invalid %s %q: integer token too long", name, raw)}
	}
	b := []byte(trimmed)
	i := 0
	if b[0] == '-' {
		i = 1
	}
	if i >= len(b) {
		return 0, &ValidationError{Message: fmt.Sprintf("invalid %s %q: expected base-10 integer", name, raw)}
	}
	if b[i] == '0' && len(b)-i > 1 {
		return 0, &ValidationError{Message: fmt.Sprintf("invalid %s %q: leading zeros are not allowed (use base-10 integer)", name, raw)}
	}
	for ; i < len(b); i++ {
		if b[i] < '0' || b[i] > '9' {
			return 0, &ValidationError{Message: fmt.Sprintf("invalid %s %q: expected base-10 integer", name, raw)}
		}
	}
	n, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		return 0, &ValidationError{Message: fmt.Sprintf("invalid %s %q: integer out of range", name, raw)}
	}
	if n < int64(minVal) || n > int64(maxVal) {
		return 0, &ValidationError{Message: fmt.Sprintf("%s %d out of range [%d, %d]", name, n, minVal, maxVal)}
	}
	return int(n), nil
}

func parseExactDecimal(trimmed []byte, allowLeadingPlus bool) (float64, *big.Rat, error) {
	if len(trimmed) == 0 || len(trimmed) > 64 {
		return 0, nil, fmt.Errorf("invalid numeric token")
	}
	norm := trimmed
	if allowLeadingPlus && len(norm) > 0 && norm[0] == '+' {
		norm = norm[1:]
	}
	if !isStrictJSONNumber(norm) {
		return 0, nil, fmt.Errorf("expected valid base-10 decimal number")
	}
	s := string(norm)
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		exp, err := strconv.Atoi(s[idx+1:])
		if err != nil || exp > 30 || exp < -30 {
			return 0, nil, fmt.Errorf("decimal exponent out of supported range [-30, 30]")
		}
	}
	rat, ok := new(big.Rat).SetString(s)
	if !ok {
		return 0, nil, fmt.Errorf("invalid decimal number")
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, nil, fmt.Errorf("number out of finite float64 range")
	}
	// Reject nonzero values that underflow to 0.0 (e.g. -1e-999 or 1e-4000).
	if rat.Sign() != 0 && v == 0 {
		return 0, nil, fmt.Errorf("nonzero number underflows float64 precision")
	}
	// Normalize -0.0 to 0.0 for exact zero.
	if rat.Sign() == 0 {
		v = 0
	}
	return v, rat, nil
}

// isStrictJSONNumber checks RFC 8259 §6 number grammar.
func isStrictJSONNumber(b []byte) bool {
	i := 0
	n := len(b)
	if i < n && b[i] == '-' {
		i++
	}
	if i >= n {
		return false
	}
	if b[i] == '0' {
		i++
	} else if b[i] >= '1' && b[i] <= '9' {
		i++
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	} else {
		return false
	}
	if i < n && b[i] == '.' {
		i++
		if i >= n || b[i] < '0' || b[i] > '9' {
			return false
		}
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	if i < n && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < n && (b[i] == '+' || b[i] == '-') {
			i++
		}
		if i >= n || b[i] < '0' || b[i] > '9' {
			return false
		}
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	return i == n
}
