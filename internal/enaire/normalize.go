package enaire

import (
	"fmt"
	"html"
	"math"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode"
)

const tzMadrid = "Europe/Madrid"

var locMadrid *time.Location

func init() {
	var err error
	locMadrid, err = time.LoadLocation(tzMadrid)
	if err != nil {
		panic("failed to load Europe/Madrid timezone: " + err.Error())
	}
}

// ValidateCoordinates validates WGS84 latitude and longitude bounds pre-I/O.
func ValidateCoordinates(lat, lon float64) error {
	if math.IsNaN(lat) || math.IsInf(lat, 0) {
		return &ValidationError{Message: "latitude must be a finite number"}
	}
	if math.IsNaN(lon) || math.IsInf(lon, 0) {
		return &ValidationError{Message: "longitude must be a finite number"}
	}
	if lat < -90 || lat > 90 {
		return &ValidationError{Message: fmt.Sprintf("latitude %g out of range [-90, 90]", lat)}
	}
	if lon < -180 || lon > 180 {
		return &ValidationError{Message: fmt.Sprintf("longitude %g out of range [-180, 180]", lon)}
	}
	return nil
}

// ValidateRadius validates a spatial buffer radius in meters pre-I/O.
func ValidateRadius(radius float64) error {
	if math.IsNaN(radius) || math.IsInf(radius, 0) {
		return &ValidationError{Message: "radius must be a finite number"}
	}
	if radius < 0 || radius > MaxRadiusMeters {
		return &ValidationError{Message: fmt.Sprintf("radius %g out of range [0, %.0f] meters", radius, MaxRadiusMeters)}
	}
	return nil
}

// ValidateSpatialQuery validates an optional SpatialQuery.
func ValidateSpatialQuery(sp *SpatialQuery) error {
	if sp == nil {
		return nil
	}
	if err := ValidateCoordinates(sp.Lat, sp.Lon); err != nil {
		return err
	}
	return ValidateRadius(sp.RadiusMeters)
}

// ValidateFIR validates and normalizes a 4-letter ICAO FIR code (e.g. LECM, LECB, GCCC).
func ValidateFIR(raw string) (string, error) {
	trimmed := strings.ToUpper(strings.TrimSpace(raw))
	if len(trimmed) != 4 {
		return "", &ValidationError{Message: fmt.Sprintf("invalid FIR %q: expected 4 ASCII letters (e.g. LECM, LECB, GCCC)", raw)}
	}
	for i := 0; i < 4; i++ {
		if trimmed[i] < 'A' || trimmed[i] > 'Z' {
			return "", &ValidationError{Message: fmt.Sprintf("invalid FIR %q: expected 4 ASCII letters (e.g. LECM, LECB, GCCC)", raw)}
		}
	}
	return trimmed, nil
}

// ValidateSearch validates an optional free-text search query.
func ValidateSearch(search string) error {
	if search == "" {
		return nil
	}
	if len(search) > 200 {
		return &ValidationError{Message: "search query must not exceed 200 bytes"}
	}
	if foldText(search) == "" {
		return &ValidationError{Message: fmt.Sprintf("invalid search %q: must contain letters or digits", search)}
	}
	return nil
}

// ValidateZoneType validates an optional zone type filter.
func ValidateZoneType(raw string) error {
	if raw == "" {
		return nil
	}
	if len(raw) > 100 {
		return &ValidationError{Message: "zone type filter must not exceed 100 bytes"}
	}
	if foldText(raw) == "" {
		return &ValidationError{Message: fmt.Sprintf("invalid zone type %q: must contain letters or digits", raw)}
	}
	return nil
}

// ValidateLimit validates a result limit (0..MaxLimit).
func ValidateLimit(limit int) error {
	if limit < 0 || limit > MaxLimit {
		return &ValidationError{Message: fmt.Sprintf("limit %d out of range [0, %d]", limit, MaxLimit)}
	}
	return nil
}

func cleanPtr(p *string) string {
	if p == nil {
		return ""
	}
	t := strings.TrimSpace(*p)
	if t == "" || strings.EqualFold(t, "null") {
		return ""
	}
	return t
}

// formatEpochMillis converts an ArcGIS epoch-millisecond timestamp to RFC 3339 UTC and Europe/Madrid strings.
func formatEpochMillis(ms *int64) (utcStr, madridStr string) {
	if ms == nil || *ms <= 0 {
		return "", ""
	}
	// Guard against absurd dates outside [1970, 2200].
	const maxReasonableMillis = int64(7258118400000) // 2200-01-01T00:00:00Z
	if *ms > maxReasonableMillis {
		return "", ""
	}
	t := time.UnixMilli(*ms).UTC()
	return t.Format(time.RFC3339), t.In(locMadrid).Format(time.RFC3339)
}

