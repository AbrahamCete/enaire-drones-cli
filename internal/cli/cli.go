package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/AbrahamCete/enaire-drones-cli/internal/enaire"
)

const defaultCommandTimeout = 25 * time.Second

// App encapsulates CLI dependencies for testable execution.
type App struct {
	Version string
	Client  *enaire.Client
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	RunMCP  func(ctx context.Context, client *enaire.Client, in io.Reader, out io.Writer) error
}

// Run executes the CLI command and returns a stable exit code (0/1/2; 3 reserved).
func (a *App) Run(ctx context.Context, args []string) int {
	if a.Client == nil {
		a.Client = enaire.NewClient()
	}
	if a.Version == "" {
		a.Version = "dev"
	}

	if len(args) == 0 {
		if err := writeUsage(ctx, a.Stdout); err != nil {
			return writeError(a.Stderr, false, err)
		}
		return ExitOK
	}

	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "-h", "--help":
		if len(rest) > 0 {
			return writeError(a.Stderr, EffectiveHumanFlag(rest), &enaire.ValidationError{Message: fmt.Sprintf("unexpected argument %q for %s", rest[0], cmd)})
		}
		if err := writeUsage(ctx, a.Stdout); err != nil {
			return writeError(a.Stderr, false, err)
		}
		return ExitOK
	case "help":
		return a.runHelp(ctx, rest)
	case "version", "--version":
		return a.runVersion(ctx, rest)
	case "check":
		return a.runCheck(ctx, rest)
	case "notams":
		return a.runNOTAMs(ctx, rest)
	case "avisos":
		return a.runAvisos(ctx, rest)
	case "zonas":
		return a.runZones(ctx, rest)
	case "infra":
		return a.runInfra(ctx, rest)
	case "mcp":
		return a.runMCP(ctx, rest)
	default:
		return writeError(a.Stderr, EffectiveHumanFlag(args), &enaire.ValidationError{Message: fmt.Sprintf("unknown command %q (run 'enaire-drones help' for usage)", cmd)})
	}
}

