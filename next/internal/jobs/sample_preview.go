//go:build preview

package jobs

func previewJobs() []job {
	return []job{
		{
			ID: "job-atlas", SiteID: "atlas", Domain: "atlas.example",
			Operation: "Deploy site", Status: "Succeeded",
			Summary: "The deployment completed and the site passed its health check.",
		},
		{
			ID: "job-studio", SiteID: "studio", Domain: "studio.example",
			Operation: "Enable HTTPS", Status: "Failed",
			Summary:  "Domain verification failed because studio.example does not point to the server.",
			NextStep: "Open the site to review its DNS settings. Check the records at your DNS provider before requesting HTTPS again.",
		},
	}
}
