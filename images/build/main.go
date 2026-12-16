// Command build builds the embedded den images through the Docker API.
// It is a local tool: the runner builds only when a user prepares an image.
//
//	go run ./images/build            # desktop and shell
//	go run ./images/build shell -v   # one kind, print build output
//	go run ./images/build -version   # print the image version and exit
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/backend/docker"
	"github.com/mburakdonmez/knoll/internal/runner"
)

func main() {
	verbose := flag.Bool("v", false, "print build output")
	version := flag.Bool("version", false, "print the image version and exit")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: build [-v] [-version] [desktop|shell ...]\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *version {
		fmt.Println(images.Version)
		return
	}
	kinds := flag.Args()
	if len(kinds) == 0 {
		kinds = images.Kinds()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	be, err := docker.New("")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer be.Close()
	fmt.Fprintf(os.Stderr, "engine: %s\n", be.Host())
	for _, kind := range kinds {
		start := time.Now()
		var progress func(backend.ImageProgress)
		if *verbose {
			progress = func(p backend.ImageProgress) {
				if p.ID == "" {
					fmt.Fprintln(os.Stderr, p.Status)
				}
			}
		}
		if err := runner.BuildImage(ctx, be, kind, progress); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "%s ready in %s\n", images.Tag(kind), time.Since(start).Round(time.Second))
		fmt.Println(images.Tag(kind))
	}
}