func (a *App) runHelp(ctx context.Context, args []string) int {
	if len(args) == 0 {
		if err := writeUsage(ctx, a.Stdout); err != nil {
			return writeError(a.Stderr, false, err)
		}
		return ExitOK
	}
	if len(args) > 1 {
		return writeError(a.Stderr, EffectiveHumanFlag(args), &enaire.ValidationError{Message: "help accepts at most one command name"})
	}
	if strings.HasPrefix(args[0], "-") {
		return writeError(a.Stderr, EffectiveHumanFlag(args), &enaire.ValidationError{Message: fmt.Sprintf("unknown flag %q for help", args[0])})
	}
	text, ok := commandHelpText(args[0])
	if !ok {
		return writeError(a.Stderr, false, &enaire.ValidationError{Message: fmt.Sprintf("unknown help topic %q", args[0])})
	}
	if err := writeBytesWithContext(ctx, a.Stdout, []byte(text)); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runVersion(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("version")
	var human bool
	fs.BoolVar(&human, "human", false, "human-readable output")
	pos, err := parseFlags(fs, args, map[string]bool{"--human": true, "-human": true}, nil, nil, nil)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &enaire.ValidationError{Message: fmt.Sprintf("unexpected argument %q", pos[0])})
	}
	if human {
		line := fmt.Sprintf("enaire-drones-cli %s\n", sanitizeText(a.Version))
		if err := writeBytesWithContext(ctx, a.Stdout, []byte(line)); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(ctx, a.Stdout, map[string]string{"name": "enaire-drones-cli", "version": a.Version}); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runMCP(ctx context.Context, args []string) int {
	if len(args) > 0 {
		return writeError(a.Stderr, EffectiveHumanFlag(args), &enaire.ValidationError{Message: fmt.Sprintf("mcp does not accept arguments (got %q)", args[0])})
	}
	if a.RunMCP == nil {
		return writeError(a.Stderr, false, fmt.Errorf("MCP server runner is not configured"))
	}
	if err := a.RunMCP(ctx, a.Client, a.Stdin, a.Stdout); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runCheck(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("check")
	var (
		latRaw    string
		lonRaw    string
		radiusRaw string
		human     bool
		timeout   time.Duration
	)
	fs.StringVar(&latRaw, "lat", "", "WGS84 latitude in ENAIRE Spain coverage (19..45.5)")
	fs.StringVar(&lonRaw, "lon", "", "WGS84 longitude in ENAIRE Spain coverage (-25..6)")
	fs.StringVar(&radiusRaw, "radius", "", "optional search radius in meters (0..100000)")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.DurationVar(&timeout, "timeout", defaultCommandTimeout, "request timeout")

	boolFlags := map[string]bool{"--human": true, "-human": true}
	valFlags := map[string]bool{
		"--lat": true, "-lat": true,
		"--lon": true, "-lon": true,
		"--radius": true, "-radius": true,
		"--timeout": true, "-timeout": true,
	}
	numFlags := map[string]bool{
		"--lat": true, "-lat": true,
		"--lon": true, "-lon": true,
		"--radius": true, "-radius": true,
	}
	nonEmpty := map[string]bool{"lat": true, "lon": true, "radius": true, "timeout": true}

	pos, err := parseFlags(fs, args, boolFlags, valFlags, numFlags, nonEmpty)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if timeout <= 0 {
		return writeError(a.Stderr, human, &enaire.ValidationError{Message: "--timeout must be greater than 0"})
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &enaire.ValidationError{Message: fmt.Sprintf("unexpected argument %q for check", pos[0])})
	}

	seen := visitedFlags(fs)
	if !seen["lat"] || !seen["lon"] {
		return writeError(a.Stderr, human, &enaire.ValidationError{Message: "check requires both --lat and --lon"})
	}
	lat, err := enaire.ParseStrictDecimalInRange(latRaw, false, -90, 90, "--lat")
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	lon, err := enaire.ParseStrictDecimalInRange(lonRaw, false, -180, 180, "--lon")
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if err := enaire.ValidateCoordinates(lat, lon); err != nil {
		return writeError(a.Stderr, human, err)
	}
	radius := 0.0
	if seen["radius"] {
		radius, err = enaire.ParseStrictDecimalInRange(radiusRaw, false, 0, int64(enaire.MaxRadiusMeters), "--radius")
		if err != nil {
			return writeError(a.Stderr, human, err)
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := a.Client.CheckLocation(reqCtx, lat, lon, radius)
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderCheckHuman(ctx, a.Stdout, res); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(ctx, a.Stdout, res); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runNOTAMs(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("notams")
	var (
		latRaw    string
		lonRaw    string
		radiusRaw string
		fir       string
		search    string
		limitRaw  string
		human     bool
		timeout   time.Duration
	)
	fs.StringVar(&latRaw, "lat", "", "optional WGS84 latitude")
	fs.StringVar(&lonRaw, "lon", "", "optional WGS84 longitude")
	fs.StringVar(&radiusRaw, "radius", "", "optional spatial radius in meters")
	fs.StringVar(&fir, "fir", "", "filter by 4-letter ICAO FIR (e.g. LECM, LECB, GCCC)")
	fs.StringVar(&search, "search", "", "accent-insensitive text filter")
	fs.StringVar(&limitRaw, "limit", strconv.Itoa(enaire.DefaultListLimit), "maximum records to return (0 for all scanned)")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.DurationVar(&timeout, "timeout", defaultCommandTimeout, "request timeout")

	boolFlags := map[string]bool{"--human": true, "-human": true}
	valFlags := map[string]bool{
		"--lat": true, "-lat": true,
		"--lon": true, "-lon": true,
		"--radius": true, "-radius": true,
		"--fir": true, "-fir": true,
		"--search": true, "-search": true,
		"--limit": true, "-limit": true,
		"--timeout": true, "-timeout": true,
	}
	numFlags := map[string]bool{
		"--lat": true, "-lat": true,
		"--lon": true, "-lon": true,
		"--radius": true, "-radius": true,
		"--limit": true, "-limit": true,
	}
	nonEmpty := map[string]bool{"lat": true, "lon": true, "radius": true, "fir": true, "search": true, "limit": true, "timeout": true}

	pos, err := parseFlags(fs, args, boolFlags, valFlags, numFlags, nonEmpty)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if timeout <= 0 {
		return writeError(a.Stderr, human, &enaire.ValidationError{Message: "--timeout must be greater than 0"})
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &enaire.ValidationError{Message: fmt.Sprintf("unexpected argument %q for notams", pos[0])})
	}

	spatial, err := parseOptionalSpatialFlags(fs, latRaw, lonRaw, radiusRaw)
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	limit, err := enaire.ParseBase10Int(limitRaw, 0, enaire.MaxLimit, "--limit")
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if fir != "" {
		if _, err := enaire.ValidateFIR(fir); err != nil {
			return writeError(a.Stderr, human, err)
		}
	}
	if err := enaire.ValidateSearch(search); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := a.Client.ListNOTAMs(reqCtx, enaire.NOTAMQueryOptions{
		Spatial: spatial,
		FIR:     fir,
		Search:  search,
		Limit:   limit,
	})
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderNOTAMsHuman(ctx, a.Stdout, res); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(ctx, a.Stdout, res); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runAvisos(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("avisos")
	var (
		latRaw    string
		lonRaw    string
		radiusRaw string
		search    string
		limitRaw  string
		human     bool
		timeout   time.Duration
	)
	fs.StringVar(&latRaw, "lat", "", "optional WGS84 latitude")
	fs.StringVar(&lonRaw, "lon", "", "optional WGS84 longitude")
	fs.StringVar(&radiusRaw, "radius", "", "optional spatial radius in meters")
	fs.StringVar(&search, "search", "", "accent-insensitive text filter")
	fs.StringVar(&limitRaw, "limit", strconv.Itoa(enaire.DefaultListLimit), "maximum records to return (0 for all scanned)")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.DurationVar(&timeout, "timeout", defaultCommandTimeout, "request timeout")

	boolFlags := map[string]bool{"--human": true, "-human": true}
	valFlags := map[string]bool{
		"--lat": true, "-lat": true,
		"--lon": true, "-lon": true,
		"--radius": true, "-radius": true,
		"--search": true, "-search": true,
		"--limit": true, "-limit": true,
		"--timeout": true, "-timeout": true,
	}
	numFlags := map[string]bool{
		"--lat": true, "-lat": true,
		"--lon": true, "-lon": true,
		"--radius": true, "-radius": true,
		"--limit": true, "-limit": true,
	}
	nonEmpty := map[string]bool{"lat": true, "lon": true, "radius": true, "search": true, "limit": true, "timeout": true}

	pos, err := parseFlags(fs, args, boolFlags, valFlags, numFlags, nonEmpty)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if timeout <= 0 {
		return writeError(a.Stderr, human, &enaire.ValidationError{Message: "--timeout must be greater than 0"})
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &enaire.ValidationError{Message: fmt.Sprintf("unexpected argument %q for avisos", pos[0])})
	}

	spatial, err := parseOptionalSpatialFlags(fs, latRaw, lonRaw, radiusRaw)
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	limit, err := enaire.ParseBase10Int(limitRaw, 0, enaire.MaxLimit, "--limit")
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if err := enaire.ValidateSearch(search); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := a.Client.ListAvisos(reqCtx, enaire.AvisoQueryOptions{
		Spatial: spatial,
		Search:  search,
		Limit:   limit,
	})
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderAvisosHuman(ctx, a.Stdout, res); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(ctx, a.Stdout, res); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runZones(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("zonas")
	var (
		latRaw    string
		lonRaw    string
		radiusRaw string
		zoneType  string
		search    string
		limitRaw  string
		human     bool
		timeout   time.Duration
	)
	fs.StringVar(&latRaw, "lat", "", "optional WGS84 latitude")
	fs.StringVar(&lonRaw, "lon", "", "optional WGS84 longitude")
	fs.StringVar(&radiusRaw, "radius", "", "optional spatial radius in meters")
	fs.StringVar(&zoneType, "type", "", "filter by zone type (e.g. R-Restringida, P-Prohibida, TRA, TSA, ENR_5_5)")
	fs.StringVar(&search, "search", "", "accent-insensitive text filter")
	fs.StringVar(&limitRaw, "limit", strconv.Itoa(enaire.DefaultListLimit), "maximum records to return (0 for all scanned)")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.DurationVar(&timeout, "timeout", defaultCommandTimeout, "request timeout")

	boolFlags := map[string]bool{"--human": true, "-human": true}
	valFlags := map[string]bool{
		"--lat": true, "-lat": true,
		"--lon": true, "-lon": true,
		"--radius": true, "-radius": true,
		"--type": true, "-type": true,
		"--search": true, "-search": true,
		"--limit": true, "-limit": true,
		"--timeout": true, "-timeout": true,
	}
	numFlags := map[string]bool{
		"--lat": true, "-lat": true,
		"--lon": true, "-lon": true,
		"--radius": true, "-radius": true,
		"--limit": true, "-limit": true,
	}
	nonEmpty := map[string]bool{"lat": true, "lon": true, "radius": true, "type": true, "search": true, "limit": true, "timeout": true}

	pos, err := parseFlags(fs, args, boolFlags, valFlags, numFlags, nonEmpty)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if timeout <= 0 {
		return writeError(a.Stderr, human, &enaire.ValidationError{Message: "--timeout must be greater than 0"})
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &enaire.ValidationError{Message: fmt.Sprintf("unexpected argument %q for zonas", pos[0])})
	}

	spatial, err := parseOptionalSpatialFlags(fs, latRaw, lonRaw, radiusRaw)
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	limit, err := enaire.ParseBase10Int(limitRaw, 0, enaire.MaxLimit, "--limit")
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if err := enaire.ValidateZoneType(zoneType); err != nil {
		return writeError(a.Stderr, human, err)
	}
	if err := enaire.ValidateSearch(search); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := a.Client.ListZones(reqCtx, enaire.ZoneQueryOptions{
		Spatial: spatial,
		Type:    zoneType,
		Search:  search,
		Limit:   limit,
	})
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderZonesHuman(ctx, a.Stdout, res); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(ctx, a.Stdout, res); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runInfra(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("infra")
	var (
		latRaw    string
		lonRaw    string
		radiusRaw string
		search    string
		limitRaw  string
		human     bool
		timeout   time.Duration
	)
	fs.StringVar(&latRaw, "lat", "", "optional WGS84 latitude")
	fs.StringVar(&lonRaw, "lon", "", "optional WGS84 longitude")
	fs.StringVar(&radiusRaw, "radius", "", "optional spatial radius in meters")
	fs.StringVar(&search, "search", "", "accent-insensitive text filter")
	fs.StringVar(&limitRaw, "limit", strconv.Itoa(enaire.DefaultListLimit), "maximum records to return (0 for all scanned)")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.DurationVar(&timeout, "timeout", defaultCommandTimeout, "request timeout")

	boolFlags := map[string]bool{"--human": true, "-human": true}
	valFlags := map[string]bool{
		"--lat": true, "-lat": true,
		"--lon": true, "-lon": true,
		"--radius": true, "-radius": true,
		"--search": true, "-search": true,
		"--limit": true, "-limit": true,
		"--timeout": true, "-timeout": true,
	}
	numFlags := map[string]bool{
		"--lat": true, "-lat": true,
		"--lon": true, "-lon": true,
		"--radius": true, "-radius": true,
		"--limit": true, "-limit": true,
	}
	nonEmpty := map[string]bool{"lat": true, "lon": true, "radius": true, "search": true, "limit": true, "timeout": true}

	pos, err := parseFlags(fs, args, boolFlags, valFlags, numFlags, nonEmpty)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if timeout <= 0 {
		return writeError(a.Stderr, human, &enaire.ValidationError{Message: "--timeout must be greater than 0"})
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &enaire.ValidationError{Message: fmt.Sprintf("unexpected argument %q for infra", pos[0])})
	}

	spatial, err := parseOptionalSpatialFlags(fs, latRaw, lonRaw, radiusRaw)
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	limit, err := enaire.ParseBase10Int(limitRaw, 0, enaire.MaxLimit, "--limit")
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if err := enaire.ValidateSearch(search); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := a.Client.ListInfra(reqCtx, enaire.InfraQueryOptions{
		Spatial: spatial,
		Search:  search,
		Limit:   limit,
	})
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderInfraHuman(ctx, a.Stdout, res); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(ctx, a.Stdout, res); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func visitedFlags(fs *flag.FlagSet) map[string]bool {
	seen := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		seen[f.Name] = true
	})
	return seen
}

func parseOptionalSpatialFlags(fs *flag.FlagSet, latRaw, lonRaw, radiusRaw string) (*enaire.SpatialQuery, error) {
	seen := visitedFlags(fs)
	if seen["lat"] != seen["lon"] {
		return nil, &enaire.ValidationError{Message: "--lat and --lon must be provided together"}
	}
	if !seen["lat"] && !seen["lon"] {
		if seen["radius"] {
			return nil, &enaire.ValidationError{Message: "--radius requires both --lat and --lon"}
		}
		return nil, nil
	}
	lat, err := enaire.ParseStrictDecimalInRange(latRaw, false, -90, 90, "--lat")
	if err != nil {
		return nil, err
	}
	lon, err := enaire.ParseStrictDecimalInRange(lonRaw, false, -180, 180, "--lon")
	if err != nil {
		return nil, err
	}
	if err := enaire.ValidateCoordinates(lat, lon); err != nil {
		return nil, err
	}
	radius := 0.0
	if seen["radius"] {
		radius, err = enaire.ParseStrictDecimalInRange(radiusRaw, false, 0, int64(enaire.MaxRadiusMeters), "--radius")
		if err != nil {
			return nil, err
		}
	}
	return &enaire.SpatialQuery{Lat: lat, Lon: lon, RadiusMeters: radius}, nil
}

// EffectiveHumanFlag mirrors Go's flag bool parsing (strconv.ParseBool, respecting "--").
func EffectiveHumanFlag(args []string) bool {
	human := false
	for _, tok := range args {
		if tok == "--" {
			break
		}
		if tok == "--human" || tok == "-human" {
			human = true
			continue
		}
		if strings.HasPrefix(tok, "--human=") || strings.HasPrefix(tok, "-human=") {
			idx := strings.IndexByte(tok, '=')
			if v, err := strconv.ParseBool(tok[idx+1:]); err == nil {
				human = v
			}
		}
	}
	return human
}

// isNegativeNumberToken checks whether tok is a negative numeric literal (e.g. "-3.7038", "-10")
// so negative longitudes/latitudes work naturally as `--lon -3.7038` while still rejecting flags like `--human`.
func isNegativeNumberToken(tok string) bool {
	if len(tok) < 2 || tok[0] != '-' {
		return false
	}
	if tok[1] < '0' || tok[1] > '9' {
		if tok[1] != '.' || len(tok) < 3 || tok[2] < '0' || tok[2] > '9' {
			return false
		}
	}
	v, err := strconv.ParseFloat(tok, 64)
	return err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
}

func flagBareName(tok string) string {
	return strings.TrimLeft(tok, "-")
}

// parseFlags allows flags in any order, strictly enforces "--", and rejects empty/whitespace
// values on EVERY occurrence of nonEmptyFlags (L03) even when a later duplicate overrides it.
func parseFlags(fs *flag.FlagSet, args []string, boolFlags, valFlags, numFlags, nonEmptyFlags map[string]bool) ([]string, error) {
	var flagArgs []string
	var posArgs []string

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			posArgs = append(posArgs, tok)
			continue
		}
		if tok == "-h" || tok == "--help" {
			return nil, &enaire.ValidationError{Message: fmt.Sprintf("run 'enaire-drones help %s' for command usage", fs.Name())}
		}
		if eqIdx := strings.IndexByte(tok, '='); eqIdx >= 0 {
			flagTok := tok[:eqIdx]
			val := tok[eqIdx+1:]
			if !boolFlags[flagTok] && !valFlags[flagTok] {
				return nil, &enaire.ValidationError{Message: fmt.Sprintf("unknown flag %q", flagTok)}
			}
			if nonEmptyFlags[flagBareName(flagTok)] && strings.TrimSpace(val) == "" {
				return nil, &enaire.ValidationError{Message: fmt.Sprintf("--%s must not be empty", flagBareName(flagTok))}
			}
			flagArgs = append(flagArgs, tok)
			continue
		}
		if boolFlags[tok] {
			flagArgs = append(flagArgs, tok)
			continue
		}
		if valFlags[tok] {
			if i+1 >= len(args) {
				return nil, &enaire.ValidationError{Message: fmt.Sprintf("flag %s requires a value", tok)}
			}
			next := args[i+1]
			if next == "--" || (strings.HasPrefix(next, "-") && next != "-" && !(numFlags[tok] && isNegativeNumberToken(next))) {
				return nil, &enaire.ValidationError{Message: fmt.Sprintf("flag %s requires a value (got option %q; pass %s=%s for a literal leading dash)", tok, next, tok, next)}
			}
			if nonEmptyFlags[flagBareName(tok)] && strings.TrimSpace(next) == "" {
				return nil, &enaire.ValidationError{Message: fmt.Sprintf("--%s must not be empty", flagBareName(tok))}
			}
			flagArgs = append(flagArgs, tok, next)
			i++
			continue
		}
		return nil, &enaire.ValidationError{Message: fmt.Sprintf("unknown flag %q", tok)}
	}

	if err := fs.Parse(flagArgs); err != nil {
		return nil, &enaire.ValidationError{Message: err.Error()}
	}
	posArgs = append(posArgs, fs.Args()...)
	return posArgs, nil
}

