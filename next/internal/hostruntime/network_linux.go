//go:build linux

package hostruntime

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/md-riaz/NovaPanel/next/internal/control"
)

const dnsReady = "ready"

func checkNetworkConfig(config Config) error {
	panel, port, err := net.SplitHostPort(config.PanelAddress)
	if err != nil || !net.ParseIP(panel).IsLoopback() || !validPort(port) {
		return control.ErrInvalid
	}
	public, port, err := net.SplitHostPort(config.PublicAddress)
	if err != nil || (public != "" && net.ParseIP(public) == nil) || !validPort(port) || port == "443" || config.PanelAddress == config.PublicAddress {
		return control.ErrInvalid
	}
	endpoint, err := url.Parse(config.ACMEURL)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" {
		return control.ErrInvalid
	}
	if config.ACMEEmail != "" {
		address, err := mail.ParseAddress(config.ACMEEmail)
		if err != nil || address.Address != config.ACMEEmail {
			return control.ErrInvalid
		}
	}
	if config.DNSResolver != "" {
		dnsHost, port, err := net.SplitHostPort(config.DNSResolver)
		if err != nil || dnsHost == "" || !validPort(port) {
			return control.ErrInvalid
		}
	}
	if config.ExpectedAddress != "" && net.ParseIP(config.ExpectedAddress) == nil {
		return control.ErrInvalid
	}
	return nil
}

func validPort(value string) bool {
	port, err := strconv.Atoi(value)
	return err == nil && port > 0 && port <= 65535 && strconv.Itoa(port) == value
}

func (host *runtimeHost) checkDNS(ctx context.Context, domain string) control.Outcome {
	want := net.ParseIP(host.ExpectedAddress)
	if want == nil {
		return control.Outcome{DNS: "unknown", Message: "Set PANEL_PUBLIC_IP to this server's public address before checking DNS."}
	}
	resolver := net.DefaultResolver
	if host.DNSResolver != "" {
		resolver = &net.Resolver{PreferGo: true, StrictErrors: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, host.DNSResolver)
		}}
	}
	lookup, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	addresses, err := resolver.LookupIP(lookup, "ip", domain+".")
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			return control.Outcome{DNS: "missing", Message: "Publish an A or AAAA record pointing to the server's expected public address."}
		}
		return control.Outcome{DNS: "unavailable", Message: "DNS lookup failed. Check the resolver configuration and try again."}
	}
	return addressOutcome(addresses, want)
}

func addressOutcome(addresses []net.IP, want net.IP) control.Outcome {
	if len(addresses) == 0 {
		return control.Outcome{DNS: "missing", Message: "Publish an A or AAAA record pointing to the server's expected public address."}
	}
	for _, address := range addresses {
		if !address.Equal(want) {
			return control.Outcome{DNS: "mismatch", Message: "Point this domain's A or AAAA record to the expected public address and remove stale records."}
		}
	}
	return control.Outcome{DNS: dnsReady, Message: "DNS points to the configured public address."}
}

func (host *runtimeHost) certificatePaths(site siteState) (string, string) {
	dir := filepath.Join(host.workspace(site.ID), "certificates", site.Certificate)
	return filepath.Join(dir, "fullchain.pem"), filepath.Join(dir, "privkey.pem")
}

