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

func isWithinSpainCoverage(lat, lon float64) bool {
	return lat >= CoverageMinLat && lat <= CoverageMaxLat && lon >= CoverageMinLon && lon <= CoverageMaxLon
}

// ValidateCoordinates validates WGS84 latitude/longitude bounds and ENAIRE Spain FIR/UIR coverage pre-I/O.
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
	if !isWithinSpainCoverage(lat, lon) {
		msg := fmt.Sprintf(
			"coordinates (%s, %s) are outside ENAIRE Spain airspace coverage (lat [%g, %g], lon [%g, %g])",
			formatFloatCompact(lat), formatFloatCompact(lon),
			CoverageMinLat, CoverageMaxLat, CoverageMinLon, CoverageMaxLon,
		)
		if isWithinSpainCoverage(lon, lat) {
			msg += "; did you swap --lat and --lon?"
		}
		return &ValidationError{Message: msg}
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

// ValidateFIR validates strictly 4 ASCII letters BEFORE ASCII case conversion (L02).
// Rejects Unicode lookalikes such as "LEſM" or "LECı".
func ValidateFIR(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	return validateFIRCore(trimmed, raw)
}

// ValidateFIRStrict validates strictly 4 ASCII letters with no leading/trailing whitespace (MCP schema).
func ValidateFIRStrict(raw string) (string, error) {
	return validateFIRCore(raw, raw)
}

func validateFIRCore(s, orig string) (string, error) {
	if len(s) != 4 {
		return "", &ValidationError{Message: fmt.Sprintf("invalid FIR %q: expected 4 ASCII letters (e.g. LECM, LECB, GCCC)", orig)}
	}
	var out [4]byte
	for i := 0; i < 4; i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' {
			out[i] = c - ('a' - 'A')
		} else if c >= 'A' && c <= 'Z' {
			out[i] = c
		} else {
			return "", &ValidationError{Message: fmt.Sprintf("invalid FIR %q: expected 4 ASCII letters (e.g. LECM, LECB, GCCC)", orig)}
		}
	}
	return string(out[:]), nil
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

func parseEpochMillis(ms *int64) (time.Time, bool) {
	if ms == nil || *ms <= 0 {
		return time.Time{}, false
	}
	// Guard against absurd dates outside [1970, 2200].
	const maxReasonableMillis = int64(7258118400000) // 2200-01-01T00:00:00Z
	if *ms > maxReasonableMillis {
		return time.Time{}, false
	}
	return time.UnixMilli(*ms).UTC(), true
}

// formatEpochMillis converts an ArcGIS epoch-millisecond timestamp to RFC 3339 UTC and Europe/Madrid strings,
// preserving nonzero milliseconds via time.RFC3339Nano while keeping whole seconds unchanged (L07).
func formatEpochMillis(ms *int64) (utcStr, madridStr string) {
	t, ok := parseEpochMillis(ms)
	if !ok {
		return "", ""
	}
	return t.Format(time.RFC3339Nano), t.In(locMadrid).Format(time.RFC3339Nano)
}

// classifyNOTAMTemporalStatus evaluates a NOTAM's UTC validity range against now without
// falsely claiming future or schedule-gated notices are active right now (H02).
func classifyNOTAMTemporalStatus(startMS, endMS *int64, schedule string, now time.Time) string {
	start, hasStart := parseEpochMillis(startMS)
	end, hasEnd := parseEpochMillis(endMS)
	if !hasStart {
		return "validity_unknown"
	}
	nowUTC := now.UTC()
	if nowUTC.Before(start) {
		return "future"
	}
	if hasEnd && nowUTC.After(end) {
		return "expired"
	}
	if strings.TrimSpace(schedule) != "" {
		return "in_window_schedule_unevaluated"
	}
	return "in_window"
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isTagNameChar(c byte) bool {
	return isASCIILetter(c) || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == ':'
}

// stripHTML removes recognizable, properly terminated HTML tags and comments while preserving
// literal '<' / '>' comparisons (e.g. "10 < altitude < 20", "> 10 m") and respecting quoted
// '>' characters inside tag attributes (M06).
func stripHTML(raw string) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	n := len(raw)

	for i := 0; i < n; {
		if raw[i] != '<' {
			b.WriteByte(raw[i])
			i++
			continue
		}

		// HTML comment: <!-- ... -->
		if i+4 <= n && raw[i:i+4] == "<!--" {
			if end := strings.Index(raw[i+4:], "-->"); end >= 0 {
				b.WriteByte(' ')
				i = i + 4 + end + 3
				continue
			}
			// Unterminated comment: preserve literally instead of swallowing remaining text.
			b.WriteByte(raw[i])
			i++
			continue
		}

		// Recognize opening/closing HTML tag: <tag ...> or </tag>
		j := i + 1
		if j < n && raw[j] == '/' {
			j++
		}
		if j >= n || !isASCIILetter(raw[j]) {
			// Literal '<' (e.g. "10 < altitude", "< 120 m")
			b.WriteByte(raw[i])
			i++
			continue
		}
		for j < n && isTagNameChar(raw[j]) {
			j++
		}
		// After tag name, require whitespace, '/', or '>' to be a valid tag.
		if j < n && raw[j] != '>' && raw[j] != '/' && raw[j] != ' ' && raw[j] != '\t' && raw[j] != '\n' && raw[j] != '\r' {
			b.WriteByte(raw[i])
			i++
			continue
		}

		// Scan until matching unquoted '>'.
		var quote byte
		foundClose := false
		for j < n {
			c := raw[j]
			if quote != 0 {
				if c == quote {
					quote = 0
				}
				j++
				continue
			}
			if c == '"' || c == '\'' {
				quote = c
				j++
				continue
			}
			if c == '>' {
				foundClose = true
				j++
				break
			}
			j++
		}

		if foundClose {
			b.WriteByte(' ')
			i = j
		} else {
			// Unterminated '<tag...': preserve literally instead of erasing safety text.
			b.WriteByte(raw[i])
			i++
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

func normalizeNOTAMs(raws []arcGISFeature[rawNOTAM], now time.Time) []NOTAM {
	out := make([]NOTAM, 0, len(raws))
	for _, feat := range raws {
		a := feat.Attributes
		fromUTC, fromMad := formatEpochMillis(a.ItemB)
		untilUTC, untilMad := formatEpochMillis(a.ItemC)
		crUTC, crMad := formatEpochMillis(a.IcaroCreationTime)

		itemD := cleanPtr(a.ItemD)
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
			TemporalStatus:   classifyNOTAMTemporalStatus(a.ItemB, a.ItemC, itemD, now),
			ItemA:            cleanPtr(a.ItemA),
			ItemB:            cleanPtr(a.ItemBStr),
			ItemC:            cleanPtr(a.ItemCStr),
			ItemD:            itemD,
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
