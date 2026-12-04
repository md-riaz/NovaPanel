package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"

	"github.com/md-riaz/NovaPanel/next/internal/bootstrap"
	laravel "go.laravel.com"
)

func main() {
	// Use the native console for route inspection, key generation and other
	// framework commands. Preview is enabled only by the server flags below.
	if len(os.Args) > 1 && (os.Args[1] == "route:list" || os.Args[1] == "key:generate") {
		laravel.Run(bootstrap.Options(false))
		return
	}

	address := flag.String("listen", "127.0.0.1:8183", "HTTP listen address")
	preview := flag.Bool("preview", false, "enable the loopback-only development preview")
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatal("expected flags, route:list, or key:generate")
	}
	if err := serve(*address, *preview); err != nil {
		log.Fatal(err)
	}
}

func serve(address string, preview bool) error {
	if preview {
		if !bootstrap.PreviewAvailable {
			return fmt.Errorf("preview requires a build with -tags preview")
		}
		host, _, err := net.SplitHostPort(address)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return fmt.Errorf("preview requires a loopback IP listen address")
		}
	}
	app, err := laravel.New(bootstrap.Options(preview))
	if err != nil {
		return err
	}
	defer app.Close()
	if app.Config().App.Key == "" {
		return fmt.Errorf("APP_KEY is required for encrypted browser sessions")
	}
	return app.Serve(context.Background(), address)
}
