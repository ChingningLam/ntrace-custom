package printer

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/fatih/color"
	"golang.org/x/term"

	"github.com/nxtrace/NTrace-core/internal/hoprender"
	"github.com/nxtrace/NTrace-core/ipgeo"
	"github.com/nxtrace/NTrace-core/trace"
)

const narrowTerminalThreshold = 85

var detectTerminalWidthFn = detectTerminalWidth

func detectTerminalWidth() int {
	if raw := strings.TrimSpace(os.Getenv("NEXTTRACE_COLUMNS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	fd := int(os.Stdout.Fd())
	if !term.IsTerminal(fd) {
		return 0
	}
	width, _, err := term.GetSize(fd)
	if err != nil || width <= 0 {
		return 0
	}
	return width
}

func isNarrowTerminal() bool {
	w := detectTerminalWidthFn()
	return w > 0 && w < narrowTerminalThreshold
}

func renderAdaptiveRealtimeHopLine(res *trace.Result, ttl int, group hoprender.Group, blockDisplay bool) {
	if isNarrowTerminal() {
		renderCompactRealtimeHopLine(res, ttl, group, blockDisplay)
		return
	}
	renderWideRealtimeHopLine(res, ttl, group, blockDisplay)
}

func renderWideRealtimeHopLine(res *trace.Result, ttl int, group hoprender.Group, blockDisplay bool) {
	if blockDisplay {
		fmt.Fprintf(color.Output, "%4s", "")
	}

	hop := &res.Hops[ttl][group.Index]
	ensureHopGeo(hop)
	applyRTTGeoCalibration(res, ttl, hop, group.IP)
	applyLangSetting(hop)

	isIPv6 := printRealtimeIPColumn(group.IP)
	whoisPrefix := formatWhoisPrefix(hop.Geo.Whois, true)
	highlight := highlightRealtimeBackbone(hop, whoisPrefix)
	printASNColumn(hop, highlight)
	if !isIPv6 {
		printWhoisColumn(whoisPrefix, highlight)
	}
	printCleanWideLocationLine(hop, group.IP, isIPv6)
	printTimingSeries(group.Timings)
	printHopMPLS(hop.MPLS)
	fmt.Fprintln(color.Output)
}

func printCleanWideLocationLine(hop *trace.Hop, ip string, isIPv6 bool) {
	hostname := displayRealtimeHostname(ip, hop.Hostname)
	hostWidth := "%-39s"
	if isIPv6 {
		hostWidth = "%-32s"
	}

	locParts := compactNonEmpty(hop.Geo.Country, hop.Geo.Prov, hop.Geo.City, hop.Geo.District)
	owner := strings.TrimSpace(hop.Geo.Owner)

	if len(locParts) > 0 {
		fmt.Fprintf(color.Output, " %s", color.New(color.FgWhite, color.Bold).Sprintf("%s", strings.Join(locParts, " ")))
	}
	if owner != "" {
		fmt.Fprintf(color.Output, " %s", owner)
	}
	fmt.Fprintf(color.Output, "\n    %s   ", color.New(color.FgHiBlack, color.Bold).Sprintf(hostWidth, hostname))
}

func renderCompactRealtimeHopLine(res *trace.Result, ttl int, group hoprender.Group, blockDisplay bool) {
	if blockDisplay {
		fmt.Fprintf(color.Output, "%4s", "")
	}

	hop := &res.Hops[ttl][group.Index]
	ensureHopGeo(hop)
	applyRTTGeoCalibration(res, ttl, hop, group.IP)
	applyLangSetting(hop)

	cols := detectTerminalWidthFn()
	if cols <= 0 {
		cols = 60
	}

	ipText := displayRealtimeIP(group.IP)
	whoisPrefix := formatWhoisPrefix(hop.Geo.Whois, true)
	highlight := highlightRealtimeBackbone(hop, whoisPrefix)

	asnText := ""
	if hop.Geo.Asnumber != "" {
		asnText = "AS" + hop.Geo.Asnumber
	}

	metaStyle := color.New(color.FgHiGreen, color.Bold)
	if highlight {
		metaStyle = color.New(color.FgHiYellow, color.Bold)
	}

	// Line 1: IP + ASN (+ [whois] if it fits cleanly on the same line).
	fmt.Fprintf(color.Output, "%s", color.New(color.FgWhite, color.Bold).Sprintf("%s", ipText))
	used := 4 + len(ipText)

	asnPlaced := false
	if asnText != "" && used+2+len(asnText) <= cols {
		fmt.Fprintf(color.Output, "  %s", metaStyle.Sprintf("%s", asnText))
		used += 2 + len(asnText)
		asnPlaced = true
	}

	whoisPlaced := false
	if whoisPrefix != "" && asnPlaced && used+1+len(whoisPrefix) <= cols {
		fmt.Fprintf(color.Output, " %s", metaStyle.Sprintf("%s", whoisPrefix))
		whoisPlaced = true
	} else if whoisPrefix != "" && asnText == "" && used+2+len(whoisPrefix) <= cols {
		fmt.Fprintf(color.Output, "  %s", metaStyle.Sprintf("%s", whoisPrefix))
		whoisPlaced = true
	}
	fmt.Fprintln(color.Output)

	// Optional overflow meta line (e.g. long IPv6 on a very narrow portrait phone).
	var overflowMeta []string
	if asnText != "" && !asnPlaced {
		overflowMeta = append(overflowMeta, metaStyle.Sprintf("%s", asnText))
	}
	if whoisPrefix != "" && !whoisPlaced {
		overflowMeta = append(overflowMeta, metaStyle.Sprintf("%s", whoisPrefix))
	}
	if len(overflowMeta) > 0 {
		fmt.Fprintf(color.Output, "    %s\n", strings.Join(overflowMeta, " "))
	}

	// Line 2: compact location + owner (no empty padding spaces).
	locParts := compactNonEmpty(hop.Geo.Country, hop.Geo.Prov, hop.Geo.City, hop.Geo.District)
	owner := strings.TrimSpace(hop.Geo.Owner)
	if len(locParts) > 0 || owner != "" {
		fmt.Fprint(color.Output, "    ")
		if len(locParts) > 0 {
			fmt.Fprintf(color.Output, "%s", color.New(color.FgWhite, color.Bold).Sprintf("%s", strings.Join(locParts, " ")))
			if owner != "" {
				fmt.Fprint(color.Output, " ")
			}
		}
		if owner != "" {
			fmt.Fprint(color.Output, owner)
		}
		fmt.Fprintln(color.Output)
	}

	// Optional line: rDNS hostname (only when present, never prints 39 blank padding chars).
	if hostname := displayRealtimeHostname(group.IP, hop.Hostname); hostname != "" {
		maxHost := cols - 4
		if maxHost < 16 {
			maxHost = 16
		}
		fmt.Fprintf(color.Output, "    %s\n", color.New(color.FgHiBlack, color.Bold).Sprintf("%s", truncateASCIIWidth(hostname, maxHost)))
	}

	// Final line: latency series.
	fmt.Fprint(color.Output, "    ")
	printTimingSeries(group.Timings)
	printHopMPLS(hop.MPLS)
	fmt.Fprintln(color.Output)
}

// applyRTTGeoCalibration uses optical-fiber speed-of-light bounds (~100 km/ms RTT)
// to resolve location disagreements between the custom API and official NextTrace API.
func applyRTTGeoCalibration(res *trace.Result, ttl int, hop *trace.Hop, ip string) {
	if res == nil || hop == nil || hop.Geo == nil || hop.RTT <= 0 {
		return
	}
	if !hasGeoCoords(hop.Geo) {
		return
	}
	alt, ok := ipgeo.LookupAltGeo(ip)
	if !ok || !hasGeoCoords(alt) {
		return
	}

	prevHop := findPrevLocatedHop(res, ttl)
	if prevHop == nil || prevHop.RTT <= 0 {
		return
	}

	deltaMs := (hop.RTT - prevHop.RTT).Seconds() * 1000.0
	if deltaMs < 2.0 {
		deltaMs = 2.0
	}
	// Optical fiber round-trip theoretical max is ~100 km/ms; add 350 km margin for jitter.
	maxPossibleKm := deltaMs*100.0 + 350.0

	distCur := haversineKm(prevHop.Geo.Lat, prevHop.Geo.Lng, hop.Geo.Lat, hop.Geo.Lng)
	distAlt := haversineKm(prevHop.Geo.Lat, prevHop.Geo.Lng, alt.Lat, alt.Lng)

	if distCur > maxPossibleKm && distAlt <= maxPossibleKm && distAlt < distCur*0.6 {
		hop.Geo.Country = alt.Country
		hop.Geo.CountryEn = alt.CountryEn
		hop.Geo.Prov = alt.Prov
		hop.Geo.ProvEn = alt.ProvEn
		hop.Geo.City = alt.City
		hop.Geo.CityEn = alt.CityEn
		hop.Geo.District = alt.District
		hop.Geo.Lat = alt.Lat
		hop.Geo.Lng = alt.Lng
		if alt.Whois != "" && hop.Geo.Whois == "" {
			hop.Geo.Whois = alt.Whois
		}
	}
}

func findPrevLocatedHop(res *trace.Result, ttl int) *trace.Hop {
	for i := ttl - 1; i >= 0; i-- {
		for j := range res.Hops[i] {
			cand := &res.Hops[i][j]
			if cand.Success && cand.RTT > 0 && cand.Geo != nil && hasGeoCoords(cand.Geo) {
				return cand
			}
		}
	}
	return nil
}

func hasGeoCoords(g *ipgeo.IPGeoData) bool {
	if g == nil {
		return false
	}
	return !(math.Abs(g.Lat) < 1e-6 && math.Abs(g.Lng) < 1e-6)
}

func haversineKm(lat1, lng1, lat2, lng2 float64) float64 {
	const earthRadiusKm = 6371.0
	dLat := (lat2 - lat1) * math.Pi / 180.0
	dLng := (lng2 - lng1) * math.Pi / 180.0
	rad1 := lat1 * math.Pi / 180.0
	rad2 := lat2 * math.Pi / 180.0
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(rad1)*math.Cos(rad2)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * earthRadiusKm * math.Asin(math.Sqrt(a))
}

func compactNonEmpty(values ...string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func truncateASCIIWidth(s string, maxCols int) string {
	if len(s) <= maxCols {
		return s
	}
	if maxCols <= 3 {
		return s[:maxCols]
	}
	return s[:maxCols-1] + "…"
}
