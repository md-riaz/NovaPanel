package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"novapanel/internal/dns"
	"novapanel/internal/rpcerr"
)

var errProvider = errors.New("cloudflare DNS request failed")

// Provider uses zone IDs resolved by the integration probe.
type Provider struct {
	token  string
	zones  map[string]string
	client *http.Client
}

func New(token string, zones map[string]string) *Provider {
	client := *http.DefaultClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Provider{token: token, zones: zones, client: &client}
}

type cfRecord struct {
	ID       string `json:"id,omitempty"`
	Type     string `json:"type"`
	Name     string `json:"name"`
	Content  string `json:"content"`
	TTL      int    `json:"ttl"`
	Priority *int   `json:"priority,omitempty"`
	Proxied  *bool  `json:"proxied,omitempty"`
	Comment  string `json:"comment"`
}

func toCF(r dns.Record) cfRecord {
	v := cfRecord{Type: r.Type, Name: r.Name, Content: r.Value, TTL: r.TTL, Comment: r.Comment}
	if r.Type == "TXT" {
		v.Content = encodeTXT(r.Value)
	}
	if r.Type == "MX" {
		v.Priority = &r.Priority
	}
	if r.Type == "A" || r.Type == "AAAA" || r.Type == "CNAME" {
		v.Proxied = &r.Proxied
	}
	return v
}
func fromCF(v cfRecord) dns.Record {
	r := dns.Record{ID: v.ID, Type: v.Type, Name: v.Name, Value: v.Content, TTL: v.TTL, Comment: v.Comment}
	if v.Type == "TXT" {
		if value, ok := decodeTXT(v.Content); ok {
			r.Value = value
		}
	}
	if v.Priority != nil {
		r.Priority = *v.Priority
	}
	if v.Proxied != nil {
		r.Proxied = *v.Proxied
	}
	return r
}

func encodeTXT(value string) string {
	var content strings.Builder
	content.WriteByte('"')
	for i := 0; i < len(value); i++ {
		if i > 0 && i%255 == 0 {
			content.WriteString(`" "`)
		}
		if value[i] == '"' || value[i] == '\\' || value[i] < 0x20 || value[i] >= 0x7f {
			fmt.Fprintf(&content, `\%03d`, value[i])
		} else {
			content.WriteByte(value[i])
		}
	}
	content.WriteByte('"')
	return content.String()
}

func decodeTXT(content string) (string, bool) {
	content = strings.TrimSpace(content)
	if len(content) < 2 || content[0] != '"' || strings.ContainsAny(content, "\r\n") {
		return "", false
	}
	var value strings.Builder
	for len(content) > 0 {
		if content[0] != '"' {
			return "", false
		}
		content = content[1:]
		closed := false
		for len(content) > 0 {
			if content[0] == '"' {
				content = strings.TrimSpace(content[1:])
				closed = true
				break
			}
			if content[0] != '\\' {
				value.WriteByte(content[0])
				content = content[1:]
				continue
			}
			content = content[1:]
			if len(content) == 0 {
				return "", false
			}
			if len(content) >= 3 && content[0] >= '0' && content[0] <= '9' && content[1] >= '0' && content[1] <= '9' && content[2] >= '0' && content[2] <= '9' {
				decimal := int(content[0]-'0')*100 + int(content[1]-'0')*10 + int(content[2]-'0')
				if decimal > 255 {
					return "", false
				}
				value.WriteByte(byte(decimal))
				content = content[3:]
				continue
			}
			value.WriteByte(content[0])
			content = content[1:]
		}
		if !closed {
			return "", false
		}
	}
	return value.String(), true
}

func sameContent(record dns.Record, content string) bool {
	switch record.Type {
	case "A", "AAAA":
		want, wantErr := netip.ParseAddr(record.Value)
		got, gotErr := netip.ParseAddr(content)
		return wantErr == nil && gotErr == nil && want == got
	case "CNAME", "MX":
		return strings.EqualFold(strings.TrimSuffix(record.Value, "."), strings.TrimSuffix(content, "."))
	case "TXT":
		got, ok := decodeTXT(content)
		return ok && got == record.Value
	default:
		return content == record.Value
	}
}

