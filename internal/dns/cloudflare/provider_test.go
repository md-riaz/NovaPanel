package cloudflare

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"novapanel/internal/dns"
)

func TestProviderCRUD(t *testing.T) {
	p := New("sensitive-token", map[string]string{"example.com": "zone123"})
	p.client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer sensitive-token" || !strings.HasPrefix(r.URL.Path, "/client/v4/zones/zone123/dns_records") {
			t.Fatal("bad request")
		}
		result := `{"success":true,"result":{}}`
		if r.Method == http.MethodGet {
			result = `{"success":true,"result":[{"id":"rec123","type":"A","name":"www.example.com","content":"192.0.2.1","ttl":1,"proxied":true,"comment":"novapanel:obj_id=one"}]}`
		} else if r.Method == http.MethodPost {
			result = `{"success":true,"result":{"id":"rec123","type":"A","name":"www.example.com","content":"192.0.2.1","ttl":1,"proxied":true,"comment":"novapanel:obj_id=one"}}`
		}
		if r.Method == http.MethodPost || r.Method == http.MethodPut {
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), `"comment":"novapanel:obj_id=one"`) || !strings.Contains(string(b), `"proxied":true`) {
				t.Fatal("missing ownership or proxy field")
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(result)), Header: make(http.Header)}, nil
	})}
	ctx := context.Background()
	record := dns.Record{Type: "A", Name: "www.example.com", Value: "192.0.2.1", TTL: 1, Proxied: true, Comment: "novapanel:obj_id=one"}
	id, err := p.Create(ctx, "example.com", record)
	if err != nil || id != "rec123" {
		t.Fatalf("create: %s %v", id, err)
	}
	records, err := p.List(ctx, "example.com")
	if err != nil || len(records) != 1 || records[0].Comment != record.Comment {
		t.Fatal("list failed")
	}
	record.ID = id
	if err := p.Update(ctx, "example.com", record); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(ctx, "example.com", record); err != nil {
		t.Fatal(err)
	}
}

func TestPresentAndCleanupTXTOnlyOwnValue(t *testing.T) {
	var deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Fatal("missing bearer token")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodPost:
			var body cfRecord
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body.Name != "_acme-challenge.example.com" || body.Content != `"wildcard-value"` {
				t.Fatalf("unexpected TXT: %+v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": cfRecord{ID: "new", Type: "TXT", Name: body.Name, Content: body.Content, TTL: 120}})
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": []cfRecord{
				{ID: "literal-quotes", Type: "TXT", Name: "_acme-challenge.example.com", Content: encodeTXT(`"wildcard-value"`), TTL: 120},
				{ID: "new", Type: "TXT", Name: "_acme-challenge.example.com", Content: encodeTXT("wildcard-value"), TTL: 120},
				{ID: "apex", Type: "TXT", Name: "_acme-challenge.example.com", Content: encodeTXT("apex-value"), TTL: 120},
			}})
		case http.MethodDelete:
			deleted = append(deleted, r.URL.Path)
			io.WriteString(w, `{"success":true,"result":{}}`)
		default:
			t.Fatalf("unexpected request %s", r.Method)
		}
	}))
	defer server.Close()
	p := New("secret", map[string]string{"example.com": "zone123"})
	base, _ := url.Parse(server.URL)
	p.client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		r.URL.Scheme, r.URL.Host = base.Scheme, base.Host
		return http.DefaultTransport.RoundTrip(r)
	})}
	ctx := context.Background()
	if err := p.PresentTXT(ctx, "_acme-challenge.example.com", "wildcard-value"); err != nil {
		t.Fatal(err)
	}
	if err := p.CleanupTXT(ctx, "_acme-challenge.example.com", "wildcard-value"); err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 1 || !strings.HasSuffix(deleted[0], "/new") {
		t.Fatalf("deleted records: %v", deleted)
	}
}

func TestTXTContentPresentationRoundTrip(t *testing.T) {
	tests := []struct {
		name     string
		value    string
		segments int
	}{
		{"challenge", "challenge-value", 1},
		{"escaped", `part "quoted" \\ path`, 1},
		{"255 octets", strings.Repeat("a", 255), 1},
		{"256 octets", strings.Repeat("a", 256), 2},
		{"4096 escaped octets", strings.Repeat(`"\`, 2048), 17},
		{"4096 non-ASCII octets", strings.Repeat("é", 2048), 17},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			encoded := encodeTXT(test.value)
			got, ok := decodeTXT(encoded)
			if !ok || got != test.value {
				t.Fatalf("round trip: got %q ok=%v", got, ok)
			}
			if segments := strings.Count(encoded, `" "`) + 1; segments != test.segments {
				t.Fatalf("segments=%d want=%d", segments, test.segments)
			}
		})
	}
	if got, ok := decodeTXT(`"challenge-" "value"`); !ok || got != "challenge-value" {
		t.Fatalf("split TXT: %q %v", got, ok)
	}
	if _, ok := decodeTXT("challenge-value"); ok {
		t.Fatal("accepted non-presentation TXT content")
	}
}

func TestCreateRejectsProviderMismatchAndEnvelopeErrors(t *testing.T) {
	tests := []struct {
		name    string
		record  dns.Record
		body    string
		wantErr bool
	}{
		{"different address", dns.Record{Type: "A", Value: "192.0.2.1", Proxied: true}, `{"success":true,"result":{"id":"record","content":"192.0.2.2","proxied":true}}`, true},
		{"errors with success", dns.Record{Type: "A", Value: "192.0.2.1", Proxied: true}, `{"success":true,"errors":[{"code":1000}],"result":{"id":"record","content":"192.0.2.1","proxied":true}}`, true},
		{"canonical IPv6", dns.Record{Type: "AAAA", Value: "2001:0db8:0:0:0:0:0:1"}, `{"success":true,"result":{"id":"record","content":"2001:db8::1","proxied":false}}`, false},
		{"canonical hostname", dns.Record{Type: "CNAME", Value: "Target.Example.com"}, `{"success":true,"result":{"id":"record","content":"target.example.com.","proxied":false}}`, false},
		{"TXT presentation", dns.Record{Type: "TXT", Value: "challenge-value"}, `{"success":true,"result":{"id":"record","content":"\"challenge-value\""}}`, false},
		{"different decoded TXT", dns.Record{Type: "TXT", Value: "challenge-value"}, `{"success":true,"result":{"id":"record","content":"\"\\\"challenge-value\\\"\""}}`, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := New("secret", map[string]string{"example.com": "zone123"})
			p.client = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(test.body)), Header: make(http.Header)}, nil
			})}
			_, err := p.Create(context.Background(), "example.com", test.record)
			if (err != nil) != test.wantErr {
				t.Fatalf("error=%v wantErr=%v", err, test.wantErr)
			}
		})
	}
}

func TestProviderVerify(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/client/v4/zones/zone123/dns_records" {
			t.Errorf("path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"success":true,"result":[{"type":"A","name":"www.example.com","content":"192.0.2.1","proxied":true}]}`)
	}))
	defer server.Close()
	base, _ := url.Parse(server.URL)
	p := New("token", map[string]string{"example.com": "zone123"})
	p.client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		copy := r.Clone(r.Context())
		copy.URL.Scheme, copy.URL.Host = base.Scheme, base.Host
		return http.DefaultTransport.RoundTrip(copy)
	})}
	got, err := p.Verify(context.Background(), "www.example.com")
	if err != nil || !got {
		t.Fatalf("verify: %v %v", got, err)
	}
}
