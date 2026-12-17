package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/AbrahamCete/enaire-drones-cli/internal/enaire"
)

// sanitizeText removes ANSI escape sequences (CSI/OSC/ESC), ASCII/C1 control chars,
// Unicode BiDi overrides/isolates/marks, and Unicode line/paragraph separators.
func sanitizeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == 0x1b {
			if i+1 < len(runes) {
				next := runes[i+1]
				if next == '[' {
					i += 2
					for i < len(runes) && (runes[i] < 0x40 || runes[i] > 0x7e) {
						i++
					}
					continue
				}
				if next == ']' {
					i += 2
					for i < len(runes) {
						if runes[i] == 0x07 {
							break
						}
						if runes[i] == 0x1b && i+1 < len(runes) && runes[i+1] == '\\' {
							i++
							break
						}
						i++
					}
					continue
				}
				i++
			}
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			if r == '\t' || r == '\n' || r == '\r' {
				b.WriteByte(' ')
			}
			continue
		}
		if r == 0x061c || r == 0x200e || r == 0x200f ||
			(r >= 0x202a && r <= 0x202e) ||
			(r >= 0x2066 && r <= 0x2069) ||
			r == 0x2028 || r == 0x2029 {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// writeBytesWithContext performs a stdout write that stops waiting promptly if ctx is canceled
// (e.g. SIGTERM under pipe backpressure, M08), while remaining synchronous when ctx is not canceled.
func writeBytesWithContext(ctx context.Context, w io.Writer, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ctx.Done() == nil {
		_, err := w.Write(data)
		return err
	}
	errCh := make(chan error, 1)
	go func() {
		_, err := w.Write(data)
		errCh <- err
	}()
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// writeJSON serializes v as indented JSON and escapes DEL, C1, BiDi, and Unicode line/paragraph
// controls on the wire (L13) so decoded JSON values stay identical while terminal output stays safe.
func writeJSON(ctx context.Context, w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return writeBytesWithContext(ctx, w, escapeJSONDisplayControls(buf.Bytes()))
}

func fallbackDash(s string) string {
	c := sanitizeText(strings.TrimSpace(s))
	if c == "" {
		return "-"
	}
	return c
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}

func formatLimits(low, up string) string {
	l := fallbackDash(low)
	u := fallbackDash(up)
	if l == "-" && u == "-" {
		return "-"
	}
	return l + " .. " + u
}

func formatRadiusHuman(radius float64) string {
	if radius == 0 {
		return "exact point (0m)"
	}
	return "radius " + strconv.FormatFloat(radius, 'f', -1, 64) + "m"
}

func formatTriStateBool(v *bool) string {
	if v == nil {
		return "unknown (incomplete)"
	}
	if *v {
		return "yes"
	}
	return "no"
}

func formatHasRestrictionsHuman(res *enaire.LocationCheckResult) string {
	if res.HasRestrictions != nil {
		if *res.HasRestrictions {
			return "yes"
		}
		return "no"
	}
	if res.Truncated {
		return "unknown (incomplete/truncated)"
	}
	if len(res.OmittedLayers) > 0 {
		return "unknown (partial coverage — omitted layers not queried)"
	}
	return "unknown"
}

func renderZoneSectionHuman(buf *bytes.Buffer, title string, zones []enaire.RestrictedZone) {
	if len(zones) == 0 {
		return
	}
	fmt.Fprintf(buf, "\n%s (%d):\n", title, len(zones))
	for _, z := range zones {
		fmt.Fprintf(buf, "  %-10s  %-22s  %-20s  %-6s  %s\n",
			truncate(fallbackDash(z.Ident), 10),
			truncate(fallbackDash(z.TypeCode), 22),
			truncate(formatLimits(z.LowerLimit, z.UpperLimit), 20),
			truncate(fallbackDash(z.WorkHoursCode), 6),
			sanitizeText(z.Name),
		)
	}
}

func renderCheckHuman(ctx context.Context, w io.Writer, res *enaire.LocationCheckResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "ENAIRE Drones Location Check (%d queried layers) — %.6f, %.6f (%s)\n",
		len(res.QueriedLayers), res.Latitude, res.Longitude, formatRadiusHuman(res.RadiusMeters))
	fmt.Fprintf(&buf, "Check Status: %s | Restrictions in Queried Layers: %s | Urban Notice: %s | Retrieved: %s\n",
		sanitizeText(res.CheckStatus), formatHasRestrictionsHuman(res), formatTriStateBool(res.UrbanNoticeApplicable), sanitizeText(res.RetrievedAt))
	fmt.Fprintf(&buf, "Counts: restricted_zones=%d, aerodrome_zones=%d, eac_fiz_zones=%d, notams=%d (in_window=%d, schedule_unevaluated=%d, future=%d, expired=%d), avisos=%d, infrastructure_zones=%d, urban_notices=%d\n",
		res.Counts.RestrictedZones, res.Counts.AerodromeZones, res.Counts.EACFIZZones,
		res.Counts.NOTAMs, res.Counts.NOTAMsInWindow, res.Counts.NOTAMsScheduleUnevaluated, res.Counts.NOTAMsFuture, res.Counts.NOTAMsExpired,
		res.Counts.Avisos, res.Counts.InfrastructureZones, res.Counts.UrbanNotices)
	if len(res.OmittedLayers) > 0 {
		fmt.Fprintf(&buf, "Not Queried Here: %s\n", sanitizeText(strings.Join(res.OmittedLayers, ", ")))
	}
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}

	renderZoneSectionHuman(&buf, "Restricted Zones", res.RestrictedZones)
	renderZoneSectionHuman(&buf, "Aerodrome Zones", res.AerodromeZones)
	renderZoneSectionHuman(&buf, "EAC/FIZ Airspace Zones", res.EACFIZZones)

	if len(res.NOTAMs) > 0 {
		fmt.Fprintf(&buf, "\nPublished Intersecting NOTAMs (%d):\n", len(res.NOTAMs))
		for _, n := range res.NOTAMs {
			fmt.Fprintf(&buf, "  %-11s  %-4s  %-30s  %-20s  %-20s  %-18s  %-18s  %s\n",
				truncate(fallbackDash(n.NotamID), 11),
				fallbackDash(n.FIR),
				truncate(fallbackDash(n.TemporalStatus), 30),
				truncate(fallbackDash(n.ValidFromUTC), 20),
				truncate(fallbackDash(n.ValidUntilUTC), 20),
				truncate(fallbackDash(n.ItemD), 18),
				truncate(fallbackDash(n.FlyingLevels), 18),
				truncate(sanitizeText(n.ItemE), 70),
			)
		}
	}

	if len(res.Avisos) > 0 {
		fmt.Fprintf(&buf, "\nOperational Avisos (%d) [reported separately — do not flip has_restrictions; inspect carefully]:\n", len(res.Avisos))
		for _, a := range res.Avisos {
			label := a.Name
			if label == "" {
				label = a.Ident
			}
			fmt.Fprintf(&buf, "  %-20s  %s\n",
				truncate(fallbackDash(a.TypeCode), 20),
				truncate(fallbackDash(label), 90),
			)
		}
	}

	if len(res.InfrastructureZones) > 0 {
		fmt.Fprintf(&buf, "\nInfrastructure Zones (%d):\n", len(res.InfrastructureZones))
		for _, z := range res.InfrastructureZones {
			label := z.Name
			if label == "" {
				label = z.OtherReasonInfo
			}
			if label == "" {
				label = z.Authority
			}
			fmt.Fprintf(&buf, "  %-10s  %-18s  %-18s  %-18s  %s\n",
				truncate(fallbackDash(z.Identifier), 10),
				truncate(fallbackDash(z.TypeCode), 18),
				truncate(fallbackDash(z.Type), 18),
				truncate(formatLimits(z.LowerLimit, z.UpperLimit), 18),
				truncate(fallbackDash(label), 50),
			)
		}
	}

	if len(res.UrbanNotices) > 0 {
		fmt.Fprintf(&buf, "\nGeneral Urban Notices (%d):\n", len(res.UrbanNotices))
		for _, u := range res.UrbanNotices {
			fmt.Fprintf(&buf, "  %s (%s): %s\n",
				fallbackDash(u.Name), fallbackDash(u.TypeCode), truncate(fallbackDash(u.Remarks), 110))
		}
	}

	fmt.Fprintf(&buf, "\nDisclaimer: %s\n", sanitizeText(res.Disclaimer))
	return writeBytesWithContext(ctx, w, buf.Bytes())
}

