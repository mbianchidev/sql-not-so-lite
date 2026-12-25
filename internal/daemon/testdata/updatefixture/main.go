// Command updatefixture is the daemon with a local release server and a
// synthetic signature check, for testing real old-to-new updates.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/synctune-open/sql-not-so-lite/internal/config"
	"github.com/synctune-open/sql-not-so-lite/internal/daemon"
	"github.com/synctune-open/sql-not-so-lite/internal/server"
	"github.com/synctune-open/sql-not-so-lite/internal/update"
)

var broken string

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if os.Args[1] == "version" {
		fmt.Printf("sql-not-so-lite %s\n", server.Version)
		return nil
	}
	if broken != "" {
		return errors.New("synthetic startup failure")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	url := os.Getenv("FIXTURE_RELEASES")
	return daemon.Serve(cfg, &update.Source{
		APIURL: url + "/latest", DownloadURL: url, Client: http.DefaultClient,
		Verify: func(_ context.Context, version string, _, signature []byte) error {
			if string(signature) != "synthetic signature for "+version {
				return errors.New("synthetic signature mismatch")
			}
			return nil
		},
	})
}
