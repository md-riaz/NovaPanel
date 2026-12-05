//go:build linux

package hostruntime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/md-riaz/NovaPanel/next/internal/control"
	"golang.org/x/sys/unix"
)

const (
	nginxDir    = "/etc/nginx/conf.d"
	phpDir      = "/etc/php/8.3/fpm/pool.d"
	nginxBin    = "/usr/sbin/nginx"
	phpBin      = "/usr/sbin/php-fpm8.3"
	phpPID      = "/run/php/php8.3-fpm.pid"
	controlPath = "/_novapanel_starter_health"
)

func (host *runtimeHost) fpmSocket(site string) string {
	return filepath.Join(host.Root, "fpm", "np-"+site+".sock")
}

func listens(address string, ssl, defaultServer bool) string {
	host, port, _ := net.SplitHostPort(address)
	var options string
	if ssl {
		port, options = "443", " ssl"
	}
	if defaultServer {
		options += " default_server"
	}
	if host == "" {
		return fmt.Sprintf("listen 0.0.0.0:%s%s;\nlisten [::]:%s%s;\n", port, options, port, options)
	}
	return fmt.Sprintf("listen %s%s;\n", net.JoinHostPort(host, port), options)
}

func (host *runtimeHost) renderPanel() string {
	return "# owned by NovaPanel Next Starter\n" +
		"log_format novapanel_starter '$time_iso8601 $request_method $status $uri';\nserver {\n" +
		listens(host.PublicAddress, false, true) +
		"server_name _;\n" + host.renderProbe("novapanel-starter") +
		"location / { return 404; }\n}\nserver {\n" + listens(host.PublicAddress, true, true) +
		"server_name _;\nssl_reject_handshake on;\n}\n"
}

func (host *runtimeHost) renderProbe(value string) string {
	local, _, _ := net.SplitHostPort(host.endpoint(false))
	return fmt.Sprintf("location = %s { access_log off; if ($remote_addr != %s) { return 404; } return 200 '%s'; }\n", controlPath, local, value)
}

func (host *runtimeHost) renderNginx(site siteState) string {
	if site.ID == "" || site.Removed {
		return ""
	}
	workspace := host.workspace(site.ID)
	var config strings.Builder
	fmt.Fprintf(&config, "# owned by NovaPanel site %s\nserver {\n%sserver_name %s;\n", site.ID, listens(host.PublicAddress, false, false), site.Domain)
	if site.Certificate != "" {
		cert, key := host.certificatePaths(site)
		fmt.Fprintf(&config, "%sssl_certificate %s;\nssl_certificate_key %s;\nssl_protocols TLSv1.2 TLSv1.3;\n", listens(host.PublicAddress, true, false), cert, key)
	}
	fmt.Fprintf(&config, "root %s;\ndisable_symlinks on;\naccess_log %s/logs/access.log novapanel_starter;\nerror_log %s/logs/error.log warn;\n", host.release(site), workspace, workspace)
	config.WriteString(host.renderProbe(probeValue(site)))
	fmt.Fprintf(&config, "location ^~ /.well-known/acme-challenge/ { root %s/challenge; try_files $uri =404; }\n", workspace)
	config.WriteString("location ~ /\\. { return 404; }\nlocation / { try_files $uri $uri/ =404; }\n")
	if site.Workload == "php" {
		fmt.Fprintf(&config, "index index.php index.html;\nlocation ~* \\.php$ {\ntry_files $uri =404;\ninclude /etc/nginx/fastcgi_params;\nfastcgi_param SCRIPT_FILENAME $document_root$fastcgi_script_name;\nfastcgi_param HTTP_PROXY '';\nfastcgi_pass unix:%s;\n}\n", host.fpmSocket(site.ID))
	} else {
		config.WriteString("index index.html;\nlocation ~* \\.php$ { return 404; }\n")
	}
	config.WriteString("}\n")
	return config.String()
}

func (host *runtimeHost) renderFPM(site siteState) string {
	if site.ID == "" || site.Removed || site.Workload != "php" {
		return ""
	}
	name := accountName(site.ID)
	return fmt.Sprintf("; owned by NovaPanel site %s\n[%s]\nuser = %s\ngroup = %s\nlisten = %s\nlisten.owner = www-data\nlisten.group = www-data\nlisten.mode = 0600\npm = ondemand\npm.max_children = 4\npm.process_idle_timeout = 10s\nrequest_terminate_timeout = 60s\nclear_env = yes\nsecurity.limit_extensions = .php\nphp_admin_flag[display_errors] = off\nphp_admin_value[open_basedir] = %s/releases\n", site.ID, name, name, name, host.fpmSocket(site.ID), host.workspace(site.ID))
}

