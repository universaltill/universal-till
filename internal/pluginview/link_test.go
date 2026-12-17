package pluginview

import (
	"strings"
	"testing"
)

// The `link` component: an https link on one of the plugin's own manifest
// link_hosts, drawn by core as a new-tab anchor plus the full URL as text.

func linkCtx() Context {
	c := testCtx
	c.LinkHosts = []string{"example.com", "*.example.com"}
	return c
}

func TestDecodeLink_Valid(t *testing.T) {
	raw := doc(`{"type":"link","href":"https://shop.example.com/oauth?client=a&state=b","label":{"literal":"Open it"}}`)
	d, err := DecodeViewAnswer([]byte(raw), linkCtx())
	if err != nil {
		t.Fatalf("valid link refused: %v", err)
	}
	if len(d.Components) != 1 || d.Components[0].Link == nil {
		t.Fatalf("no link: %+v", d.Components)
	}
}

func TestDecodeLink_Refusals(t *testing.T) {
	long := "https://example.com/" + strings.Repeat("a", MaxLinkBytes)
	cases := []struct{ name, href, want string }{
		{"plain http", "http://example.com/x", "https"},
		{"javascript", "javascript:alert(1)", "https"},
		{"data uri", "data:text/html,x", "https"},
		{"relative", "/settings", "https"},
		{"scheme-relative", "//example.com/x", "https"},
		{"user info", "https://u:p@example.com/x", "user"},
		{"host not allowed", "https://evil.example.org/x", "not one of"},
		{"look-alike suffix", "https://evilexample.com/x", "not one of"},
		{"look-alike prefix", "https://example.com.evil.net/x", "not one of"},
		{"IP literal", "https://127.0.0.1/x", "not one of"},
		{"other port", "https://example.com:8443/x", "port"},
		{"too long", long, "bytes"},
		{"empty", "", "href"},
		{"space", "https://example.com/a b", "href"},
		{"control char", "https://example.com/a\\u0001b", "href"},
		{"no host", "https:///x", "href"},
	}
	for _, tc := range cases {
		_, err := DecodeViewAnswer([]byte(doc(`{"type":"link","href":"`+tc.href+`","label":{"literal":"x"}}`)), linkCtx())
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
	// the whole document is refused, not degraded, like every other invalid component
}

func TestDecodeLink_NoDeclaredHostsMeansNoLink(t *testing.T) {
	_, err := DecodeViewAnswer([]byte(doc(`{"type":"link","href":"https://example.com/x","label":{"literal":"x"}}`)), testCtx)
	if err == nil || !strings.Contains(err.Error(), "link_hosts") {
		t.Fatalf("a plugin without link_hosts must get no link: %v", err)
	}
}

func TestDecodeLink_UnknownFieldAndForeignLabelKey(t *testing.T) {
	for _, raw := range []string{
		`{"type":"link","href":"https://example.com/x","label":{"literal":"x"},"target":"_self"}`,
		`{"type":"link","href":"https://example.com/x","label":{"key":"nav.home"}}`,
		`{"type":"link","label":{"literal":"x"}}`,
	} {
		if _, err := DecodeViewAnswer([]byte(doc(raw)), linkCtx()); err == nil {
			t.Errorf("%s must be refused", raw)
		}
	}
}

func TestDecodeLink_NotInASeam(t *testing.T) {
	c := linkCtx()
	c.Seam = SeamSellIdentify
	if _, err := DecodeViewAnswer([]byte(doc(`{"type":"link","href":"https://example.com/x","label":{"literal":"x"}}`)), c); err == nil {
		t.Fatal("a link is not allowed in a core seam")
	}
}

func TestPrepare_Link_NewTabAnchorAndFullURL(t *testing.T) {
	loadI18n(t)
	href := "https://shop.example.com/oauth/v2/authorize?client_id=ca_x&state=" + strings.Repeat("S", 300) + "&a=<b>"
	d, err := DecodeViewAnswer([]byte(doc(`{"type":"link","href":"`+strings.ReplaceAll(href, "<b>", "%3Cb%3E")+`","label":{"literal":"Open <it>"}}`)), linkCtx())
	if err != nil {
		t.Fatal(err)
	}
	c := d.Prepare("en").Components[0]
	if c.Type != "link" || c.Href != strings.ReplaceAll(href, "<b>", "%3Cb%3E") || c.Label != "Open <it>" {
		t.Fatalf("prepared link = %+v", c)
	}
}
