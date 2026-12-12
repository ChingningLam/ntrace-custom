package ipgeo

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nxtrace/NTrace-core/util"
	"github.com/nxtrace/NTrace-core/wshandle"
)

const (
	// CustomAPIProvider is the user-facing provider name for the custom GeoIP endpoint.
	CustomAPIProvider = "custom"
	// SourceNamespaceCustomAPI identifies the custom GeoIP provider in cache keys.
	SourceNamespaceCustomAPI = "custom"

	defaultCustomConfigPath = "/etc/nexttrace.conf"
	customAPIMaxBodyBytes   = 1 << 20
	maxAltGeoCacheEntries   = 512
)

type customAPIConfig struct {
	URL    string
	Key    string
	Hybrid bool
}

var (
	customConfigMu     sync.Mutex
	customConfigLoaded bool
	customConfigCache  customAPIConfig

	officialWSInitOnce sync.Once

	// Swappable in unit tests to verify dual-source arbitration without network.
	officialGeoSourceFn = func(ip string, timeout time.Duration, lang string, maptrace bool) (*IPGeoData, error) {
		if !NextTraceAPIV4TokenConfigured() && wshandle.GetWsConn() == nil {
			officialWSInitOnce.Do(func() {
				defer func() { _ = recover() }()
				_ = wshandle.NewWithContext(context.Background())
			})
		}
		return NextTraceAPISource()(ip, timeout, lang, maptrace)
	}

	altGeoMu    sync.RWMutex
	altGeoCache = make(map[string]*IPGeoData)
)

// IsCustomAPIProvider reports whether provider selects the custom GeoIP provider.
func IsCustomAPIProvider(provider string) bool {
	switch strings.ToUpper(strings.TrimSpace(provider)) {
	case "CUSTOM", "CUSTOM-API":
		return true
	default:
		return false
	}
}

// CustomHybridEnabled reports whether dual-source calibration with NextTrace-API is enabled.
func CustomHybridEnabled() bool {
	cfg, err := loadCustomAPIConfig()
	if err != nil {
		// Default to true unless explicitly disabled in env.
		return parseBoolDefault(os.Getenv("NEXTTRACE_HYBRID"), true)
	}
	return cfg.Hybrid
}

// NeedsNextTraceAPIRuntime reports whether NextTrace's official API runtime should be prepared.
func NeedsNextTraceAPIRuntime(provider string) bool {
	if IsNextTraceAPIProvider(provider) {
		return true
	}
	return IsCustomAPIProvider(provider) && CustomHybridEnabled()
}

// LookupAltGeo returns the runner-up GeoIP candidate when custom and official sources disagreed.
func LookupAltGeo(ip string) (*IPGeoData, bool) {
	altGeoMu.RLock()
	defer altGeoMu.RUnlock()
	g, ok := altGeoCache[strings.TrimSpace(ip)]
	if !ok || g == nil {
		return nil, false
	}
	cp := *g
	return &cp, true
}

// StoreAltGeo records an alternative GeoIP candidate for RTT cross-checking.
func StoreAltGeo(ip string, g *IPGeoData) {
	ip = strings.TrimSpace(ip)
	if ip == "" || g == nil {
		return
	}
	cp := *g
	altGeoMu.Lock()
	defer altGeoMu.Unlock()
	if len(altGeoCache) >= maxAltGeoCacheEntries {
		altGeoCache = make(map[string]*IPGeoData)
	}
	altGeoCache[ip] = &cp
}

func clearAltGeoCache() {
	altGeoMu.Lock()
	defer altGeoMu.Unlock()
	altGeoCache = make(map[string]*IPGeoData)
}

// CustomAPI queries the user-configured GeoIP HTTP endpoint and, when hybrid mode is
// enabled (default), cross-checks with NextTrace's calibrated router database in parallel.
func CustomAPI(ip string, timeout time.Duration, lang string, maptrace bool) (*IPGeoData, error) {
	cfg, err := loadCustomAPIConfig()
	if err != nil {
		// If custom API is not configured yet and hybrid is enabled, fall back to official API.
		if parseBoolDefault(os.Getenv("NEXTTRACE_HYBRID"), true) && officialGeoSourceFn != nil {
			if off, offErr := officialGeoSourceFn(ip, timeout, lang, maptrace); offErr == nil && isUsableGeo(off) {
				return normalizeOfficialGeo(ip, off, lang), nil
			}
		}
		return nil, err
	}
	if !cfg.Hybrid || officialGeoSourceFn == nil {
		geo, _, qErr := queryCustomAPIWithRaw(cfg, ip, timeout, lang)
		return geo, qErr
	}
	return queryCustomHybrid(cfg, ip, timeout, lang, maptrace)
}

