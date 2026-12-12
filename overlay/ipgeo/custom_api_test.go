package ipgeo

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseCustomAPIResponse_DomesticChinese(t *testing.T) {
	body := []byte(`{
		"ip": "203.0.113.10",
		"geo": {
			"country": "中国",
			"country_en": "China",
			"region": "广东省",
			"region_en": "Guangdong Province",
			"city": "阳江市",
			"city_en": "Yangjiang City",
			"district": "阳西县",
			"district_en": "Yangxi County",
			"longitude": "111.618",
			"latitude": "21.752",
			"carrier": "移动",
			"org": "中国移动通信集团公司",
			"org_en": "China Mobile Communications Corporation",
			"isp": "China Mobile Backbone",
			"asn": "AS9808",
			"domain": "10086.cn",
			"is_anycast": false
		}
	}`)

	got, err := parseCustomAPIResponse("203.0.113.10", body, "cn")
	if err != nil {
		t.Fatalf("parseCustomAPIResponse returned error: %v", err)
	}
	if got.Asnumber != "9808" {
		t.Fatalf("Asnumber = %q, want %q", got.Asnumber, "9808")
	}
	if got.Country != "中国" || got.Prov != "广东" || got.City != "阳江" || got.District != "" {
		t.Fatalf("unexpected location: %+v", got)
	}
	if got.Owner != "移动" {
		t.Fatalf("Owner = %q, want %q", got.Owner, "移动")
	}
	if got.Whois != "CMNET" || got.Domain != "10086.cn" {
		t.Fatalf("unexpected domain/whois: domain=%q whois=%q", got.Domain, got.Whois)
	}
	if got.Lat < 21.7 || got.Lat > 21.8 || got.Lng < 111.6 || got.Lng > 111.7 {
		t.Fatalf("unexpected coordinates: lat=%v lng=%v", got.Lat, got.Lng)
	}
	if got.Source != SourceNamespaceCustomAPI {
		t.Fatalf("Source = %q, want %q", got.Source, SourceNamespaceCustomAPI)
	}
}

func TestParseCustomAPIResponse_AnycastRIRFallbackAndEnglish(t *testing.T) {
	body := []byte(`{
		"ip": "1.1.1.1",
		"geo": {
			"country": "美国",
			"country_en": "United States",
			"region": "",
			"region_en": "",
			"city": "",
			"city_en": "",
			"district": "",
			"district_en": "",
			"longitude": -97.82,
			"latitude": 37.75,
			"carrier": "",
			"org": "APNIC Research and Development",
			"org_en": "APNIC Research and Development",
			"isp": "Cloudflare, Inc.",
			"asn": "AS13335",
			"domain": "cloudflare.com",
			"is_anycast": true
		}
	}`)

	got, err := parseCustomAPIResponse("1.1.1.1", body, "cn")
	if err != nil {
		t.Fatalf("parseCustomAPIResponse returned error: %v", err)
	}
	if got.Asnumber != "13335" {
		t.Fatalf("Asnumber = %q, want %q", got.Asnumber, "13335")
	}
	if got.Owner != "Cloudflare" {
		t.Fatalf("Owner = %q, want %q", got.Owner, "Cloudflare")
	}
	if got.Lat != 37.75 || got.Lng != -97.82 {
		t.Fatalf("unexpected coordinates: lat=%v lng=%v", got.Lat, got.Lng)
	}
}

func TestParseCustomAPIResponse_OverseasCompactLayout(t *testing.T) {
	body := []byte(`{
		"ip": "198.51.100.20",
		"geo": {
			"country": "法国",
			"country_en": "France",
			"region": "法兰西岛",
			"region_en": "Ile-de-France",
			"city": "巴黎",
			"city_en": "Paris",
			"org": "WorkTitans B.V.",
			"isp": "Very Long Provider Name Trading As Example Communications",
			"asn": "AS209847",
			"domain": "very-long-example-domain.com"
		}
	}`)

	got, err := parseCustomAPIResponse("198.51.100.20", body, "cn")
	if err != nil {
		t.Fatalf("parseCustomAPIResponse returned error: %v", err)
	}
	if got.Country != "法国" || got.Prov != "" || got.City != "巴黎" {
		t.Fatalf("expected overseas compact location without region, got: %+v", got)
	}
	if got.Owner != "WorkTitans" {
		t.Fatalf("Owner = %q, want %q", got.Owner, "WorkTitans")
	}
	if len(got.Whois) > 14 {
		t.Fatalf("Whois %q exceeds 14-char column budget", got.Whois)
	}
}

