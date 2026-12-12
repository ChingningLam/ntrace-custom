package ipgeo

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nxtrace/NTrace-core/util"
)

const (
	// CustomAPIProvider is the user-facing provider name for the custom GeoIP endpoint.
	CustomAPIProvider = "custom"
	// SourceNamespaceCustomAPI identifies the custom GeoIP provider in cache keys.
	SourceNamespaceCustomAPI = "custom"

	defaultCustomConfigPath = "/etc/nexttrace.conf"
	customAPIMaxBodyBytes   = 1 << 20
)

type customAPIConfig struct {
	URL string
	Key string
}

var (
	customConfigMu     sync.Mutex
	customConfigLoaded bool
	customConfigCache  customAPIConfig
)

// CustomAPI queries the user-configured GeoIP HTTP endpoint and maps the response
// to NextTrace's IPGeoData structure.
func CustomAPI(ip string, timeout time.Duration, lang string, _ bool) (*IPGeoData, error) {
	cfg, err := loadCustomAPIConfig()
	if err != nil {
		return nil, err
	}
	return queryCustomAPI(cfg, ip, timeout, lang)
}

func queryCustomAPI(cfg customAPIConfig, ip string, timeout time.Duration, lang string) (*IPGeoData, error) {
	reqURL, err := buildCustomAPIRequestURL(cfg.URL, cfg.Key, ip)
	if err != nil {
		return nil, fmt.Errorf("custom geo api: invalid API_URL: %s", redactCustomSecrets(err.Error(), cfg))
	}

	client := util.NewSharedGeoHTTPClient(timeout)
	req, cancel, err := newGeoRequest(http.MethodGet, reqURL, timeout)
	if err != nil {
		return nil, fmt.Errorf("custom geo api: failed to create request: %s", redactCustomSecrets(err.Error(), cfg))
	}
	defer cancel()
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", util.UserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("custom geo api: request failed: %s", redactCustomSecrets(err.Error(), cfg))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, customAPIMaxBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("custom geo api: failed to read response: %s", redactCustomSecrets(err.Error(), cfg))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("custom geo api: unexpected HTTP status %d", resp.StatusCode)
	}

	return parseCustomAPIResponse(ip, body, lang)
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
	var cfg customAPIConfig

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

	var cfg customAPIConfig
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
		}
	}
	if err := scanner.Err(); err != nil {
		return customAPIConfig{}, fmt.Errorf("custom geo api: failed to read config %s: %w", path, err)
	}
	return cfg, nil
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
	var parsed customAPIResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("custom geo api: invalid json response: %w", err)
	}
	if parsed.Geo == nil {
		return nil, errors.New("custom geo api: missing geo object in response")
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
	}, nil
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
