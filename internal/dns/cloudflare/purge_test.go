package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"novapanel/internal/dns"
	"novapanel/internal/rpcerr"
)

func TestPurge(t *testing.T) {
	var body map[string]any
	status, response := 200, `{"success":true,"result":{}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/client/v4/zones/zone123/purge_cache" {
			t.Error("incorrect purge endpoint")
		}
		body = nil
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(response))
	}))
	defer server.Close()
	p := New("token", map[string]string{"example.com": "zone123"})
	p.client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		r.URL.Scheme = "http"
		r.URL.Host = strings.TrimPrefix(server.URL, "http://")
		return http.DefaultTransport.RoundTrip(r)
	})}
	if err := p.Purge(context.Background(), "example.com", nil); err != nil || body["purge_everything"] != true {
		t.Fatalf("purge all: %v %v", body, err)
	}
	if _, ok := body["files"]; ok {
		t.Fatalf("purge all contains files: %v", body)
	}
	if err := p.Purge(context.Background(), "example.com", []string{"https://example.com/a"}); err != nil {
		t.Fatal(err)
	}
	if files, ok := body["files"].([]any); !ok || len(files) != 1 || files[0] != "https://example.com/a" {
		t.Fatalf("files: %v", body)
	}
	if _, ok := body["purge_everything"]; ok {
		t.Fatalf("files contains purge_everything: %v", body)
	}
	if err := p.Purge(context.Background(), "unknown.example", nil); err == nil {
		t.Fatal("unknown zone accepted")
	} else if coded, ok := err.(*rpcerr.CodedError); !ok || coded.Code != "not_found" {
		t.Fatalf("unknown zone: %v", err)
	}
	for _, urls := range [][]string{{"not a URL"}, {"ftp://example.com/a"}, {"javascript:alert(1)"}, {"/foo"}, {"https:///foo"}, {""}, {" "}, {"https://user:pass@example.com/"}, {"https://example.com:99999/a"}, {"https://example.com:0/a"}, {"https://example.com:abc/a"}, {"https://example.com/a#section"}, {"https://example.com/a#"}, make([]string, 31)} {
		err := p.Purge(context.Background(), "example.com", urls)
		if coded, ok := err.(*rpcerr.CodedError); !ok || coded.Code != "invalid_argument" {
			t.Fatalf("invalid URL accepted: %v", err)
		}
	}
	for _, status = range []int{400, 500} {
		if err := p.Purge(context.Background(), "example.com", nil); err == nil {
			t.Fatal("HTTP error accepted")
		}
	}
	status, response = 200, `{"success":false,"errors":[{"message":"secret"}]}`
	if err := p.Purge(context.Background(), "example.com", nil); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal("API error not safely handled")
	}
}

func TestValidatePurgeURLs(t *testing.T) {
	for _, urls := range [][]string{nil, {}, {"http://example.com/a?x=1", "https://example.com/b?q=test"}, {"https://example.com/a%23b"}} {
		if err := dns.ValidatePurgeURLs("example.com", urls); err != nil {
			t.Fatalf("valid URLs %v: %v", urls, err)
		}
	}
}

func TestPurgeURLZoneBoundaries(t *testing.T) {
	for _, tc := range []struct {
		url   string
		valid bool
	}{
		{"https://EXAMPLE.COM./a", true}, {"https://Sub.Example.Com/a", true},
		{"https://notexample.com/a", false}, {"https://example.com.evil/a", false},
		{"https://bad..example.com/a", false}, {"https://example.com../a", false},
		{"https://evil.com/a", false},
	} {
		if err := dns.ValidatePurgeURLs("example.com", []string{tc.url}); (err == nil) != tc.valid {
			t.Errorf("%q: %v", tc.url, err)
		}
	}
}

func TestPurgeCanceledContext(t *testing.T) {
	p := New("token", map[string]string{"example.com": "zone123"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.Purge(ctx, "example.com", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled purge: %v", err)
	}
}
