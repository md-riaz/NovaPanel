package hostruntime

import (
	"errors"
	"strings"
	"testing"

	"github.com/md-riaz/NovaPanel/next/internal/control"
)

func TestTypedIntentValidation(t *testing.T) {
	id := strings.Repeat("a", 32)
	for _, test := range []struct {
		name   string
		intent control.Intent
		valid  bool
	}{
		{"valid create", control.Intent{Kind: control.CreateSite, Domain: "php.example.test", Workload: "php"}, true},
		{"config injection", control.Intent{Kind: control.ChangeDomain, Domain: "x.example.test;include"}, false},
		{"valid publish", control.Intent{Kind: control.PublishFile, Path: "assets/proof.txt"}, true},
		{"traversal", control.Intent{Kind: control.PublishFile, Path: "a/../index.php"}, false},
		{"windows separator", control.Intent{Kind: control.PublishFile, Path: "a\\b.php"}, false},
		{"dotfile", control.Intent{Kind: control.PublishFile, Path: ".user.ini"}, false},
		{"mixed capability", control.Intent{Kind: control.ReadLogs, Path: "error", Domain: "x.test"}, false},
		{"invalid backup id", control.Intent{Kind: control.RestoreSite, BackupID: "../x"}, false},
		{"untyped command", control.Intent{Kind: "exec"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.intent.SiteID = id
			if err := (request{id, test.intent}).validate(); (err == nil) != test.valid {
				t.Fatalf("validate() = %v, wanted valid %v", err, test.valid)
			}
		})
	}
}

func TestFrameLimits(t *testing.T) {
	var value request
	for _, frame := range []string{`{"extra":true}`, `{} {}`, `{"intent":{"command":"ignored"}}`, strings.Repeat(" ", 65)} {
		if !errors.Is(decode(strings.NewReader(frame), 64, &value), control.ErrInvalid) {
			t.Fatalf("accepted malformed frame %q", frame)
		}
	}
}
