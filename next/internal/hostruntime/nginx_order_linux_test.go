//go:build linux

package hostruntime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/md-riaz/NovaPanel/next/internal/control"
)

func TestMigratePanelConfig(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("managed Nginx configuration files require root ownership")
	}
	host := &runtimeHost{Config: Config{PublicAddress: "127.0.0.1:80"}}
	for _, tc := range []struct {
		name, old, current string
		conflict           bool
	}{
		{name: "fresh"},
		{name: "migrate", old: host.renderPanel()},
		{name: "already migrated", current: host.renderPanel()},
		{name: "edited legacy", old: "# unmanaged\n", conflict: true},
		{name: "both paths", old: host.renderPanel(), current: host.renderPanel(), conflict: true},
		{name: "unmanaged destination", old: host.renderPanel(), current: "# unmanaged\n", conflict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			old, current := filepath.Join(dir, legacyPanelConfigName), filepath.Join(dir, panelConfigName)
			putNginxTestFile(t, old, tc.old)
			putNginxTestFile(t, current, tc.current)
			for range 2 {
				err := host.migratePanelConfig(dir)
				if (tc.conflict && !errors.Is(err, control.ErrConflict)) || (!tc.conflict && err != nil) {
					t.Fatalf("migration: %v", err)
				}
			}
			wantOld, wantCurrent := tc.old, tc.current
			if !tc.conflict && wantOld != "" {
				wantOld, wantCurrent = "", wantOld
			}
			for path, want := range map[string]string{old: wantOld, current: wantCurrent} {
				got, err := (configChange{path: path}).current()
				if err != nil || got != want {
					t.Fatalf("%s changed unexpectedly: %q, %v", path, got, err)
				}
			}
		})
	}
}

func TestNginxStaticConfigColdStart(t *testing.T) {
	binary := os.Getenv("NOVAPANEL_TEST_NGINX")
	if binary == "" || os.Geteuid() != 0 {
		t.Skip("set NOVAPANEL_TEST_NGINX to an absolute Nginx path in a disposable root test environment")
	}
	root := t.TempDir()
	for _, dir := range []string{"conf.d", "logs"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	tlsListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		listener.Close()
		t.Fatal(err)
	}
	tlsAddress := tlsListener.Addr().String()
	listener.Close()
	tlsListener.Close()
	host := &runtimeHost{Config: Config{Root: root, PublicAddress: address}}
	site := siteState{ID: strings.Repeat("a", 32), Domain: "starter.test", Workload: "static", Release: strings.Repeat("b", 32)}
	for _, dir := range []string{host.release(site), filepath.Join(host.workspace(site.ID), "logs")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	putNginxTestFile(t, filepath.Join(host.release(site), "index.html"), "starter-static")
	configDir := filepath.Join(root, "conf.d")
	putNginxTestFile(t, filepath.Join(root, "nginx.conf"),
		"user root root;\npid nginx.pid;\nerror_log stderr;\nevents {}\nhttp {\n"+
			"client_body_temp_path client_body_temp;\nproxy_temp_path proxy_temp;\n"+
			"fastcgi_temp_path fastcgi_temp;\nuwsgi_temp_path uwsgi_temp;\nscgi_temp_path scgi_temp;\n"+
			fmt.Sprintf("access_log off;\ninclude %s/*.conf;\n}\n", configDir))
	siteConf, _ := host.configChanges(transition{After: site})
	putNginxTestFile(t, filepath.Join(configDir, filepath.Base(siteConf.path)), siteConf.after)
	// Only remap the unused TLS listener to an ephemeral loopback port.
	panel := strings.Replace(host.renderPanel(), "127.0.0.1:443 ssl", tlsAddress+" ssl", 1)
	putNginxTestFile(t, filepath.Join(configDir, legacyPanelConfigName), host.renderPanel())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	args := []string{"-e", "stderr", "-p", root + "/", "-c", filepath.Join(root, "nginx.conf")}
	validate := func() ([]byte, error) {
		return exec.CommandContext(ctx, binary, append(args, "-t")...).CombinedOutput()
	}
	if out, err := validate(); err == nil || !strings.Contains(string(out), `unknown log format "novapanel_starter"`) {
		t.Fatalf("legacy parse did not reproduce the failure: %v\n%s", err, out)
	}
	if err := host.migratePanelConfig(configDir); err != nil {
		t.Fatal(err)
	}
	// Assert the move used the exact renderer output before substituting a test port.
	moved := filepath.Join(configDir, panelConfigName)
	if got, err := os.ReadFile(moved); err != nil || string(got) != host.renderPanel() {
		t.Fatalf("migrated config changed: %v", err)
	}
	putNginxTestFile(t, moved, panel)
	if out, err := validate(); err != nil {
		t.Fatalf("migrated config did not validate: %v\n%s", err, out)
	}
	// No executor process is running. Nginx reads only the persisted files.
	cmd := exec.CommandContext(ctx, binary, append(args, "-g", "daemon off; master_process off;")...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); cmd.Wait() }()
	client := &http.Client{Timeout: time.Second}
	err = waitFor(ctx, func() bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/?token=redaction-check", nil)
		if err != nil {
			return false
		}
		req.Host = site.Domain
		response, err := client.Do(req)
		if err != nil {
			return false
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		return err == nil && response.StatusCode == 200 && string(body) == "starter-static"
	})
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(filepath.Join(host.workspace(site.ID), "logs", "access.log"))
	if err != nil || !strings.Contains(string(log), " GET 200 /") || strings.Contains(string(log), "redaction-check") {
		t.Fatalf("site log missing or query not redacted: %q, %v", log, err)
	}
}

func putNginxTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if contents != "" {
		if err := os.WriteFile(path, []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
}
