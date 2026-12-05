//go:build linux

package hostruntime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/md-riaz/NovaPanel/next/internal/control"
)

func TestPeerUIDAndDenial(t *testing.T) {
	addr := &net.UnixAddr{Net: "unix", Name: "@np-test-" + control.NewID()}
	listener, err := net.ListenUnix("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	peer, err := net.DialUnix("unix", nil, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { peer.Close() })
	conn, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if uid, err := peerUID(conn); err != nil || uid != os.Geteuid() {
		t.Fatalf("peer UID = %d, %v; wanted %d", uid, err, os.Geteuid())
	}
	host := runtimeHost{workerUID: os.Geteuid() + 1}
	host.handle(context.Background(), conn)
	if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("unauthorized peer was not disconnected: %v", err)
	}
}

func TestJournalBindsStableJobToOriginalIntent(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("owned journal requires root")
	}
	root, err := os.MkdirTemp("/run", "np-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	host := runtimeHost{Config: Config{Root: root}}
	site := siteState{ID: control.NewID(), Domain: "site.test", Workload: "static"}
	for _, dir := range []string{"state", "jobs", "content"} {
		if err := trustedDir(filepath.Join(root, dir), 0700, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := trustedDir(host.workspace(site.ID), 0700, true); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(host.workspace(site.ID), ".owner"), site.ID); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(host.siteFile(site.ID), site); err != nil {
		t.Fatal(err)
	}
	job := request{JobID: control.NewID(), Intent: control.Intent{SiteID: site.ID, Kind: control.CheckDNS}}
	result, err := host.apply(context.Background(), job)
	if err != nil || result.DNS != "unknown" {
		t.Fatalf("first result: %+v, %v", result, err)
	}
	site.Domain = "changed.test"
	if err := writeJSON(host.siteFile(site.ID), site); err != nil {
		t.Fatal(err)
	}
	replayed, err := host.apply(context.Background(), job)
	if err != nil || replayed != result {
		t.Fatalf("replayed result: %+v, %v", replayed, err)
	}
	job.Intent.Kind = control.RemoveSite
	if _, err := host.apply(context.Background(), job); !errors.Is(err, control.ErrConflict) {
		t.Fatalf("changed intent reused an existing job ID: %v", err)
	}
}

func TestRenderAndOwnConfigs(t *testing.T) {
	host := runtimeHost{Config: Config{Root: "/var/lib/novapanel/runtime", PublicAddress: "127.0.0.1:80"}}
	site := siteState{ID: strings.Repeat("a", 32), Domain: "site.test", Workload: "php", Release: strings.Repeat("b", 32)}
	nginx, fpm := host.configChanges(transition{After: site})
	if !strings.Contains(nginx.after, "disable_symlinks on;") || !strings.Contains(nginx.after, "fastcgi_pass unix:"+host.fpmSocket(site.ID)) ||
		!strings.Contains(fpm.after, "listen.mode = 0600") || !strings.Contains(fpm.after, "user = "+accountName(site.ID)) ||
		strings.Contains(fpm.after, "user = www-data") {
		t.Fatal("site rendering does not isolate the FPM pool")
	}
	site.Workload = "static"
	if strings.Contains(host.renderNginx(site), "fastcgi_pass") || host.renderFPM(site) != "" {
		t.Fatal("static workload can invoke FPM")
	}
	if os.Geteuid() != 0 {
		return
	}
	name := filepath.Join(t.TempDir(), "site.conf")
	change := configChange{name, "old\n", "new\n"}
	if err := os.WriteFile(name, []byte("old\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, forward := range []bool{true, false} {
		if err := change.set(forward); err != nil {
			t.Fatal(err)
		}
		got, err := change.current()
		if err != nil || (got == change.after) != forward {
			t.Fatalf("configuration switch = %q, %v", got, err)
		}
	}
	if err := os.WriteFile(name, []byte("unmanaged\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := change.set(true); !errors.Is(err, control.ErrConflict) {
		t.Fatalf("overwriting unmanaged file: %v", err)
	}
	if err := os.Symlink(name, name+".link"); err != nil {
		t.Fatal(err)
	}
	if _, err := (configChange{path: name + ".link"}).current(); err == nil {
		t.Fatal("opened unmanaged symlink")
	}
}

func TestArchiveRejectsCrossSiteAndUnsafeEntries(t *testing.T) {
	site := siteState{ID: strings.Repeat("a", 32), Domain: "site.test", Workload: "static"}
	for _, test := range []struct {
		name, entry, siteID string
		kind                byte
		valid               bool
	}{
		{"valid", "index.html", site.ID, tar.TypeReg, true},
		{"traversal", "../secret", site.ID, tar.TypeReg, false},
		{"symlink", "index.html", site.ID, tar.TypeSymlink, false},
		{"hard link", "index.html", site.ID, tar.TypeLink, false},
		{"cross-site", "index.html", strings.Repeat("b", 32), tar.TypeReg, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var data bytes.Buffer
			compressed := gzip.NewWriter(&data)
			archive := tar.NewWriter(compressed)
			meta, err := json.Marshal(backupMeta{test.siteID, site.Domain, site.Workload})
			if err != nil {
				t.Fatal(err)
			}
			if err := archive.WriteHeader(&tar.Header{Name: archiveMeta, Size: int64(len(meta)), Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
			if _, err := archive.Write(meta); err != nil {
				t.Fatal(err)
			}
			entry := tar.Header{Name: test.entry, Typeflag: test.kind}
			if test.kind == tar.TypeSymlink || test.kind == tar.TypeLink {
				entry.Linkname = "/etc/passwd"
			}
			if err := archive.WriteHeader(&entry); err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(archive.Close(), compressed.Close()); err != nil {
				t.Fatal(err)
			}
			dest := t.TempDir()
			if err := extractArchive(bytes.NewReader(data.Bytes()), dest, site); (err == nil) != test.valid {
				t.Fatalf("extractArchive() = %v, wanted valid %v", err, test.valid)
			}
			if test.valid {
				data.Bytes()[data.Len()-5] ^= 1
				if err := extractArchive(bytes.NewReader(data.Bytes()), "", site); err == nil {
					t.Fatal("accepted archive with corrupted gzip checksum")
				}
			}
		})
	}
}

func TestDNSAndSafeLogProjection(t *testing.T) {
	host := runtimeHost{}
	if got := host.checkDNS(context.Background(), "site.test"); got.DNS != "unknown" || !strings.Contains(got.Message, "PANEL_PUBLIC_IP") {
		t.Fatalf("unconfigured DNS result: %+v", got)
	}
	ip := net.ParseIP("127.0.0.1")
	if got := addressOutcome([]net.IP{ip, net.ParseIP("::1")}, ip); got.DNS != "mismatch" {
		t.Fatalf("accepted mixed DNS answers: %+v", got)
	}
	if got := redactLog("access", "2026-12-04T10:00:00+00:00 GET 200 /assets/proof.txt?credential=sentinel"); !strings.Contains(got, "/assets/proof.txt") || strings.Contains(got, "sentinel") {
		t.Fatalf("unsafe access projection: %q", got)
	}
	if got := redactLog("error", "2026/12/04 10:00:00 [error] request: GET /path?token=sentinel, Authorization: Bearer sentinel"); !strings.Contains(got, "[error]") || strings.Contains(got, "sentinel") {
		t.Fatalf("unsafe error projection: %q", got)
	}
}

func TestFailedCreateReservationCanBeRetired(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("owned journal requires root")
	}
	host := runtimeHost{Config: Config{Root: t.TempDir()}}
	for _, dir := range []string{"state", "jobs", "content"} {
		if err := os.Mkdir(filepath.Join(host.Root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	id, job := control.NewID(), control.NewID()
	intent := request{JobID: job, Intent: control.Intent{Kind: control.RemoveSite, SiteID: id}}
	if _, err := host.apply(context.Background(), intent); err != nil {
		t.Fatal(err)
	}
	var retired siteState
	if err := readJSON(host.siteFile(id), maxReply, &retired); err != nil || !retired.Removed || retired.ID != id {
		t.Fatalf("missing retire marker: %+v, %v", retired, err)
	}
	created := request{JobID: control.NewID(), Intent: control.Intent{Kind: control.CreateSite, SiteID: id, Domain: "example.test", Workload: "static"}}
	if _, err := host.apply(context.Background(), created); !errors.Is(err, control.ErrConflict) {
		t.Fatalf("retired site ID could be reused: %v", err)
	}
}
