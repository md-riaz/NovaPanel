package jobs

import (
	"net"
	"regexp"
	"strings"

	"github.com/md-riaz/NovaPanel/next/internal/control"
)

var (
	idempotencyKey = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	stableID       = regexp.MustCompile(`^[0-9a-f]{32}$`)
	dnsLabel       = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	filePart       = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9._-]{0,79}$`)
)

func validIntent(intent control.Intent) bool {
	if !stableID.MatchString(intent.SiteID) && !(intent.Kind == control.CreateSite && intent.SiteID == "") {
		return false
	}
	if intent.Kind != control.CreateSite && intent.Workload != "" ||
		intent.Kind != control.PublishFile && len(intent.Content) != 0 ||
		intent.Kind != control.PublishFile && intent.Kind != control.ReadLogs && intent.Path != "" ||
		intent.Kind != control.CreateSite && intent.Kind != control.ChangeDomain && intent.Domain != "" ||
		intent.Kind != control.RestoreSite && intent.BackupID != "" {
		return false
	}
	switch intent.Kind {
	case control.CreateSite:
		if intent.Workload != "static" && intent.Workload != "php" {
			return false
		}
		fallthrough
	case control.ChangeDomain:
		if len(intent.Domain) > 253 || !strings.Contains(intent.Domain, ".") || net.ParseIP(intent.Domain) != nil {
			return false
		}
		for label := range strings.SplitSeq(intent.Domain, ".") {
			if !dnsLabel.MatchString(label) {
				return false
			}
		}
	case control.PublishFile:
		if len(intent.Content) > 1<<20 || len(intent.Path) > 240 {
			return false
		}
		for part := range strings.SplitSeq(intent.Path, "/") {
			if !filePart.MatchString(part) {
				return false
			}
		}
	case control.RestoreSite:
		return stableID.MatchString(intent.BackupID)
	case control.ReadLogs:
		return intent.Path == "" || intent.Path == "access" || intent.Path == "error"
	case control.RemoveSite, control.CheckDNS, control.IssueTLS, control.RenewTLS, control.BackupSite:
	default:
		return false
	}
	return true
}