func writeUsage(ctx context.Context, w io.Writer) error {
	const usage = `enaire-drones — Spain ENAIRE Drones CLI & read-only stdio MCP server

Usage:
  enaire-drones <command> [flags]

Commands:
  check      Check seven ENAIRE Drones layers at a WGS84 coordinate (--lat, --lon, [--radius])
  notams     List published UAS NOTAMs (optional spatial filter, --fir, --search, --limit)
  avisos     List operational UAS avisos (optional spatial filter, --search, --limit)
  zonas      List restricted UAS geographic zones (optional spatial filter, --type, --search, --limit)
  infra      List infrastructure UAS geographic zones (optional spatial filter, --search, --limit)
  mcp        Run strictly read-only JSON-RPC 2.0 MCP server over stdio
  version    Print CLI version
  help       Show general or per-command help (enaire-drones help [command])

Output modes:
  Data commands and version emit JSON on stdout by default (pass --human for terminal-safe text).
  help / --help emit plain text; mcp speaks JSON-RPC 2.0 over stdin/stdout.

Common flags:
  --human               Terminal-safe human output (default: JSON for data/version)
  --timeout <duration>  Request timeout (default: 25s)

Exit codes:
  0  Success (including valid queries that return zero matches)
  1  Upstream, network, ArcGIS error, rate-limit (403/429), malformed response, or stdout write error
  2  Invalid arguments, flags, coordinates/radius/FIR/limit, or invalid ENAIRE_DRONES_BASE_URL
  3  Reserved for resource-not-found lookups (no current command returns 3)
`
	return writeBytesWithContext(ctx, w, []byte(usage))
}