type customQueryResult struct {
	geo *IPGeoData
	raw *customAPIGeoRecord
	err error
}

type officialQueryResult struct {
	geo *IPGeoData
	err error
}

func queryCustomHybrid(cfg customAPIConfig, ip string, timeout time.Duration, lang string, maptrace bool) (*IPGeoData, error) {
	start := time.Now()
	if timeout <= 0 {
		timeout = 2 * time.Second
	}

	customCh := make(chan customQueryResult, 1)
	go func() {
		geo, raw, err := queryCustomAPIWithRaw(cfg, ip, timeout, lang)
		customCh <- customQueryResult{geo: geo, raw: raw, err: err}
	}()

	// Pre-fire official NextTrace query in parallel ONLY for known backbone IP prefixes
	// so we avoid flooding NextTrace's WebSocket with 15 simultaneous requests on high-RTT links.
	var officialCh chan officialQueryResult
	startOfficial := func(budget time.Duration) {
		if officialCh != nil {
			return
		}
		officialCh = make(chan officialQueryResult, 1)
		go func() {
			geo, err := officialGeoSourceFn(ip, budget, lang, maptrace)
			officialCh <- officialQueryResult{geo: geo, err: err}
		}()
	}

	if hasBackboneIPPrefix(ip) {
		startOfficial(timeout)
	}

	cRes := <-customCh

	// Decide whether this hop actually benefits from official NextTrace router calibration.
	needOfficial := cRes.err != nil || cRes.geo == nil ||
		hasBackboneIPPrefix(ip) ||
		isBackboneHop(ip, cRes.geo.Asnumber, "", cRes.geo.Isp) ||
		isChinaHQCentroid(cRes.geo) ||
		(cRes.raw != nil && cRes.raw.IsAnycast)

	if !needOfficial {
		return cRes.geo, nil
	}

	// Keep strictly inside trace.go's attemptCtx deadline (leave 150ms safety margin)
	// so a slow official response never cancels a valid custom API result.
	remaining := timeout - time.Since(start) - 150*time.Millisecond
	if remaining < 300*time.Millisecond {
		if cRes.err == nil && cRes.geo != nil {
			return cRes.geo, nil
		}
		remaining = 1500 * time.Millisecond
	}

	startOfficial(remaining)

	var oRes officialQueryResult
	timer := time.NewTimer(remaining)
	select {
	case oRes = <-officialCh:
		timer.Stop()
	case <-timer.C:
		oRes = officialQueryResult{err: errors.New("official calibration timeout")}
	}

	var officialNorm *IPGeoData
	if oRes.err == nil && isUsableGeo(oRes.geo) {
		officialNorm = normalizeOfficialGeo(ip, oRes.geo, lang)
	}

	if cRes.err != nil || cRes.geo == nil {
		if officialNorm != nil {
			return officialNorm, nil
		}
		return nil, cRes.err
	}
	if officialNorm == nil {
		return cRes.geo, nil
	}

	return mergeHybridGeoData(ip, cRes.geo, officialNorm, cRes.raw, lang), nil
}