// stripHTML removes ArcGIS HTML markup from remarks fields while keeping readable plain text.
func stripHTML(raw string) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	inTag := false
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if ch == '<' {
			// Insert space around block tags so words do not concatenate.
			if !inTag {
				b.WriteByte(' ')
			}
			inTag = true
			continue
		}
		if ch == '>' {
			if inTag {
				b.WriteByte(' ')
			}
			inTag = false
			continue
		}
		if !inTag {
			b.WriteByte(ch)
		}
	}
	unescaped := html.UnescapeString(b.String())
	fields := strings.Fields(unescaped)
	return strings.Join(fields, " ")
}

func foldText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		switch r {
		case 'á', 'à', 'ä', 'â', 'ã':
			b.WriteByte('a')
		case 'é', 'è', 'ë', 'ê':
			b.WriteByte('e')
		case 'í', 'ì', 'ï', 'î':
			b.WriteByte('i')
		case 'ó', 'ò', 'ö', 'ô', 'õ':
			b.WriteByte('o')
		case 'ú', 'ù', 'ü', 'û':
			b.WriteByte('u')
		case 'ñ':
			b.WriteByte('n')
		case 'ç':
			b.WriteByte('c')
		default:
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				b.WriteRune(r)
			} else if unicode.IsSpace(r) || r == '-' || r == '_' || r == '/' {
				b.WriteByte(' ')
			}
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func matchesFolded(needle string, haystacks ...string) bool {
	q := foldText(needle)
	if q == "" {
		return true
	}
	for _, h := range haystacks {
		if h != "" && strings.Contains(foldText(h), q) {
			return true
		}
	}
	return false
}

