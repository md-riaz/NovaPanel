package integration

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dnsserver "github.com/miekg/dns"

	"novapanel/internal/agent"
	"novapanel/internal/audit"
	paneldns "novapanel/internal/dns"
	"novapanel/internal/id"
	"novapanel/internal/jobs"
	"novapanel/internal/rpc"
	"novapanel/internal/secret"
	"novapanel/internal/store"
	certs "novapanel/internal/tls"
)

func TestRealPebbleDNS01Wildcard(t *testing.T) {
	if os.Getenv("NOVAPANEL_PEBBLE_DNS01") != "1" {
		t.Skip("isolated Pebble DNS-01 lab only")
	}
	const challengeName = "_acme-challenge.demo.test."
	provider := &paneldns.Fake{TXT: map[string]map[string]bool{challengeName: {"unrelated-value": true}}}
	servePebbleDNS(t, provider)

	l, ap := newNginxLab(t)
	ctx := context.Background()
	st, err := store.Open(filepath.Join(l.root, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log, err := audit.Open(st, filepath.Join(l.root, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	a := agent.New()
	a.Store, a.Audit, a.Nginx = st, log, ap
	a.Secret, err = secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	a.Cfg.TLSDir = filepath.Join(l.root, "tls")
	a.Cfg.ACMEWebroot = filepath.Join(l.root, "webroot")
	a.Cfg.ACMEDirectoryStaging = "https://localhost:14000/dir"
	a.Cfg.ACMEUseStaging = true
	if err = os.MkdirAll(filepath.Join(a.Cfg.ACMEWebroot, "demo"), 0755); err != nil {
		t.Fatal(err)
	}
	a.ProbeDNS = func(context.Context, string, []string) (map[string]string, error) {
		return map[string]string{"demo.test": "fixture-zone"}, nil
	}
	a.DNSProvider = func(string, map[string]string) paneldns.Provider { return provider }

	sid, _ := id.New()
	did, _ := id.New()
	if _, err = st.CreateSite(ctx, store.Site{ID: sid, Name: "demo", Type: "static", Docroot: filepath.Join(l.root, "public")}, store.Domain{ID: did, FQDN: "demo.test"}); err != nil {
		t.Fatal(err)
	}
	if err = st.SetSiteStatus(ctx, sid, "active"); err != nil {
		t.Fatal(err)
	}
	s := rpc.NewServer(a)
	s.ConfigureJobs()
	caller := rpc.WithCaller(ctx, rpc.RootCaller(0))
	dispatch := func(verb string, args any) rpc.Reply {
		b, _ := json.Marshal(args)
		return s.Dispatch(caller, rpc.Request{Verb: verb, Args: b})
	}
	if reply := dispatch("integration.set", map[string]any{"kind": "cloudflare", "token": "local-fixture-token", "zones": []string{"demo.test"}}); !reply.OK {
		t.Fatalf("integration setup: %+v", reply)
	}
	workerctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- a.Jobs.Run(workerctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	reply := dispatch("ssl.issue", map[string]any{"site_id": sid, "staging": true, "wildcard": true})
	if !reply.OK {
		t.Fatalf("wildcard admission: %+v", reply)
	}
	enqueued := reply.Data.(jobs.EnqueueResult)
	deadline := time.Now().Add(90 * time.Second)
	var job jobs.Job
	for time.Now().Before(deadline) {
		job, err = st.GetJob(ctx, enqueued.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if job.State == "done" || job.State == "failed" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if job.State != "done" {
		t.Fatalf("wildcard issuance state=%s code=%s", job.State, job.Code)
	}
	if _, err = certs.Load(a.Cfg.TLSDir, "demo.test", []string{"demo.test", "*.demo.test"}, time.Now()); err != nil {
		t.Fatalf("installed wildcard certificate: %v", err)
	}
	txt, events := provider.SnapshotTXT()
	if len(txt) != 1 || len(txt[challengeName]) != 1 || !txt[challengeName]["unrelated-value"] {
		t.Fatalf("challenge cleanup changed a non-challenge TXT value")
	}
	presented, cleaned := map[string]bool{}, map[string]bool{}
	for _, event := range events {
		parts := strings.SplitN(event, ":", 3)
		if len(parts) != 3 || parts[1] != challengeName {
			continue
		}
		if parts[0] == "present" {
			presented[parts[2]] = true
		} else if parts[0] == "cleanup" {
			cleaned[parts[2]] = true
		}
	}
	if len(presented) != 2 || len(cleaned) != 2 {
		t.Fatalf("want two exact challenge presents and cleanups, got %d and %d", len(presented), len(cleaned))
	}
	for value := range presented {
		if !cleaned[value] {
			t.Fatal("cleanup did not remove the exact value it presented")
		}
	}
	t.Log("real Pebble validated wildcard and apex DNS-01 over UDP DNS; exact challenge values were cleaned and an unrelated TXT value remained")
}

func servePebbleDNS(t *testing.T, provider *paneldns.Fake) {
	t.Helper()
	packet, err := net.ListenPacket("udp", "127.0.0.1:53")
	if err != nil {
		t.Fatal(err)
	}
	mux := dnsserver.NewServeMux()
	mux.HandleFunc(".", func(w dnsserver.ResponseWriter, request *dnsserver.Msg) {
		response := new(dnsserver.Msg)
		response.SetReply(request)
		response.Authoritative = true
		txt, _ := provider.SnapshotTXT()
		for _, question := range request.Question {
			switch question.Qtype {
			case dnsserver.TypeA:
				if question.Name == "demo.test." || question.Name == "ns.demo.test." {
					response.Answer = append(response.Answer, &dnsserver.A{Hdr: dnsserver.RR_Header{Name: question.Name, Rrtype: dnsserver.TypeA, Class: dnsserver.ClassINET, Ttl: 1}, A: net.ParseIP("127.0.0.1")})
				}
			case dnsserver.TypeNS:
				if strings.HasSuffix(question.Name, "demo.test.") {
					response.Answer = append(response.Answer, &dnsserver.NS{Hdr: dnsserver.RR_Header{Name: "demo.test.", Rrtype: dnsserver.TypeNS, Class: dnsserver.ClassINET, Ttl: 1}, Ns: "ns.demo.test."})
				}
			case dnsserver.TypeSOA:
				if strings.HasSuffix(question.Name, "demo.test.") {
					response.Answer = append(response.Answer, &dnsserver.SOA{Hdr: dnsserver.RR_Header{Name: "demo.test.", Rrtype: dnsserver.TypeSOA, Class: dnsserver.ClassINET, Ttl: 1}, Ns: "ns.demo.test.", Mbox: "hostmaster.demo.test.", Serial: 1, Refresh: 60, Retry: 60, Expire: 60, Minttl: 1})
				}
			case dnsserver.TypeTXT:
				for value := range txt[question.Name] {
					response.Answer = append(response.Answer, &dnsserver.TXT{Hdr: dnsserver.RR_Header{Name: question.Name, Rrtype: dnsserver.TypeTXT, Class: dnsserver.ClassINET, Ttl: 1}, Txt: []string{value}})
				}
			}
		}
		_ = w.WriteMsg(response)
	})
	server := &dnsserver.Server{PacketConn: packet, Handler: mux}
	go func() {
		if err := server.ActivateAndServe(); err != nil && !strings.Contains(err.Error(), "closed") {
			t.Error(err)
		}
	}()
	t.Cleanup(func() { _ = server.Shutdown() })
}