func mergeHybridGeoData(ip string, customGeo, officialGeo *IPGeoData, rawCustom *customAPIGeoRecord, _ string) *IPGeoData {
	if customGeo == nil {
		return officialGeo
	}
	if officialGeo == nil {
		return customGeo
	}

	useOfficial := preferOfficialLocation(ip, customGeo, officialGeo, rawCustom)
	merged := *customGeo

	if useOfficial {
		merged.Country = officialGeo.Country
		merged.CountryEn = firstNonEmpty(officialGeo.CountryEn, customGeo.CountryEn)
		merged.Prov = officialGeo.Prov
		merged.ProvEn = firstNonEmpty(officialGeo.ProvEn, customGeo.ProvEn)
		merged.City = officialGeo.City
		merged.CityEn = firstNonEmpty(officialGeo.CityEn, customGeo.CityEn)
		merged.District = officialGeo.District
		if hasValidCoords(officialGeo) {
			merged.Lat = officialGeo.Lat
			merged.Lng = officialGeo.Lng
		}
		if officialGeo.Asnumber != "" && merged.Asnumber == "" {
			merged.Asnumber = officialGeo.Asnumber
		}
		if officialGeo.Whois != "" {
			merged.Whois = officialGeo.Whois
		}
		if merged.Owner == "" {
			merged.Owner = officialGeo.Owner
		}
		if hasDifferentLocation(customGeo, officialGeo) && hasValidCoords(customGeo) {
			StoreAltGeo(ip, customGeo)
		}
		return &merged
	}

	// Keep custom API as primary for non-backbone/destination IPs, filling missing fields from official.
	if merged.Asnumber == "" {
		merged.Asnumber = officialGeo.Asnumber
	}
	if merged.Country == "" {
		merged.Country = officialGeo.Country
		merged.CountryEn = officialGeo.CountryEn
	}
	if merged.Whois == "" {
		merged.Whois = officialGeo.Whois
	}
	if merged.Owner == "" {
		merged.Owner = officialGeo.Owner
	}
	if !hasValidCoords(&merged) && hasValidCoords(officialGeo) {
		merged.Lat = officialGeo.Lat
		merged.Lng = officialGeo.Lng
	}
	if hasDifferentLocation(customGeo, officialGeo) && hasValidCoords(officialGeo) {
		StoreAltGeo(ip, officialGeo)
	}
	return &merged
}

func preferOfficialLocation(ip string, customGeo, officialGeo *IPGeoData, rawCustom *customAPIGeoRecord) bool {
	if !isUsableGeo(officialGeo) {
		return false
	}
	// 1. Official NextTrace explicitly marks this hop as a calibrated router/backbone/IXP node.
	if len(officialGeo.Router) > 0 || officialGeo.Prov == "骨干网" {
		return true
	}
	if strings.Contains(officialGeo.District, "IXP") ||
		strings.Contains(officialGeo.District, "Peer") ||
		strings.Contains(officialGeo.District, "PoP") {
		return true
	}
	// 2. Known domestic or Tier-1 international backbone ASN / router IP prefix / Backbone ISP.
	if isBackboneHop(ip, customGeo.Asnumber, officialGeo.Asnumber, customGeo.Isp) {
		return true
	}
	// 3. Generic HQ centroid fallback (e.g. Beijing default coordinates 39.939, 116.397) when official disagrees.
	if isChinaHQCentroid(customGeo) && hasDifferentLocation(customGeo, officialGeo) {
		return true
	}
	// 4. Anycast hops where official gives Anycast or regional PoP.
	if rawCustom != nil && rawCustom.IsAnycast && (strings.EqualFold(officialGeo.Country, "Anycast") || officialGeo.City != "") {
		return true
	}
	return false
}

func hasBackboneIPPrefix(ip string) bool {
	trimmedIP := strings.TrimSpace(ip)
	for _, prefix := range []string{
		"221.183.", "111.24.", "223.120.",
		"202.97.", "59.43.",
		"219.158.", "218.105.", "203.160.",
	} {
		if strings.HasPrefix(trimmedIP, prefix) {
			return true
		}
	}
	return false
}

func isBackboneHop(ip, customASN, officialASN, isp string) bool {
	if hasBackboneIPPrefix(ip) {
		return true
	}
	if strings.Contains(strings.ToLower(isp), "backbone") {
		return true
	}
	for _, asn := range []string{customASN, officialASN} {
		switch asn {
		case "9808", "58807", "58453",
			"4134", "4809", "23764",
			"4837", "9929", "10099",
			"4538", "7497",
			"174", "1299", "2914", "3257", "3356", "3491",
			"6453", "6762", "6939", "701", "7018", "7922", "9002":
			return true
		}
	}
	return false
}

func isChinaHQCentroid(g *IPGeoData) bool {
	if g == nil || g.Country != "中国" || g.Prov != "北京" {
		return false
	}
	// Common default Beijing centroid coordinates returned by general IP DBs for ISP HQ blocks.
	if math.Abs(g.Lat-39.939) < 0.05 && math.Abs(g.Lng-116.397) < 0.05 {
		return true
	}
	if math.Abs(g.Lat-39.904) < 0.05 && math.Abs(g.Lng-116.407) < 0.05 {
		return true
	}
	return false
}