func formatFloatCompact(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func formatVerticalLimit(primary string, val *float64, uom, code string) string {
	if primary != "" {
		return primary
	}
	if val == nil {
		return ""
	}
	s := formatFloatCompact(*val)
	if uom != "" {
		s += " " + uom
	}
	if code != "" {
		s += " " + code
	}
	return strings.TrimSpace(s)
}

func formatInfraLimit(meters *float64, ref string) string {
	if meters == nil {
		return ""
	}
	s := formatFloatCompact(*meters) + "m"
	if ref != "" {
		s += " " + ref
	}
	return s
}

func normalizeNOTAMs(raws []arcGISFeature[rawNOTAM]) []NOTAM {
	out := make([]NOTAM, 0, len(raws))
	for _, feat := range raws {
		a := feat.Attributes
		fromUTC, fromMad := formatEpochMillis(a.ItemB)
		untilUTC, untilMad := formatEpochMillis(a.ItemC)
		crUTC, crMad := formatEpochMillis(a.IcaroCreationTime)

		itemE := cleanPtr(a.ItemE)
		if itemE == "" {
			itemE = cleanPtr(a.Description)
		}
		flyingLevels := cleanPtr(a.FlyingLevelsDesc)
		if flyingLevels == "" {
			f := cleanPtr(a.ItemF)
			g := cleanPtr(a.ItemG)
			if f != "" || g != "" {
				flyingLevels = strings.TrimSpace(f + " / " + g)
			}
		}

		out = append(out, NOTAM{
			ObjectID:         a.ObjectID,
			GFID:             cleanPtr(a.GFID),
			NotamID:          cleanPtr(a.NotamID),
			FIR:              strings.ToUpper(cleanPtr(a.FIR)),
			ItemA:            cleanPtr(a.ItemA),
			ItemB:            cleanPtr(a.ItemBStr),
			ItemC:            cleanPtr(a.ItemCStr),
			ItemD:            cleanPtr(a.ItemD),
			ItemE:            itemE,
			ItemF:            cleanPtr(a.ItemF),
			ItemG:            cleanPtr(a.ItemG),
			QCode:            cleanPtr(a.QCode),
			AreaName:         cleanPtr(a.AreaSactaName),
			IncidenceType:    cleanPtr(a.IncidenceType),
			FlyingLevels:     flyingLevels,
			LowerVal:         a.LowerVal,
			UpperVal:         a.UpperVal,
			LowerValAGL:      a.LowerValAGL,
			ValidFromUTC:     fromUTC,
			ValidFromMadrid:  fromMad,
			ValidUntilUTC:    untilUTC,
			ValidUntilMadrid: untilMad,
			CreatedAtUTC:     crUTC,
			CreatedAtMadrid:  crMad,
		})
	}
	return out
}

func normalizeAvisos(raws []arcGISFeature[rawAvisoOrZone]) []Aviso {
	out := make([]Aviso, 0, len(raws))
	for _, feat := range raws {
		a := feat.Attributes
		modUTC, modMad := formatEpochMillis(a.LastModDate)
		out = append(out, Aviso{
			ObjectID:          a.ObjectID,
			GFID:              cleanPtr(a.GFID),
			Ident:             cleanPtr(a.IdentTxt),
			Name:              cleanPtr(a.NameTxt),
			TypeCode:          cleanPtr(a.TypeCode),
			Activity:          cleanPtr(a.Activity),
			WorkHoursCode:     cleanPtr(a.WorkhrCode),
			WorkHoursRemarks:  cleanPtr(a.WorkhrRmkTxt),
			LowerLimit:        formatVerticalLimit(cleanPtr(a.NivelInf), a.DistVertLowerVal, cleanPtr(a.DistVertLowerUOM), cleanPtr(a.DistVertLowerCode)),
			UpperLimit:        formatVerticalLimit(cleanPtr(a.NivelSup), a.DistVertUpperVal, cleanPtr(a.DistVertUpperUOM), cleanPtr(a.DistVertUpperCode)),
			Remarks:           stripHTML(cleanPtr(a.RemarksTxt)),
			RemarksEN:         stripHTML(cleanPtr(a.RemarksTxtEN)),
			LastModifiedUTC:   modUTC,
			LastModifiedLocal: modMad,
		})
	}
	return out
}

func normalizeZones(raws []arcGISFeature[rawAvisoOrZone]) []RestrictedZone {
	out := make([]RestrictedZone, 0, len(raws))
	for _, feat := range raws {
		a := feat.Attributes
		modUTC, modMad := formatEpochMillis(a.LastModDate)
		out = append(out, RestrictedZone{
			ObjectID:          a.ObjectID,
			GFID:              cleanPtr(a.GFID),
			Ident:             cleanPtr(a.IdentTxt),
			Name:              cleanPtr(a.NameTxt),
			TypeCode:          cleanPtr(a.TypeCode),
			Activity:          cleanPtr(a.Activity),
			WorkHoursCode:     cleanPtr(a.WorkhrCode),
			WorkHoursRemarks:  cleanPtr(a.WorkhrRmkTxt),
			LowerLimit:        formatVerticalLimit(cleanPtr(a.NivelInf), a.DistVertLowerVal, cleanPtr(a.DistVertLowerUOM), cleanPtr(a.DistVertLowerCode)),
			UpperLimit:        formatVerticalLimit(cleanPtr(a.NivelSup), a.DistVertUpperVal, cleanPtr(a.DistVertUpperUOM), cleanPtr(a.DistVertUpperCode)),
			Phone:             cleanPtr(a.Phone),
			Email:             cleanPtr(a.Email),
			URL:               cleanPtr(a.URL),
			Contact:           stripHTML(cleanPtr(a.Contacto)),
			Remarks:           stripHTML(cleanPtr(a.RemarksTxt)),
			RemarksEN:         stripHTML(cleanPtr(a.RemarksTxtEN)),
			LastModifiedUTC:   modUTC,
			LastModifiedLocal: modMad,
		})
	}
	return out
}

func normalizeInfra(raws []arcGISFeature[rawInfra]) []InfraZone {
	out := make([]InfraZone, 0, len(raws))
	for _, feat := range raws {
		a := feat.Attributes
		lowRef := cleanPtr(a.LowerReference)
		upRef := cleanPtr(a.UpperReference)
		out = append(out, InfraZone{
			ObjectID:        a.ObjectID,
			GFID:            cleanPtr(a.GFID),
			Identifier:      cleanPtr(a.Identifier),
			Name:            cleanPtr(a.Name),
			Type:            cleanPtr(a.Type),
			TypeCode:        cleanPtr(a.TypeCode),
			Reasons:         cleanPtr(a.Reasons),
			OtherReasonInfo: cleanPtr(a.OtherReasonInfo),
			Purpose:         cleanPtr(a.Purpose),
			LowerMeters:     a.Lower,
			UpperMeters:     a.Upper,
			LowerReference:  lowRef,
			UpperReference:  upRef,
			LowerLimit:      formatInfraLimit(a.Lower, lowRef),
			UpperLimit:      formatInfraLimit(a.Upper, upRef),
			Authority:       cleanPtr(a.NameAuthority),
			ContactName:     cleanPtr(a.ContactName),
			Email:           cleanPtr(a.Email),
			Phone:           cleanPtr(a.Phone),
			SiteURL:         cleanPtr(a.SiteURL),
			Contact:         stripHTML(cleanPtr(a.Contacto)),
			Remarks:         stripHTML(cleanPtr(a.RemarksTxt)),
			RemarksEN:       stripHTML(cleanPtr(a.RemarksTxtEN)),
		})
	}
	return out
}

func normalizeUrban(raws []arcGISFeature[rawUrban]) []UrbanNotice {
	out := make([]UrbanNotice, 0, len(raws))
	for _, feat := range raws {
		a := feat.Attributes
		out = append(out, UrbanNotice{
			ObjectID:  a.ObjectID,
			Name:      cleanPtr(a.NameTxt),
			TypeCode:  cleanPtr(a.TypeCode),
			Kind:      cleanPtr(a.Tipo),
			Remarks:   stripHTML(cleanPtr(a.RemarksTxt)),
			RemarksEN: stripHTML(cleanPtr(a.RemarksTxtEN)),
		})
	}
	return out
}
