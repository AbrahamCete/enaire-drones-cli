package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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

func writeJSON(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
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

func renderCheckHuman(w io.Writer, res *enaire.LocationCheckResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "ENAIRE Drones Location Check — %.6f, %.6f (radius %.0fm)\n", res.Latitude, res.Longitude, res.RadiusMeters)
	fmt.Fprintf(&buf, "Has Restrictions: %v | Urban Notice Applicable: %v | Retrieved: %s\n",
		res.HasRestrictions, res.UrbanNoticeApplicable, sanitizeText(res.RetrievedAt))
	fmt.Fprintf(&buf, "Counts: restricted_zones=%d, notams=%d, avisos=%d, infrastructure_zones=%d, urban_notices=%d\n",
		res.Counts.RestrictedZones, res.Counts.NOTAMs, res.Counts.Avisos, res.Counts.InfrastructureZones, res.Counts.UrbanNotices)
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}

	if len(res.RestrictedZones) > 0 {
		fmt.Fprintf(&buf, "\nRestricted Zones (%d):\n", len(res.RestrictedZones))
		for _, z := range res.RestrictedZones {
			fmt.Fprintf(&buf, "  %-10s  %-22s  %-20s  %-6s  %s\n",
				truncate(fallbackDash(z.Ident), 10),
				truncate(fallbackDash(z.TypeCode), 22),
				truncate(formatLimits(z.LowerLimit, z.UpperLimit), 20),
				truncate(fallbackDash(z.WorkHoursCode), 6),
				sanitizeText(z.Name),
			)
		}
	}

	if len(res.NOTAMs) > 0 {
		fmt.Fprintf(&buf, "\nActive NOTAMs (%d):\n", len(res.NOTAMs))
		for _, n := range res.NOTAMs {
			fmt.Fprintf(&buf, "  %-11s  %-4s  %-22s  %s\n",
				truncate(fallbackDash(n.NotamID), 11),
				fallbackDash(n.FIR),
				truncate(fallbackDash(n.FlyingLevels), 22),
				truncate(sanitizeText(n.ItemE), 90),
			)
		}
	}

	if len(res.Avisos) > 0 {
		fmt.Fprintf(&buf, "\nOperational Avisos (%d):\n", len(res.Avisos))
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
			fmt.Fprintf(&buf, "  %-10s  %-18s  %-18s  %-16s  %s\n",
				truncate(fallbackDash(z.Identifier), 10),
				truncate(fallbackDash(z.TypeCode), 18),
				truncate(fallbackDash(z.Type), 18),
				truncate(formatLimits(z.LowerLimit, z.UpperLimit), 16),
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
	_, err := w.Write(buf.Bytes())
	return err
}

func renderNOTAMsHuman(w io.Writer, res *enaire.NOTAMListResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "ENAIRE Active UAS NOTAMs — showing %d of %d matching (truncated=%v)\n",
		res.Count, res.TotalMatching, res.Truncated)
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}
	if len(res.NOTAMs) == 0 {
		fmt.Fprintln(&buf, "No NOTAMs match the current filters.")
		_, err := w.Write(buf.Bytes())
		return err
	}
	fmt.Fprintf(&buf, "%-11s  %-4s  %-20s  %-22s  %s\n", "NOTAM", "FIR", "VALID_UNTIL_UTC", "LEVELS", "SUMMARY")
	for _, n := range res.NOTAMs {
		fmt.Fprintf(&buf, "%-11s  %-4s  %-20s  %-22s  %s\n",
			truncate(fallbackDash(n.NotamID), 11),
			fallbackDash(n.FIR),
			truncate(fallbackDash(n.ValidUntilUTC), 20),
			truncate(fallbackDash(n.FlyingLevels), 22),
			truncate(fallbackDash(n.ItemE), 70),
		)
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func renderAvisosHuman(w io.Writer, res *enaire.AvisoListResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "ENAIRE Operational Avisos — showing %d of %d matching (truncated=%v)\n",
		res.Count, res.TotalMatching, res.Truncated)
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}
	if len(res.Avisos) == 0 {
		fmt.Fprintln(&buf, "No avisos match the current filters.")
		_, err := w.Write(buf.Bytes())
		return err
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
	_, err := w.Write(buf.Bytes())
	return err
}

func renderZonesHuman(w io.Writer, res *enaire.ZoneListResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "ENAIRE Restricted UAS Zones — showing %d of %d matching (truncated=%v)\n",
		res.Count, res.TotalMatching, res.Truncated)
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}
	if len(res.Zones) == 0 {
		fmt.Fprintln(&buf, "No restricted zones match the current filters.")
		_, err := w.Write(buf.Bytes())
		return err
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
	_, err := w.Write(buf.Bytes())
	return err
}

func renderInfraHuman(w io.Writer, res *enaire.InfraListResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "ENAIRE Infrastructure UAS Zones — showing %d of %d matching (truncated=%v)\n",
		res.Count, res.TotalMatching, res.Truncated)
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}
	if len(res.InfraZones) == 0 {
		fmt.Fprintln(&buf, "No infrastructure zones match the current filters.")
		_, err := w.Write(buf.Bytes())
		return err
	}
	fmt.Fprintf(&buf, "%-10s  %-18s  %-18s  %-16s  %s\n", "ID", "TYPE_CODE", "RESTRICTION", "LIMITS", "NAME / AUTHORITY")
	for _, z := range res.InfraZones {
		label := z.Name
		if label == "" {
			label = z.OtherReasonInfo
		}
		if label == "" {
			label = z.Authority
		}
		fmt.Fprintf(&buf, "%-10s  %-18s  %-18s  %-16s  %s\n",
			truncate(fallbackDash(z.Identifier), 10),
			truncate(fallbackDash(z.TypeCode), 18),
			truncate(fallbackDash(z.Type), 18),
			truncate(formatLimits(z.LowerLimit, z.UpperLimit), 16),
			truncate(fallbackDash(label), 50),
		)
	}
	_, err := w.Write(buf.Bytes())
	return err
}