func (p *Provider) request(ctx context.Context, method, path string, input any, output any) error {
	var body io.Reader
	if input != nil {
		b, err := json.Marshal(input)
		if err != nil {
			return errProvider
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.cloudflare.com/client/v4"+path, body)
	if err != nil {
		return errProvider
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := p.client.Do(req)
	if err != nil {
		return errProvider
	}
	defer res.Body.Close()
	var envelope struct {
		Success    bool              `json:"success"`
		Errors     []json.RawMessage `json:"errors"`
		Result     json.RawMessage   `json:"result"`
		ResultInfo struct {
			TotalPages int `json:"total_pages"`
		} `json:"result_info"`
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 || json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&envelope) != nil || !envelope.Success || len(envelope.Errors) != 0 {
		return errProvider
	}
	if output != nil {
		if err := json.Unmarshal(envelope.Result, output); err != nil {
			return errProvider
		}
	}
	return nil
}

func (p *Provider) path(zone string) (string, error) {
	zoneID := p.zones[zone]
	if zoneID == "" {
		return "", errProvider
	}
	return "/zones/" + url.PathEscape(zoneID) + "/dns_records", nil
}

func (p *Provider) List(ctx context.Context, zone string) ([]dns.Record, error) {
	path, err := p.path(zone)
	if err != nil {
		return nil, err
	}
	var out []dns.Record
	for page := 1; ; page++ {
		var records []cfRecord
		// A short page terminates the complete listing; an extra empty page is harmless.
		if err := p.request(ctx, http.MethodGet, fmt.Sprintf("%s?per_page=100&page=%d", path, page), nil, &records); err != nil {
			return nil, err
		}
		for _, r := range records {
			out = append(out, fromCF(r))
		}
		if len(records) < 100 {
			return out, nil
		}
	}
}
func (p *Provider) Create(ctx context.Context, zone string, r dns.Record) (string, error) {
	path, err := p.path(zone)
	if err != nil {
		return "", err
	}
	var result cfRecord
	if err = p.request(ctx, http.MethodPost, path, toCF(r), &result); err != nil {
		return "", err
	}
	if result.ID == "" || !sameContent(r, result.Content) || ((r.Type == "A" || r.Type == "AAAA" || r.Type == "CNAME") && (result.Proxied == nil || *result.Proxied != r.Proxied)) {
		return "", errProvider
	}
	return result.ID, nil
}
func (p *Provider) Update(ctx context.Context, zone string, r dns.Record) error {
	path, err := p.path(zone)
	if err != nil {
		return err
	}
	if r.ID == "" {
		return errProvider
	}
	return p.request(ctx, http.MethodPut, path+"/"+url.PathEscape(r.ID), toCF(r), nil)
}
func (p *Provider) Delete(ctx context.Context, zone string, r dns.Record) error {
	path, err := p.path(zone)
	if err != nil {
		return err
	}
	if r.ID == "" {
		return errProvider
	}
	return p.request(ctx, http.MethodDelete, path+"/"+url.PathEscape(r.ID), nil, nil)
}
func (p *Provider) PresentTXT(ctx context.Context, fqdn, value string) error {
	zone := ""
	for name := range p.zones {
		if fqdn == name || strings.HasSuffix(strings.TrimSuffix(fqdn, "."), "."+name) {
			if len(name) > len(zone) {
				zone = name
			}
		}
	}
	if zone == "" {
		return errProvider
	}
	_, err := p.Create(ctx, zone, dns.Record{Type: "TXT", Name: strings.TrimSuffix(fqdn, "."), Value: value, TTL: 120})
	return err
}
func (p *Provider) CleanupTXT(ctx context.Context, fqdn, value string) error {
	zone := ""
	name := strings.TrimSuffix(fqdn, ".")
	for candidate := range p.zones {
		if name == candidate || strings.HasSuffix(name, "."+candidate) {
			if len(candidate) > len(zone) {
				zone = candidate
			}
		}
	}
	if zone == "" {
		return errProvider
	}
	records, err := p.List(ctx, zone)
	if err != nil {
		return err
	}
	for _, record := range records {
		if record.Type == "TXT" && record.Name == name && record.Value == value {
			return p.Delete(ctx, zone, record)
		}
	}
	return nil
}
func (p *Provider) Verify(ctx context.Context, domain string) (bool, error) {
	zone := ""
	for candidate := range p.zones {
		if (domain == candidate || strings.HasSuffix(domain, "."+candidate)) && len(candidate) > len(zone) {
			zone = candidate
		}
	}
	if zone == "" {
		return false, errProvider
	}
	records, err := p.List(ctx, zone)
	if err != nil {
		return false, err
	}
	for _, record := range records {
		if record.Name == domain && record.Proxied && (record.Type == "A" || record.Type == "AAAA" || record.Type == "CNAME") {
			return true, nil
		}
	}
	return false, nil
}
func (p *Provider) Purge(ctx context.Context, zone string, urls []string) error {
	if err := dns.ValidatePurgeURLs(zone, urls); err != nil {
		return err
	}
	zoneID := p.zones[zone]
	if zoneID == "" {
		return rpcerr.Errf("not_found", "DNS zone not found")
	}
	var body any = map[string]any{"purge_everything": true}
	if len(urls) > 0 {
		body = map[string]any{"files": urls}
	}
	err := p.request(ctx, http.MethodPost, "/zones/"+url.PathEscape(zoneID)+"/purge_cache", body, nil)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

var _ dns.Provider = (*Provider)(nil)
