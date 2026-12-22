package proxy

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/AdguardTeam/urlfilter/rules"
)

func TestStripMetaCSP_RemovesMetaCSPTag(t *testing.T) {
	body := `<html><head><meta http-equiv="Content-Security-Policy" content="script-src 'self'"><title>t</title></head><body></body></html>`
	got := stripMetaCSP(body)
	if strings.Contains(got, "Content-Security-Policy") {
		t.Fatalf("expected meta CSP tag to be stripped, got: %s", got)
	}
	if !strings.Contains(got, "<title>t</title>") {
		t.Fatalf("expected rest of body to survive stripping, got: %s", got)
	}
}

func TestStripMetaCSP_ReportOnlyVariantAlsoStripped(t *testing.T) {
	body := `<meta http-equiv="Content-Security-Policy-Report-Only" content="default-src 'none'">`
	got := stripMetaCSP(body)
	if strings.Contains(got, "Content-Security-Policy") {
		t.Fatalf("expected report-only meta CSP tag to be stripped, got: %s", got)
	}
}

func TestStripMetaCSP_CaseInsensitive(t *testing.T) {
	body := `<META HTTP-EQUIV="content-security-policy" CONTENT="default-src 'self'">`
	got := stripMetaCSP(body)
	if strings.Contains(strings.ToLower(got), "content-security-policy") {
		t.Fatalf("expected case-insensitive stripping, got: %s", got)
	}
}

func TestStripMetaCSP_NoMetaCSP_BodyUnchanged(t *testing.T) {
	body := `<html><head><title>no csp here</title></head></html>`
	got := stripMetaCSP(body)
	if got != body {
		t.Fatalf("expected body unchanged when no meta CSP present, got: %s", got)
	}
}

func TestFilterHTML_SkipsUnsupportedContentEncodingWithoutCorruption(t *testing.T) {
	rawBrotli := []byte{0x1b, 0x0b, 0x00, 0xf8, 0x25, 0xaa, 0xbb}
	res := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Encoding": []string{"br"}, "Content-Type": []string{"text/html"}},
		Body:       io.NopCloser(bytes.NewReader(rawBrotli)),
	}
	s := &Server{}
	sess := &Session{HTTPResponse: res}
	if err := s.filterHTML(sess); err != nil {
		t.Fatalf("filterHTML returned error for br response: %v", err)
	}
	if got := res.Header.Get("Content-Encoding"); got != "br" {
		t.Fatalf("Content-Encoding = %q, want br preserved", got)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, rawBrotli) {
		t.Fatalf("br body was modified: got %x, want %x", body, rawBrotli)
	}
}

func TestNewBlockedResponse_SubresourceReturnsEmpty403(t *testing.T) {
	u, _ := url.Parse("https://ads.example.com/ad.js")
	req := &http.Request{Method: http.MethodGet, URL: u, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1}
	rule, err := rules.NewNetworkRule("||ads.example.com^", 1)
	if err != nil {
		t.Fatal(err)
	}

	subSess := &Session{
		HTTPRequest: req,
		Request:     rules.NewRequest(u.String(), "https://site.example", rules.TypeScript),
	}
	subRes := newBlockedResponse(subSess, rule)
	if subRes.StatusCode != http.StatusForbidden {
		t.Errorf("subresource status = %d, want 403", subRes.StatusCode)
	}
	if subRes.ContentLength != 0 {
		t.Errorf("subresource ContentLength = %d, want 0", subRes.ContentLength)
	}
	if subRes.Close {
		t.Error("subresource blocked response should not force connection close")
	}

	docSess := &Session{
		HTTPRequest: req,
		Request:     rules.NewRequest(u.String(), "", rules.TypeDocument),
	}
	docRes := newBlockedResponse(docSess, rule)
	if docRes.StatusCode != http.StatusForbidden {
		t.Errorf("document status = %d, want 403", docRes.StatusCode)
	}
	if docRes.ContentLength <= 0 {
		t.Errorf("document ContentLength = %d, want > 0 HTML page", docRes.ContentLength)
	}
}
