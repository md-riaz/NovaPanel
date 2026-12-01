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
			if body.Name != "_acme-challenge.example.com" || body.Content != "wildcard-value" {
				t.Fatalf("unexpected TXT: %+v", body)
			}
			io.WriteString(w, `{"success":true,"result":{"id":"new","type":"TXT","name":"_acme-challenge.example.com","content":"wildcard-value","ttl":120}}`)
		case http.MethodGet:
			io.WriteString(w, `{"success":true,"result":[{"id":"quoted","type":"TXT","name":"_acme-challenge.example.com","content":"\"wildcard-value\"","ttl":120},{"id":"new","type":"TXT","name":"_acme-challenge.example.com","content":"wildcard-value","ttl":120},{"id":"apex","type":"TXT","name":"_acme-challenge.example.com","content":"apex-value","ttl":120}]}`)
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

func TestCreateRejectsProviderMismatchAndEnvelopeErrors(t *testing.T) {
	for _, body := range []string{
		`{"success":true,"result":{"id":"record","content":"wrong","proxied":true}}`,
		`{"success":true,"errors":[{"code":1000}],"result":{"id":"record","content":"192.0.2.1","proxied":true}}`,
	} {
		p := New("secret", map[string]string{"example.com": "zone123"})
		p.client = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
		})}
		if _, err := p.Create(context.Background(), "example.com", dns.Record{Type: "A", Name: "www.example.com", Value: "192.0.2.1", TTL: 1, Proxied: true}); err == nil {
			t.Fatalf("accepted invalid provider response: %s", body)
		}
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