func isUsableGeo(g *IPGeoData) bool {
	if g == nil {
		return false
	}
	c := strings.TrimSpace(g.Country)
	if c == "" || c == "未知" || strings.EqualFold(c, "Unknown") || c == "网络故障" || strings.EqualFold(c, "Network Error") {
		return false
	}
	return true
}

func hasValidCoords(g *IPGeoData) bool {
	if g == nil {
		return false
	}
	return !(math.Abs(g.Lat) < 1e-6 && math.Abs(g.Lng) < 1e-6)
}

func hasDifferentLocation(a, b *IPGeoData) bool {
	if a == nil || b == nil {
		return false
	}
	return a.Country != b.Country || a.Prov != b.Prov || a.City != b.City
}

func normalizeOfficialGeo(ip string, raw *IPGeoData, _ string) *IPGeoData {
	cp := *raw
	if strings.TrimSpace(cp.IP) == "" {
		cp.IP = ip
	}
	cp.Asnumber = normalizeASN(cp.Asnumber)
	cp.Country = firstNonEmpty(cp.Country, cp.CountryEn)
	cp.CountryEn = firstNonEmpty(cp.CountryEn, cp.Country)
	cp.Prov = normalizeRegionName(cp.Prov)
	cp.City = normalizeCityName(cp.City)
	if cp.Prov != "" && cp.Prov == cp.Country {
		cp.Prov = ""
	}
	if cp.City != "" && (cp.City == cp.Prov || cp.City == cp.Country) {
		cp.City = ""
	}
	if cp.Country != "中国" && cp.City != "" {
		cp.Prov = ""
	}
	// Keep special router tags like IXP/Peer/PoP, drop noisy regular counties.
	if !strings.Contains(cp.District, "IXP") && !strings.Contains(cp.District, "Peer") && !strings.Contains(cp.District, "PoP") {
		cp.District = ""
	}
	cp.Owner = truncateOwner(cleanOwnerName(firstNonEmpty(cp.Owner, cp.Isp, cp.Domain)))
	if cp.Whois != "" {
		cp.Whois = clampWhoisTag(cp.Whois)
	} else {
		cp.Whois = formatWhoisTag(cp.IP, cp.Asnumber, cp.Domain)
	}
	cp.Source = SourceNamespaceCustomAPI
	return &cp
}

func clampWhoisTag(w string) string {
	w = strings.TrimSpace(w)
	if len(w) <= 14 {
		return w
	}
	return w[:14]
}

func queryCustomAPI(cfg customAPIConfig, ip string, timeout time.Duration, lang string) (*IPGeoData, error) {
	geo, _, err := queryCustomAPIWithRaw(cfg, ip, timeout, lang)
	return geo, err
}

func queryCustomAPIWithRaw(cfg customAPIConfig, ip string, timeout time.Duration, lang string) (*IPGeoData, *customAPIGeoRecord, error) {
	reqURL, err := buildCustomAPIRequestURL(cfg.URL, cfg.Key, ip)
	if err != nil {
		return nil, nil, fmt.Errorf("custom geo api: invalid API_URL: %s", redactCustomSecrets(err.Error(), cfg))
	}

	client := util.NewSharedGeoHTTPClient(timeout)
	req, cancel, err := newGeoRequest(http.MethodGet, reqURL, timeout)
	if err != nil {
		return nil, nil, fmt.Errorf("custom geo api: failed to create request: %s", redactCustomSecrets(err.Error(), cfg))
	}
	defer cancel()
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", util.UserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("custom geo api: request failed: %s", redactCustomSecrets(err.Error(), cfg))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, customAPIMaxBodyBytes))
	if err != nil {
		return nil, nil, fmt.Errorf("custom geo api: failed to read response: %s", redactCustomSecrets(err.Error(), cfg))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("custom geo api: unexpected HTTP status %d", resp.StatusCode)
	}

	return parseCustomAPIResponseWithRaw(ip, body, lang)
}

func buildCustomAPIRequestURL(baseURL, apiKey, ip string) (string, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return "", errors.New("API_URL is empty")
	}
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("unsupported scheme %q", parsed.Scheme)
	}
	if parsed.Host == "" {
		return "", errors.New("missing host")
	}
	q := parsed.Query()
	if strings.TrimSpace(apiKey) != "" {
		q.Set("key", strings.TrimSpace(apiKey))
	}
	q.Set("ip", strings.TrimSpace(ip))
	parsed.RawQuery = q.Encode()
	return parsed.String(), nil
}