type configChange struct{ path, before, after string }

func (change configChange) current() (string, error) {
	file, err := regular(change.path, 0)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 8193))
	if err != nil {
		return "", err
	}
	if len(data) == 0 || len(data) > 8192 {
		return "", control.ErrConflict
	}
	return string(data), nil
}

func (change configChange) set(forward bool) error {
	current, err := change.current()
	if err != nil {
		return err
	}
	if current != change.before && current != change.after {
		return fmt.Errorf("unmanaged configuration at %s: %w", change.path, control.ErrConflict)
	}
	want := change.before
	if forward {
		want = change.after
	}
	if current == want {
		return nil
	}
	if want == "" {
		return removeFile(change.path)
	}
	return atomicFile(change.path, 0644, func(file *os.File) error {
		_, err := file.WriteString(want)
		return err
	})
}

const (
	// Nginx resolves access_log formats while parsing the conf.d glob.
	panelConfigName       = "00-novapanel-starter-panel.conf"
	legacyPanelConfigName = "novapanel-starter-panel.conf"
)

// migratePanelConfig moves an exact, owned legacy config in one operation.
// Call only with the host lock held and after validating the Nginx directory.
func (host *runtimeHost) migratePanelConfig(dir string) error {
	old := configChange{path: filepath.Join(dir, legacyPanelConfigName)}
	content, err := old.current()
	if err != nil || content == "" {
		return err
	}
	if content != host.renderPanel() {
		return fmt.Errorf("unmanaged configuration at %s: %w", old.path, control.ErrConflict)
	}

	next := filepath.Join(dir, panelConfigName)
	if err := unix.Renameat2(unix.AT_FDCWD, old.path, unix.AT_FDCWD, next, unix.RENAME_NOREPLACE); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("both panel configuration paths exist: %w", control.ErrConflict)
		}
		return fmt.Errorf("move NovaPanel Nginx configuration: %w", err)
	}
	return syncDir(dir)
}

func (host *runtimeHost) configurePanel(ctx context.Context) error {
	change := configChange{path: filepath.Join(nginxDir, panelConfigName), after: host.renderPanel()}
	current, err := change.current()
	if err != nil {
		return err
	}
	if current == change.after && host.probe(ctx, "localhost", "novapanel-starter", true) {
		return nil
	}
	if err := change.set(true); err != nil {
		return err
	}
	if err := host.reloadNginx(ctx); err != nil {
		if current == "" {
			return errors.Join(err, change.set(false))
		}
		return err
	}
	if err := host.waitProbe(ctx, "localhost", "novapanel-starter", true); err != nil {
		if current == "" {
			recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			if rollbackErr := change.set(false); rollbackErr != nil {
				return errors.Join(err, rollbackErr)
			}
			return errors.Join(err, host.reloadNginx(recovery))
		}
		return err
	}
	return nil
}

func (host *runtimeHost) configChanges(change transition) (configChange, configChange) {
	basename := "novapanel-starter-" + change.After.ID + ".conf"
	nginx := configChange{filepath.Join(nginxDir, basename), host.renderNginx(change.Before), host.renderNginx(change.After)}
	fpm := configChange{filepath.Join(phpDir, basename), host.renderFPM(change.Before), host.renderFPM(change.After)}
	return nginx, fpm
}

func (host *runtimeHost) preflight(ctx context.Context, change transition) error {
	nginx, fpm := host.configChanges(change)
	for _, file := range []configChange{nginx, fpm} {
		current, err := file.current()
		if err != nil {
			return err
		}
		if current != file.before {
			return fmt.Errorf("configuration ownership or drift at %s: %w", file.path, control.ErrConflict)
		}
	}
	if fpm.before == "" && fpm.after != "" {
		if _, err := os.Lstat(host.fpmSocket(change.After.ID)); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("unexpected existing PHP socket: %w", control.ErrConflict)
		}
	}
	if change.Before.Domain != change.After.Domain && !host.probe(ctx, change.After.Domain, "novapanel-starter", true) {
		if !host.probe(ctx, "localhost", "novapanel-starter", true) {
			return control.ErrUnavailable
		}
		return fmt.Errorf("domain already matches another Nginx server: %w", control.ErrConflict)
	}
	return nil
}