func formatListHeader(title string, count int, total *int, observed int, partialScan, limitApplied bool) string {
	if partialScan {
		return fmt.Sprintf("%s — showing %d (partial scan; at least %d matching in scanned rows, upstream transfer limit reached)\n", title, count, observed)
	}
	tot := observed
	if total != nil {
		tot = *total
	}
	if limitApplied {
		return fmt.Sprintf("%s — showing %d of %d matching (capped by --limit)\n", title, count, tot)
	}
	return fmt.Sprintf("%s — showing %d of %d matching\n", title, count, tot)
}

func renderNOTAMsHuman(ctx context.Context, w io.Writer, res *enaire.NOTAMListResult) error {
	var buf bytes.Buffer
	buf.WriteString(formatListHeader("ENAIRE Published UAS NOTAMs", res.Count, res.TotalMatching, res.ObservedMatching, res.PartialScan, res.LimitApplied))
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}
	if len(res.NOTAMs) == 0 {
		if res.PartialScan {
			fmt.Fprintln(&buf, "No matching NOTAMs found in the scanned partial page (additional upstream records were not scanned).")
		} else {
			fmt.Fprintln(&buf, "No NOTAMs match the current filters.")
		}
		return writeBytesWithContext(ctx, w, buf.Bytes())
	}
	fmt.Fprintf(&buf, "%-11s  %-4s  %-30s  %-20s  %-20s  %-18s  %-18s  %s\n", "NOTAM", "FIR", "TEMPORAL_STATUS", "START_UTC", "END_UTC", "SCHEDULE", "LEVELS", "SUMMARY")
	for _, n := range res.NOTAMs {
		fmt.Fprintf(&buf, "%-11s  %-4s  %-30s  %-20s  %-20s  %-18s  %-18s  %s\n",
			truncate(fallbackDash(n.NotamID), 11),
			fallbackDash(n.FIR),
			truncate(fallbackDash(n.TemporalStatus), 30),
			truncate(fallbackDash(n.ValidFromUTC), 20),
			truncate(fallbackDash(n.ValidUntilUTC), 20),
			truncate(fallbackDash(n.ItemD), 18),
			truncate(fallbackDash(n.FlyingLevels), 18),
			truncate(fallbackDash(n.ItemE), 60),
		)
	}
	return writeBytesWithContext(ctx, w, buf.Bytes())
}