func (host *runtimeHost) stageCertificate(ctx context.Context, site siteState) error {
	certFile, keyFile := host.certificatePaths(site)
	final := filepath.Dir(certFile)
	if _, err := os.Lstat(final); err == nil {
		if err := trustedDir(final, 0, false); err != nil {
			return err
		}
		_, _, _, err := loadCertificate(certFile, keyFile, site.Domain, true)
		return err
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	workspace := host.workspace(site.ID)
	settings := filepath.Join(workspace, "acme", site.Certificate)
	config := filepath.Join(settings, "config")
	challenge := filepath.Join(workspace, "challenge")
	challengeTokens := filepath.Join(challenge, ".well-known", "acme-challenge")
	for _, dir := range []string{filepath.Dir(settings), settings, config, filepath.Dir(final)} {
		if err := trustedDir(dir, 0700, true); err != nil {
			return err
		}
	}
	if err := trustedDir(challengeTokens, 0755, true); err != nil {
		return err
	}
	if err := run(ctx, "/usr/bin/setfacl", "-m", "d:u:www-data:r-x", "--", challengeTokens); err != nil {
		return err
	}
	name := "novapanel-" + site.ID
	live := filepath.Join(config, "live", name)
	certLink, keyLink := filepath.Join(live, "fullchain.pem"), filepath.Join(live, "privkey.pem")
	cert, key, err := acmeFiles(config, name, certLink, keyLink)
	if errors.Is(err, os.ErrNotExist) {
		if err := run(ctx, "/usr/bin/certbot", "certonly", "--webroot", "--webroot-path", challenge, "--config-dir", config,
			"--work-dir", filepath.Join(settings, "work"), "--logs-dir", filepath.Join(settings, "logs"), "--server", host.ACMEURL,
			"--agree-tos", "--non-interactive", "--no-directory-hooks", "--email", host.ACMEEmail, "--cert-name", name, "-d", site.Domain); err != nil {
			return err
		}
		cert, key, err = acmeFiles(config, name, certLink, keyLink)
	}
	if err != nil {
		return err
	}
	_, certData, keyData, err := loadCertificate(cert, key, site.Domain, true)
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(final), ".tls-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	for filename, data := range map[string][]byte{"fullchain.pem": certData, "privkey.pem": keyData} {
		if err := atomicFile(filepath.Join(stage, filename), 0600, func(file *os.File) error {
			_, err := file.Write(data)
			return err
		}); err != nil {
			return err
		}
	}
	if err := os.Rename(stage, final); err != nil {
		return err
	}
	return syncDir(filepath.Dir(final))
}

var lineageFile = regexp.MustCompile("^(fullchain|privkey)[1-9][0-9]*\\.pem$")

func acmeFiles(config, name, certLink, keyLink string) (string, string, error) {
	paths := make([]string, 0, 2)
	archive := filepath.Join(config, "archive", name)
	for _, link := range []string{certLink, keyLink} {
		resolved, err := filepath.EvalSymlinks(link)
		if err != nil {
			return "", "", err
		}
		if filepath.Dir(resolved) != archive || !lineageFile.MatchString(filepath.Base(resolved)) {
			return "", "", control.ErrConflict
		}
		if err := trustedDir(archive, 0, false); err != nil {
			return "", "", err
		}
		paths = append(paths, resolved)
	}
	return paths[0], paths[1], nil
}

func loadCertificate(certPath, keyPath, domain string, requireCurrent bool) (tls.Certificate, []byte, []byte, error) {
	files := make([][]byte, 0, 2)
	for _, path := range []string{certPath, keyPath} {
		file, err := regular(path, 0)
		if err != nil {
			return tls.Certificate{}, nil, nil, err
		}
		data, err := io.ReadAll(io.LimitReader(file, 64<<10+1))
		file.Close()
		if err != nil || len(data) > 64<<10 {
			return tls.Certificate{}, nil, nil, control.ErrInvalid
		}
		files = append(files, data)
	}
	pair, err := tls.X509KeyPair(files[0], files[1])
	now := time.Now()
	if err != nil || pair.Leaf == nil || pair.Leaf.VerifyHostname(domain) != nil || (requireCurrent && (now.Before(pair.Leaf.NotBefore) || !now.Before(pair.Leaf.NotAfter))) {
		return tls.Certificate{}, nil, nil, errors.New("certificate does not match the managed site or validity period")
	}
	return pair, files[0], files[1], nil
}

