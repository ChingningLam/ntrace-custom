package printer

import (
	"bytes"
	"net"
	"strings"
	"testing"

	"github.com/fatih/color"

	"github.com/nxtrace/NTrace-core/internal/hoprender"
	"github.com/nxtrace/NTrace-core/ipgeo"
	"github.com/nxtrace/NTrace-core/trace"
)

func TestIsNarrowTerminalThreshold(t *testing.T) {
	orig := detectTerminalWidthFn
	t.Cleanup(func() { detectTerminalWidthFn = orig })

	detectTerminalWidthFn = func() int { return 0 }
	if isNarrowTerminal() {
		t.Fatal("non-tty (width 0) should not use narrow layout")
	}

	detectTerminalWidthFn = func() int { return 52 }
	if !isNarrowTerminal() {
		t.Fatal("52-column phone terminal should use narrow layout")
	}

	detectTerminalWidthFn = func() int { return 100 }
	if isNarrowTerminal() {
		t.Fatal("100-column desktop terminal should keep full layout")
	}
}

func TestRenderCompactRealtimeHopLine_NarrowPhone(t *testing.T) {
	origWidth := detectTerminalWidthFn
	origOutput := color.Output
	origNoColor := color.NoColor
	t.Cleanup(func() {
		detectTerminalWidthFn = origWidth
		color.Output = origOutput
		color.NoColor = origNoColor
	})

	var buf bytes.Buffer
	color.Output = &buf
	color.NoColor = true
	detectTerminalWidthFn = func() int { return 48 }

	res := &trace.Result{
		Hops: [][]trace.Hop{
			{
				{
					Success:  true,
					Address:  &net.IPAddr{IP: net.ParseIP("203.0.113.10")},
					Hostname: "edge-router.example.net",
					Geo: &ipgeo.IPGeoData{
						Asnumber: "9808",
						Whois:    "10086.cn",
						Country:  "中国",
						Prov:     "广东",
						City:     "阳江",
						Owner:    "移动",
					},
				},
			},
		},
	}

	group := hoprender.Group{
		IP:      "203.0.113.10",
		Index:   0,
		Timings: []string{"12.30 ms", "12.50 ms"},
	}

	renderCompactRealtimeHopLine(res, 0, group, false)
	out := buf.String()

	if !strings.Contains(out, "203.0.113.10") || !strings.Contains(out, "AS9808") {
		t.Fatalf("missing IP/ASN in compact output: %q", out)
	}
	if !strings.Contains(out, "中国 广东 阳江 移动") {
		t.Fatalf("missing compact location line in output: %q", out)
	}
	if !strings.Contains(out, "edge-router.example.net") {
		t.Fatalf("missing hostname line in output: %q", out)
	}
	if strings.Contains(out, strings.Repeat(" ", 20)) {
		t.Fatalf("compact output should not emit wide blank padding: %q", out)
	}
}

func TestRenderWideRealtimeHopLine_NoEmptyFieldDoubleSpaces(t *testing.T) {
	origOutput := color.Output
	origNoColor := color.NoColor
	t.Cleanup(func() {
		color.Output = origOutput
		color.NoColor = origNoColor
	})

	var buf bytes.Buffer
	color.Output = &buf
	color.NoColor = true

	res := &trace.Result{
		Hops: [][]trace.Hop{
			{
				{
					Success: true,
					Address: &net.IPAddr{IP: net.ParseIP("1.1.1.1")},
					Geo: &ipgeo.IPGeoData{
						Asnumber: "13335",
						Whois:    "cloudflare.com",
						Country:  "美国",
						Owner:    "Cloudflare",
					},
				},
			},
		},
	}

	group := hoprender.Group{
		IP:      "1.1.1.1",
		Index:   0,
		Timings: []string{"1.20 ms"},
	}

	renderWideRealtimeHopLine(res, 0, group, false)
	out := buf.String()
	if !strings.Contains(out, "美国 Cloudflare") {
		t.Fatalf("expected single-space location/owner in wide output, got: %q", out)
	}
	if strings.Contains(out, "美国  ") {
		t.Fatalf("wide output should not contain redundant spaces for empty prov/city/district: %q", out)
	}
}
