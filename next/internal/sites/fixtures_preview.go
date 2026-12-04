//go:build preview

package sites

func previewSites() []site {
	return []site{
		{
			ID: "atlas", Domain: "atlas.example", Workload: "Static / HTML", Status: "Healthy",
			DNS: "Connected", TLS: "Active", LatestJob: "/jobs/job-atlas", LatestJobStatus: "Succeeded",
			NextStep: "Review the latest deployment before making changes.",
		},
		{
			ID: "studio", Domain: "studio.example", Workload: "PHP", Status: "Needs attention",
			DNS: "Awaiting DNS", TLS: "Waiting for DNS", LatestJob: "/jobs/job-studio", LatestJobStatus: "Failed",
			NextStep: "Check your DNS records before requesting HTTPS.",
		},
	}
}