func loadCustomAPIConfig() (customAPIConfig, error) {
	customConfigMu.Lock()
	defer customConfigMu.Unlock()

	if !customConfigLoaded {
		cfg, err := readCustomAPIConfig()
		if err != nil {
			return customAPIConfig{}, err
		}
		customConfigCache = cfg
		customConfigLoaded = true
	}

	if customConfigCache.URL == "" {
		return customAPIConfig{}, errors.New("custom geo api: API_URL not configured (set in /etc/nexttrace.conf or NEXTTRACE_API_URL)")
	}
	return customConfigCache, nil
}

func resetCustomAPIConfigCache() {
	customConfigMu.Lock()
	defer customConfigMu.Unlock()
	customConfigLoaded = false
	customConfigCache = customAPIConfig{}
}

func readCustomAPIConfig() (customAPIConfig, error) {
	cfg := customAPIConfig{Hybrid: true}

	if path := resolveCustomConfigPath(); path != "" {
		fileCfg, err := parseCustomConfigFile(path)
		if err != nil {
			return customAPIConfig{}, err
		}
		cfg = fileCfg
	}

	if envURL := strings.TrimSpace(os.Getenv("NEXTTRACE_API_URL")); envURL != "" {
		cfg.URL = envURL
	}
	if envKey := strings.TrimSpace(os.Getenv("NEXTTRACE_API_KEY")); envKey != "" {
		cfg.Key = envKey
	}
	if envHybrid := strings.TrimSpace(os.Getenv("NEXTTRACE_HYBRID")); envHybrid != "" {
		cfg.Hybrid = parseBoolDefault(envHybrid, cfg.Hybrid)
	}

	if cfg.URL == "" {
		return customAPIConfig{}, errors.New("custom geo api: API_URL not configured (set in /etc/nexttrace.conf or NEXTTRACE_API_URL)")
	}
	return cfg, nil
}

func resolveCustomConfigPath() string {
	if p := strings.TrimSpace(os.Getenv("NEXTTRACE_CONFIG")); p != "" {
		return p
	}
	if _, err := os.Stat(defaultCustomConfigPath); err == nil {
		return defaultCustomConfigPath
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidate := filepath.Join(home, ".config", "nexttrace.conf")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return ""
}

func parseCustomConfigFile(path string) (customAPIConfig, error) {
	f, err := os.Open(path)
	if err != nil {
		return customAPIConfig{}, fmt.Errorf("custom geo api: failed to open config %s: %w", path, err)
	}
	defer f.Close()

	cfg := customAPIConfig{Hybrid: true}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := trimConfigQuotes(strings.TrimSpace(v))
		switch key {
		case "API_URL":
			cfg.URL = val
		case "API_KEY":
			cfg.Key = val
		case "HYBRID":
			cfg.Hybrid = parseBoolDefault(val, true)
		}
	}
	if err := scanner.Err(); err != nil {
		return customAPIConfig{}, fmt.Errorf("custom geo api: failed to read config %s: %w", path, err)
	}
	return cfg, nil
}

func parseBoolDefault(raw string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "0", "false", "no", "off":
		return false
	case "1", "true", "yes", "on":
		return true
	default:
		return def
	}
}

