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

	// LegalDisclaimer states the informational-only scope of ENAIRE Drones layer checks.
	LegalDisclaimer = "Informational summary of queried ENAIRE Drones layers (NOTAMs, avisos, restricted zones, infrastructure zones, and general urban notice). This output does NOT constitute flight clearance or operational authorization and does not replace aerodrome CTR/ATZ, environmental (ENP), or AESA regulatory checks. Always verify official ENAIRE Drones (drones.enaire.es) and AESA rules before flight."
)

// SpatialQuery defines an EPSG:4326 point + optional radius (in meters) query.
type SpatialQuery struct {
	Lat          float64 `json:"latitude"`
	Lon          float64 `json:"longitude"`
	RadiusMeters float64 `json:"radius_meters"`
}

// NOTAM represents one normalized active UAS NOTAM from NOTAM/NOTAM_UAS_APP_V3/MapServer/1.
type NOTAM struct {
	ObjectID         int64  `json:"object_id"`
	GFID             string `json:"gfid,omitempty"`
	NotamID          string `json:"notam_id"`
	FIR              string `json:"fir,omitempty"`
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
	NOTAMs              int `json:"notams"`
	Avisos              int `json:"avisos"`
	RestrictedZones     int `json:"restricted_zones"`
	InfrastructureZones int `json:"infrastructure_zones"`
	UrbanNotices        int `json:"urban_notices"`
}

// LocationCheckResult consolidates all ENAIRE Drones layer intersections for a coordinate and radius.
type LocationCheckResult struct {
	Latitude              float64             `json:"latitude"`
	Longitude             float64             `json:"longitude"`
	RadiusMeters          float64             `json:"radius_meters"`
	RetrievedAt           string              `json:"retrieved_at"`
	HasRestrictions       bool                `json:"has_restrictions"`
	UrbanNoticeApplicable bool                `json:"urban_notice_applicable"`
	Counts                LocationCheckCounts `json:"counts"`
	Truncated             bool                `json:"truncated"`
	TruncatedLayers       []string            `json:"truncated_layers,omitempty"`
	NOTAMs                []NOTAM             `json:"notams"`
	Avisos                []Aviso             `json:"avisos"`
	RestrictedZones       []RestrictedZone    `json:"restricted_zones"`
	InfrastructureZones   []InfraZone         `json:"infrastructure_zones"`
	UrbanNotices          []UrbanNotice       `json:"urban_notices"`
	Warnings              []string            `json:"warnings,omitempty"`
	Disclaimer            string              `json:"disclaimer"`
	Source                string              `json:"source"`
}

// NOTAMListResult is the normalized response for listing NOTAMs.
type NOTAMListResult struct {
	Layer                 string        `json:"layer"`
	RetrievedAt           string        `json:"retrieved_at"`
	Spatial               *SpatialQuery `json:"spatial,omitempty"`
	FilterFIR             string        `json:"filter_fir,omitempty"`
	FilterSearch          string        `json:"filter_search,omitempty"`
	TotalMatching         int           `json:"total_matching"`
	Count                 int           `json:"count"`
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
	TotalMatching         int           `json:"total_matching"`
	Count                 int           `json:"count"`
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
	TotalMatching         int              `json:"total_matching"`
	Count                 int              `json:"count"`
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
	TotalMatching         int           `json:"total_matching"`
	Count                 int           `json:"count"`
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

// NotFoundError signals that a requested resource was not found (CLI exit 3).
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

type arcGISResponse[T any] struct {
	ExceededTransferLimit bool               `json:"exceededTransferLimit"`
	Error                 *arcGISError       `json:"error"`
	Features              []arcGISFeature[T] `json:"features"`
}

type arcGISFeature[T any] struct {
	Attributes T `json:"attributes"`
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

// ParseExactJSONFloat64 validates strict RFC 8259 JSON number grammar and parses a finite float64.
func ParseExactJSONFloat64(trimmed []byte) (float64, error) {
	if len(trimmed) == 0 || len(trimmed) > 64 {
		return 0, fmt.Errorf("invalid numeric token")
	}
	if !isStrictJSONNumber(trimmed) {
		return 0, fmt.Errorf("expected valid JSON number")
	}
	v, err := strconv.ParseFloat(string(trimmed), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("number out of finite float64 range")
	}
	return v, nil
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