func commandHelpText(cmd string) (string, bool) {
	switch cmd {
	case "check":
		return "Usage: enaire-drones check --lat <lat> --lon <lon> [--radius <meters>] [--human] [--timeout 25s]\n" +
			"Queries seven ENAIRE Drones ArcGIS REST layers (published UAS NOTAMs, operational avisos, restricted UAS zones,\n" +
			"aerodrome zones, EAC/FIZ airspace zones, infrastructure zones, and general urban notices) intersecting the WGS84\n" +
			"point within ENAIRE Spain FIR/UIR coverage (lat [19, 45.5], lon [-25, 6]; default --radius 0 = exact point; max 100000m).\n" +
			"Note: informational only; has_restrictions=null when omitted layers remain (aeromodelling, RVF, ENP) and NEVER\n" +
			"guarantees flight legality. Operational avisos (e.g. PROHIBIDO VFR, danger areas) are reported separately and must be inspected.\n", true
	case "notams":
		return "Usage: enaire-drones notams [--lat <lat> --lon <lon> [--radius <m>]] [--fir <ICAO>] [--search <text>] [--limit 50] [--human] [--timeout 25s]\n" +
			"List published UAS NOTAMs from ENAIRE (NOTAM_UAS_APP_V3/MapServer/1) with temporal status, UTC/Madrid validity, and item D schedule.\n" +
			"Example FIRs: LECM, LECB, GCCC.\n", true
	case "avisos":
		return "Usage: enaire-drones avisos [--lat <lat> --lon <lon> [--radius <m>]] [--search <text>] [--limit 50] [--human] [--timeout 25s]\n" +
			"List operational UAS avisos (COATS, PROHIBIDO VFR, danger areas, fauna notices, etc.) from Drones_ZG_Aero_V3/MapServer/2.\n" +
			"Note: in 'check', avisos are reported separately and do not flip has_restrictions by themselves — always inspect them.\n", true
	case "zonas":
		return "Usage: enaire-drones zonas [--lat <lat> --lon <lon> [--radius <m>]] [--type <type>] [--search <text>] [--limit 50] [--human] [--timeout 25s]\n" +
			"List restricted UAS geographic zones (R-Restringida, P-Prohibida, TRA, TSA, ENR_5_5) from Drones_ZG_Aero_V3/MapServer/10.\n", true
	case "infra":
		return "Usage: enaire-drones infra [--lat <lat> --lon <lon> [--radius <m>]] [--search <text>] [--limit 50] [--human] [--timeout 25s]\n" +
			"List infrastructure UAS geographic zones (~14,000+ records nationwide; filtered queries paginate deterministically within bounded page limits).\n", true
	case "mcp":
		return "Usage: enaire-drones mcp\nRun the strictly read-only JSON-RPC 2.0 MCP server over stdin/stdout.\n", true
	case "version":
		return "Usage: enaire-drones version [--human]\nPrint the CLI version.\n", true
	case "help":
		return "Usage: enaire-drones help [command]\nShow general usage or detailed help for one command (check, notams, avisos, zonas, infra, mcp, version, help).\n", true
	default:
		return "", false
	}
}