func TestFormatWhoisTag_BackboneRoutes(t *testing.T) {
	cases := []struct {
		ip, asn, domain, want string
	}{
		{"223.120.1.1", "58807", "cmi.chinamobile.com", "CMIN2-NET"},
		{"59.43.1.1", "4809", "chinatelecom.cn", "CN2-BACKBONE"},
		{"59.43.2.2", "", "chinatelecom.cn", "CN2-BACKBONE"},
		{"218.105.1.1", "9929", "chinaunicom.cn", "CUII-9929"},
		{"203.160.1.1", "10099", "chinaunicomglobal.com", "CUG-BACKBONE"},
		{"202.97.1.1", "4134", "chinatelecom.cn", "CHINANET-163"},
		{"1.1.1.1", "13335", "cloudflare.com", "cloudflare.com"},
	}
	for _, tc := range cases {
		if got := formatWhoisTag(tc.ip, tc.asn, tc.domain); got != tc.want {
			t.Fatalf("formatWhoisTag(%q, %q, %q) = %q, want %q", tc.ip, tc.asn, tc.domain, got, tc.want)
		}
	}
}

func TestParseCustomConfigFileAndEnvOverride(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "nexttrace.conf")
	content := `# comment line
API_URL="https://geo.example.test/api"
API_KEY='secret_placeholder_123'
GITHUB_TOKEN=should_be_ignored
`
	if err := os.WriteFile(confPath, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	t.Setenv("NEXTTRACE_CONFIG", confPath)
	t.Setenv("NEXTTRACE_API_URL", "")
	t.Setenv("NEXTTRACE_API_KEY", "")
	resetCustomAPIConfigCache()
	t.Cleanup(resetCustomAPIConfigCache)

	cfg, err := loadCustomAPIConfig()
	if err != nil {
		t.Fatalf("loadCustomAPIConfig failed: %v", err)
	}
	if cfg.URL != "https://geo.example.test/api" || cfg.Key != "secret_placeholder_123" {
		t.Fatalf("unexpected config: %+v", cfg)
	}

	t.Setenv("NEXTTRACE_API_KEY", "override_key_456")
	resetCustomAPIConfigCache()
	cfg, err = loadCustomAPIConfig()
	if err != nil {
		t.Fatalf("loadCustomAPIConfig override failed: %v", err)
	}
	if cfg.Key != "override_key_456" {
		t.Fatalf("Key = %q, want %q", cfg.Key, "override_key_456")
	}
}

func TestQueryCustomAPI_EndToEndAndRedaction(t *testing.T) {
	var seenKey, seenIP string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenKey = r.URL.Query().Get("key")
		seenIP = r.URL.Query().Get("ip")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ip":"2001:db8::1","geo":{"country":"中国","country_en":"China","region":"浙江省","region_en":"Zhejiang","city":"杭州市","city_en":"Hangzhou","org":"阿里云","asn":"AS45102","domain":"example.net"}}`))
	}))
	defer srv.Close()

	cfg := customAPIConfig{
		URL: srv.URL + "/api",
		Key: "super-secret-token",
	}
	got, err := queryCustomAPI(cfg, "2001:db8::1", 2*time.Second, "cn")
	if err != nil {
		t.Fatalf("queryCustomAPI failed: %v", err)
	}
	if seenKey != "super-secret-token" || seenIP != "2001:db8::1" {
		t.Fatalf("unexpected query params: key=%q ip=%q", seenKey, seenIP)
	}
	if got.Asnumber != "45102" || got.Owner != "阿里云" {
		t.Fatalf("unexpected result: %+v", got)
	}

	// Verify secret redaction on transport error.
	badCfg := customAPIConfig{
		URL: "http://127.0.0.1:1/private-path",
		Key: "do-not-leak-me",
	}
	_, err = queryCustomAPI(badCfg, "1.1.1.1", 200*time.Millisecond, "cn")
	if err == nil {
		t.Fatal("expected error for unreachable server")
	}
	if strings.Contains(err.Error(), "do-not-leak-me") || strings.Contains(err.Error(), "private-path") {
		t.Fatalf("error leaked secret information: %v", err)
	}
}