func (host *runtimeHost) installConfigs(ctx context.Context, change transition, forward bool) error {
	nginx, fpm := host.configChanges(change)
	if err := fpm.set(forward); err != nil {
		return err
	}
	if err := nginx.set(forward); err != nil {
		return err
	}
	if err := run(ctx, phpBin, "-t"); err != nil {
		return err
	}
	if err := run(ctx, nginxBin, "-t"); err != nil {
		return err
	}
	want, prior := change.After, change.Before
	if !forward {
		want, prior = change.Before, change.After
	}
	if fpm.before != fpm.after && want.ID != "" && !want.Removed {
		if err := reloadFPM(ctx, host.fpmSocket(want.ID), true); err != nil {
			return err
		}
	}
	if err := run(ctx, nginxBin, "-s", "reload"); err != nil {
		return err
	}
	if want.ID != "" && !want.Removed {
		if err := host.waitProbe(ctx, want.Domain, probeValue(want), true); err != nil {
			return err
		}
		if want.Certificate != "" {
			if err := waitFor(ctx, func() bool { return host.httpsReady(ctx, want, forward) }); err != nil {
				return fmt.Errorf("Nginx is not serving the intended HTTPS certificate: %w", err)
			}
		}
	} else if prior.ID != "" && !prior.Removed {
		if err := host.waitProbe(ctx, prior.Domain, probeValue(prior), false); err != nil {
			return err
		}
		if fpm.before != fpm.after {
			if err := reloadFPM(ctx, host.fpmSocket(prior.ID), false); err != nil {
				return err
			}
		}
	}
	return nil
}

func (host *runtimeHost) reloadNginx(ctx context.Context) error {
	if err := run(ctx, nginxBin, "-t"); err != nil {
		return err
	}
	return run(ctx, nginxBin, "-s", "reload")
}

func reloadFPM(ctx context.Context, socket string, present bool) error {
	file, err := regular(phpPID, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	value, err := io.ReadAll(io.LimitReader(file, 32))
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(value)))
	if err != nil || pid <= 1 {
		return control.ErrConflict
	}
	pidfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return err
	}
	defer unix.Close(pidfd)
	process := fmt.Sprintf("/proc/%d", pid)
	exe, err := os.Readlink(process + "/exe")
	var processInfo unix.Stat_t
	if err != nil || exe != phpBin || unix.Stat(process, &processInfo) != nil || processInfo.Uid != 0 {
		return fmt.Errorf("PHP-FPM master PID mismatch: %w", control.ErrConflict)
	}
	if err := unix.PidfdSendSignal(pidfd, unix.SIGUSR2, nil, 0); err != nil {
		return err
	}
	return waitFor(ctx, func() bool {
		if !present {
			_, err := os.Lstat(socket)
			return errors.Is(err, os.ErrNotExist)
		}
		conn, err := net.DialTimeout("unix", socket, 250*time.Millisecond)
		if err == nil {
			conn.Close()
		}
		return err == nil
	})
}

func run(ctx context.Context, executable string, args ...string) error {
	command := exec.CommandContext(ctx, executable, args...)
	var output commandOutput
	command.Stdout, command.Stderr = &output, &output
	err := command.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("%s: %w: %s", executable, err, output.text.String())
	}
	if executable == nginxBin && strings.Contains(output.text.String(), "conflicting server name") {
		return fmt.Errorf("Nginx domain collision: %w", control.ErrConflict)
	}
	return nil
}

type commandOutput struct{ text bytes.Buffer }

func (output *commandOutput) Write(data []byte) (int, error) {
	limit := max(0, 8192-output.text.Len())
	output.text.Write(data[:min(len(data), limit)])
	return len(data), nil
}

func probeValue(site siteState) string { return site.ID + ":" + site.Release + ":" + site.Certificate }

func (host *runtimeHost) endpoint(ssl bool) string {
	address, port, _ := net.SplitHostPort(host.PublicAddress)
	if address == "" || address == "0.0.0.0" {
		address = "127.0.0.1"
	} else if address == "::" {
		address = "::1"
	}
	if ssl {
		port = "443"
	}
	return net.JoinHostPort(address, port)
}

func waitFor(ctx context.Context, ready func() bool) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		if ready() {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("daemon reload not observed: %v", ctx.Err())
		case <-ticker.C:
		}
	}
}

func (host *runtimeHost) waitProbe(ctx context.Context, domain, value string, present bool) error {
	return waitFor(ctx, func() bool { return host.probe(ctx, domain, value, present) })
}

func (host *runtimeHost) probe(ctx context.Context, domain, value string, present bool) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host.endpoint(false)+controlPath, nil)
	if err != nil {
		return false
	}
	req.Host = domain
	transport := &http.Transport{DisableKeepAlives: true}
	client := &http.Client{Transport: transport, Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 256))
	return err == nil && (response.StatusCode == http.StatusOK && string(data) == value) == present
}