func trimConfigQuotes(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func redactCustomSecrets(msg string, cfg customAPIConfig) string {
	if cfg.Key != "" {
		msg = strings.ReplaceAll(msg, cfg.Key, "[REDACTED]")
		msg = strings.ReplaceAll(msg, url.QueryEscape(cfg.Key), "[REDACTED]")
	}
	if cfg.URL != "" {
		msg = strings.ReplaceAll(msg, cfg.URL, "[REDACTED_URL]")
		if parsed, err := url.Parse(cfg.URL); err == nil && parsed.Host != "" {
			msg = strings.ReplaceAll(msg, parsed.Host, "[REDACTED_HOST]")
		}
	}
	return msg
}

type customAPIResponse struct {
	IP  string              `json:"ip"`
	Geo *customAPIGeoRecord `json:"geo"`
}

type customAPIGeoRecord struct {
	Country    string          `json:"country"`
	CountryEn  string          `json:"country_en"`
	Region     string          `json:"region"`
	RegionEn   string          `json:"region_en"`
	City       string          `json:"city"`
	CityEn     string          `json:"city_en"`
	District   string          `json:"district"`
	DistrictEn string          `json:"district_en"`
	Longitude  json.RawMessage `json:"longitude"`
	Latitude   json.RawMessage `json:"latitude"`
	Carrier    string          `json:"carrier"`
	Org        string          `json:"org"`
	OrgEn      string          `json:"org_en"`
	ISP        string          `json:"isp"`
	ASN        string          `json:"asn"`
	Domain     string          `json:"domain"`
	IsAnycast  bool            `json:"is_anycast"`
}

func parseCustomAPIResponse(ip string, body []byte, lang string) (*IPGeoData, error) {
	geo, _, err := parseCustomAPIResponseWithRaw(ip, body, lang)
	return geo, err
}

func parseCustomAPIResponseWithRaw(ip string, body []byte, lang string) (*IPGeoData, *customAPIGeoRecord, error) {
	var parsed customAPIResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, nil, fmt.Errorf("custom geo api: invalid json response: %w", err)
	}
	if parsed.Geo == nil {
		return nil, nil, errors.New("custom geo api: missing geo object in response")
	}

	g := parsed.Geo
	respIP := strings.TrimSpace(parsed.IP)
	if respIP == "" {
		respIP = ip
	}

	country := firstNonEmpty(g.Country, g.CountryEn)
	countryEn := firstNonEmpty(g.CountryEn, g.Country)
	if g.IsAnycast && country == "" {
		country = "Anycast"
		countryEn = "Anycast"
	}

	prov := normalizeRegionName(firstNonEmpty(g.Region, g.RegionEn))
	provEn := firstNonEmpty(g.RegionEn, g.Region)

	city := normalizeCityName(firstNonEmpty(g.City, g.CityEn))
	cityEn := firstNonEmpty(g.CityEn, g.City)

	// Avoid redundant labels like "中国 北京 北京" or "新加坡 新加坡".
	if prov != "" && prov == country {
		prov = ""
	}
	if city != "" && (city == prov || city == country) {
		city = ""
	}
	// For non-China locations, omit region/state when city is present so narrow
	// mobile/tablet SSH terminals stay within ~80 columns.
	if country != "中国" && city != "" {
		prov = ""
	}

	asn := normalizeASN(g.ASN)
	owner := selectCustomOwner(g, lang)
	isp := firstNonEmpty(g.ISP, g.Carrier, g.Org)
	domain := strings.TrimSpace(g.Domain)

	return &IPGeoData{
		IP:        respIP,
		Asnumber:  asn,
		Country:   country,
		CountryEn: countryEn,
		Prov:      prov,
		ProvEn:    provEn,
		City:      city,
		CityEn:    cityEn,
		// Omit fine-grained district (e.g. county/township) to keep output concise like official NextTrace.
		District: "",
		Owner:    owner,
		Isp:      isp,
		Domain:   domain,
		// Prefer recognizable backbone tags (CMIN2/CN2/9929/CTG/CUG/163/169/CMNET) so
		// NextTrace's route highlighting and visual tags match the official experience.
		Whois:  formatWhoisTag(respIP, asn, domain),
		Lat:    parseFlexibleFloat(g.Latitude),
		Lng:    parseFlexibleFloat(g.Longitude),
		Source: SourceNamespaceCustomAPI,
	}, g, nil
}

func formatWhoisTag(ip, asn, domain string) string {
	if strings.HasPrefix(strings.TrimSpace(ip), "59.43.") {
		return "CN2-BACKBONE"
	}
	switch asn {
	case "58807":
		return "CMIN2-NET"
	case "4809":
		return "CN2-BACKBONE"
	case "23764":
		return "CTG-CN"
	case "9929":
		return "CUII-9929"
	case "10099":
		return "CUG-BACKBONE"
	case "58453":
		return "CMI-INTL"
	case "4134":
		return "CHINANET-163"
	case "4837":
		return "CHINA169"
	case "9808":
		return "CMNET"
	case "4538":
		return "CERNET"
	}
	return formatWhoisDomain(domain)
}