func TestCustomAPISourceRegistration(t *testing.T) {
	desc := GetSourceDescriptor(CustomAPIProvider)
	if desc.Namespace != SourceNamespaceCustomAPI {
		t.Fatalf("Namespace = %q, want %q", desc.Namespace, SourceNamespaceCustomAPI)
	}
	if desc.Source == nil {
		t.Fatal("expected non-nil Source for CustomAPIProvider")
	}
}

func TestHybridArbitration_BackboneAndDestination(t *testing.T) {
	clearAltGeoCache()
	t.Cleanup(clearAltGeoCache)

	// Case 1: China Mobile backbone IP where custom API returns Beijing HQ centroid
	// while official NextTrace API returns calibrated Guangdong Guangzhou.
	customBackbone := &IPGeoData{
		IP:       "221.183.0.1",
		Asnumber: "9808",
		Country:  "中国",
		Prov:     "北京",
		City:     "",
		Owner:    "移动",
		Isp:      "China Mobile Backbone",
		Whois:    "CMNET",
		Lat:      39.939,
		Lng:      116.397,
	}
	officialBackbone := normalizeOfficialGeo("221.183.0.1", &IPGeoData{
		Asnumber: "9808",
		Country:  "中国",
		Prov:     "广东省",
		City:     "广州市",
		Whois:    "CMNET",
		Owner:    "移动",
		Lat:      23.129,
		Lng:      113.264,
	}, "cn")

	merged := mergeHybridGeoData("221.183.0.1", customBackbone, officialBackbone, &customAPIGeoRecord{}, "cn")
	if merged.Prov != "广东" || merged.City != "广州" {
		t.Fatalf("expected official calibrated Guangzhou for backbone hop, got: %+v", merged)
	}
	if merged.Owner != "移动" || merged.Asnumber != "9808" {
		t.Fatalf("expected preserved carrier/ASN, got: %+v", merged)
	}

	// Case 2: Non-backbone destination VPS IP should keep custom API as primary and store official as alt.
	customVPS := &IPGeoData{
		IP:       "198.51.100.55",
		Asnumber: "209847",
		Country:  "法国",
		City:     "巴黎",
		Owner:    "WorkTitans",
		Whois:    "the.hosting",
		Lat:      48.856,
		Lng:      2.352,
	}
	officialVPS := normalizeOfficialGeo("198.51.100.55", &IPGeoData{
		Asnumber: "209847",
		Country:  "荷兰",
		City:     "阿姆斯特丹",
		Lat:      52.367,
		Lng:      4.904,
	}, "cn")

	mergedVPS := mergeHybridGeoData("198.51.100.55", customVPS, officialVPS, &customAPIGeoRecord{}, "cn")
	if mergedVPS.Country != "法国" || mergedVPS.City != "巴黎" {
		t.Fatalf("expected custom API to stay primary for non-backbone IP, got: %+v", mergedVPS)
	}
	alt, ok := LookupAltGeo("198.51.100.55")
	if !ok || alt.Country != "荷兰" {
		t.Fatalf("expected official candidate cached as alt geo, got ok=%v alt=%+v", ok, alt)
	}
}

func TestCustomHybridConfigToggle(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "nexttrace.conf")
	if err := os.WriteFile(confPath, []byte("API_URL=https://geo.example.test/api\nHYBRID=0\n"), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	t.Setenv("NEXTTRACE_CONFIG", confPath)
	t.Setenv("NEXTTRACE_HYBRID", "")
	resetCustomAPIConfigCache()
	t.Cleanup(resetCustomAPIConfigCache)

	if CustomHybridEnabled() {
		t.Fatal("expected CustomHybridEnabled() == false when HYBRID=0")
	}
	if NeedsNextTraceAPIRuntime(CustomAPIProvider) {
		t.Fatal("expected NeedsNextTraceAPIRuntime(custom) == false when HYBRID=0")
	}
}