func (host *runtimeHost) httpsReady(ctx context.Context, site siteState, requireCurrent bool) bool {
	cert, key := host.certificatePaths(site)
	pair, _, _, err := loadCertificate(cert, key, site.Domain, requireCurrent)
	if err != nil {
		return false
	}
	config := &tls.Config{
		ServerName: site.Domain, MinVersion: tls.VersionTLS12, InsecureSkipVerify: true,
		VerifyConnection: func(peer tls.ConnectionState) error {
			if len(peer.PeerCertificates) == 0 || !bytes.Equal(peer.PeerCertificates[0].Raw, pair.Leaf.Raw) {
				return errors.New("HTTPS endpoint is not serving the expected pinned certificate")
			}
			return nil
		},
	}
	dialer := tls.Dialer{NetDialer: &net.Dialer{Timeout: time.Second}, Config: config}
	conn, err := dialer.DialContext(ctx, "tcp", host.endpoint(true))
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

var (
	accessDate = regexp.MustCompile("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}[+-][0-9]{2}:[0-9]{2}$")
	errorDate  = regexp.MustCompile("^[0-9]{4}/[0-9]{2}/[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}$")
	logStatus  = regexp.MustCompile("^[1-5][0-9]{2}$")
)

func (host *runtimeHost) logs(site siteState, filter string) (string, error) {
	var output strings.Builder
	dir := filepath.Join(host.workspace(site.ID), "logs")
	if err := trustedDir(dir, 0, false); err != nil {
		return "", err
	}
	for _, kind := range []string{"access", "error"} {
		if filter != "" && filter != kind {
			continue
		}
		lines, err := readTail(filepath.Join(dir, kind+".log"), uint32(host.nginxUID))
		if err != nil {
			return "", err
		}
		for _, line := range lines {
			if safe := redactLog(kind, line); safe != "" {
				if kind == "access" {
					fields := strings.Fields(safe)
					if name := fields[2]; name != "/" && name != "[withheld]" {
						if !host.publishedLogPath(site, name[1:]) {
							fields[2] = "[withheld]"
							safe = strings.Join(fields, " ")
						}
					}
				}
				output.WriteString(safe + "\n")
			}
		}
	}
	const maxOutput = 15 << 10
	text := output.String()
	if len(text) > maxOutput {
		_, text, _ = strings.Cut(text[len(text)-maxOutput:], "\n")
	}
	return text, nil
}

func (host *runtimeHost) publishedLogPath(site siteState, relative string) bool {
	name := filepath.Join(host.release(site), relative)
	if err := trustedDir(filepath.Dir(name), 0, false); err != nil {
		return false
	}
	file, err := regular(name, 0)
	if err != nil {
		return false
	}
	file.Close()
	return true
}

func redactLog(kind, line string) string {
	if kind == "error" {
		if len(line) < 22 || !errorDate.MatchString(line[:19]) {
			return ""
		}
		_, severity, _ := strings.Cut(line[19:], "[")
		severity, _, _ = strings.Cut(severity, "]")
		switch severity {
		case "warn", "error", "crit", "alert", "emerg":
			return line[:19] + " [" + severity + "] Nginx error details withheld"
		}
		return ""
	}
	fields := strings.SplitN(line, " ", 4)
	if len(fields) != 4 || !accessDate.MatchString(fields[0]) || !logStatus.MatchString(fields[2]) {
		return ""
	}
	switch fields[1] {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
	default:
		return ""
	}
	path, _, _ := strings.Cut(fields[3], "?")
	if path != "/" && (!strings.HasPrefix(path, "/") || !validPath(path[1:])) {
		path = "[withheld]"
	}
	for _, label := range []string{"token", "pass", "session", "secret", "auth", "credential", "cookie", "bearer", "key"} {
		if strings.Contains(strings.ToLower(path), label) {
			path = "[withheld]"
			break
		}
	}
	return strings.Join([]string{fields[0], fields[1], path, fields[2]}, " ")
}