func formatWhoisDomain(domain string) string {
	d := strings.TrimSpace(strings.ToLower(domain))
	if d == "" {
		return ""
	}
	if len(d) <= 14 {
		return d
	}
	// Strip TLD label when full domain would overflow NextTrace's %-16s "[...]" column.
	if dot := strings.IndexByte(d, '.'); dot > 0 {
		d = d[:dot]
	}
	if len(d) > 14 {
		d = d[:14]
	}
	return d
}

func normalizeRegionName(name string) string {
	s := strings.TrimSpace(name)
	switch s {
	case "东京都":
		return "东京"
	case "大阪府":
		return "大阪"
	case "京都府":
		return "京都"
	}
	for _, suffix := range []string{
		"维吾尔自治区", "壮族自治区", "回族自治区", "自治区", "特别行政区", "省", "市",
	} {
		if strings.HasSuffix(s, suffix) && len([]rune(s)) > len([]rune(suffix))+1 {
			return strings.TrimSuffix(s, suffix)
		}
	}
	return s
}

func normalizeCityName(name string) string {
	s := strings.TrimSpace(name)
	switch s {
	case "东京都":
		return "东京"
	case "大阪府":
		return "大阪"
	case "京都府":
		return "京都"
	}
	for _, suffix := range []string{"特别行政区", "自治州", "地区", "市"} {
		if strings.HasSuffix(s, suffix) && len([]rune(s)) > len([]rune(suffix))+1 {
			return strings.TrimSuffix(s, suffix)
		}
	}
	return s
}

func selectCustomOwner(g *customAPIGeoRecord, lang string) string {
	if strings.EqualFold(lang, "en") {
		return truncateOwner(cleanOwnerName(firstNonEmpty(g.ISP, g.OrgEn, g.Org, g.Carrier, g.Domain)))
	}
	if carrier := strings.TrimSpace(g.Carrier); carrier != "" {
		return carrier
	}
	org := cleanOwnerName(g.Org)
	isp := cleanOwnerName(g.ISP)
	if org != "" {
		if isGenericRIRName(org) && isp != "" {
			return truncateOwner(isp)
		}
		// If org is a verbose legal name while isp is noticeably shorter in display width, prefer isp.
		if displayWidth(org) > 14 && isp != "" && displayWidth(isp) < displayWidth(org) {
			return truncateOwner(isp)
		}
		return truncateOwner(org)
	}
	return truncateOwner(firstNonEmpty(isp, g.Domain))
}

func cleanOwnerName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Strip common trailing corporate suffixes to keep terminal lines compact.
	suffixes := []string{
		", Inc.", ", Inc", " Inc.", " Inc",
		", LLC", " LLC",
		", Ltd.", ", Ltd", " Ltd.", " Ltd",
		", Co., Ltd.", " Co., Ltd.", " Co., Ltd",
		" B.V.", " B.V",
		" Corp.", " Corporation",
		" Limited", " GmbH", " S.A.",
	}
	for {
		changed := false
		for _, suf := range suffixes {
			if len(s) > len(suf) && strings.EqualFold(s[len(s)-len(suf):], suf) {
				s = strings.TrimSpace(strings.TrimRight(s[:len(s)-len(suf)], ","))
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	return s
}

func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if r > 0x7f {
			w += 2
		} else {
			w++
		}
	}
	return w
}

func truncateOwner(s string) string {
	s = strings.TrimSpace(s)
	if displayWidth(s) <= 18 {
		return s
	}
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := 1
		if r > 0x7f {
			rw = 2
		}
		if w+rw > 17 {
			b.WriteRune('…')
			break
		}
		b.WriteRune(r)
		w += rw
	}
	return b.String()
}

func isGenericRIRName(org string) bool {
	upper := strings.ToUpper(strings.TrimSpace(org))
	for _, prefix := range []string{"APNIC ", "RIPE ", "ARIN ", "LACNIC ", "AFRINIC "} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

func normalizeASN(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	upper := strings.ToUpper(s)
	if strings.HasPrefix(upper, "AS") {
		s = strings.TrimSpace(s[2:])
	}
	// Keep leading numeric ASN token if followed by extra text.
	if idx := strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }); idx != -1 {
		s = s[:idx]
	}
	return s
}

func parseFlexibleFloat(raw json.RawMessage) float64 {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0
	}
	s = strings.Trim(s, `"`)
	if s == "" {
		return 0
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