func renderAvisosHuman(ctx context.Context, w io.Writer, res *enaire.AvisoListResult) error {
	var buf bytes.Buffer
	buf.WriteString(formatListHeader("ENAIRE Operational Avisos", res.Count, res.TotalMatching, res.ObservedMatching, res.PartialScan, res.LimitApplied))
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}
	if len(res.Avisos) == 0 {
		if res.PartialScan {
			fmt.Fprintln(&buf, "No matching avisos found in the scanned partial page (additional upstream records were not scanned).")
		} else {
			fmt.Fprintln(&buf, "No avisos match the current filters.")
		}
		return writeBytesWithContext(ctx, w, buf.Bytes())
	}
	fmt.Fprintf(&buf, "%-20s  %-28s  %s\n", "TYPE", "IDENT", "NAME / REMARKS")
	for _, a := range res.Avisos {
		desc := a.Name
		if desc == "" {
			desc = a.Remarks
		}
		fmt.Fprintf(&buf, "%-20s  %-28s  %s\n",
			truncate(fallbackDash(a.TypeCode), 20),
			truncate(fallbackDash(a.Ident), 28),
			truncate(fallbackDash(desc), 75),
		)
	}
	return writeBytesWithContext(ctx, w, buf.Bytes())
}

func renderZonesHuman(ctx context.Context, w io.Writer, res *enaire.ZoneListResult) error {
	var buf bytes.Buffer
	buf.WriteString(formatListHeader("ENAIRE Restricted UAS Zones", res.Count, res.TotalMatching, res.ObservedMatching, res.PartialScan, res.LimitApplied))
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}
	if len(res.Zones) == 0 {
		if res.PartialScan {
			fmt.Fprintln(&buf, "No matching restricted zones found in the scanned partial page (additional upstream records were not scanned).")
		} else {
			fmt.Fprintln(&buf, "No restricted zones match the current filters.")
		}
		return writeBytesWithContext(ctx, w, buf.Bytes())
	}
	fmt.Fprintf(&buf, "%-10s  %-22s  %-20s  %-6s  %s\n", "IDENT", "TYPE", "VERTICAL_LIMITS", "HOURS", "NAME")
	for _, z := range res.Zones {
		fmt.Fprintf(&buf, "%-10s  %-22s  %-20s  %-6s  %s\n",
			truncate(fallbackDash(z.Ident), 10),
			truncate(fallbackDash(z.TypeCode), 22),
			truncate(formatLimits(z.LowerLimit, z.UpperLimit), 20),
			truncate(fallbackDash(z.WorkHoursCode), 6),
			truncate(fallbackDash(z.Name), 60),
		)
	}
	return writeBytesWithContext(ctx, w, buf.Bytes())
}

func renderInfraHuman(ctx context.Context, w io.Writer, res *enaire.InfraListResult) error {
	var buf bytes.Buffer
	buf.WriteString(formatListHeader("ENAIRE Infrastructure UAS Zones", res.Count, res.TotalMatching, res.ObservedMatching, res.PartialScan, res.LimitApplied))
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}
	if len(res.InfraZones) == 0 {
		if res.PartialScan {
			fmt.Fprintln(&buf, "No matching infrastructure zones found in the scanned partial page (additional upstream records were not scanned).")
		} else {
			fmt.Fprintln(&buf, "No infrastructure zones match the current filters.")
		}
		return writeBytesWithContext(ctx, w, buf.Bytes())
	}
	fmt.Fprintf(&buf, "%-10s  %-18s  %-18s  %-18s  %s\n", "ID", "TYPE_CODE", "RESTRICTION", "LIMITS", "NAME / AUTHORITY")
	for _, z := range res.InfraZones {
		label := z.Name
		if label == "" {
			label = z.OtherReasonInfo
		}
		if label == "" {
			label = z.Authority
		}
		fmt.Fprintf(&buf, "%-10s  %-18s  %-18s  %-18s  %s\n",
			truncate(fallbackDash(z.Identifier), 10),
			truncate(fallbackDash(z.TypeCode), 18),
			truncate(fallbackDash(z.Type), 18),
			truncate(formatLimits(z.LowerLimit, z.UpperLimit), 18),
			truncate(fallbackDash(label), 50),
		)
	}
	return writeBytesWithContext(ctx, w, buf.Bytes())
}
