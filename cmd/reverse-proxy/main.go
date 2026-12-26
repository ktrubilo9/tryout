// Command reverse-proxy accepts client requests and forwards them.
// It loads one configuration file, then stops the proxy on interrupt or SIGTERM.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ktrubilo9/tryout/internal/config"
	"github.com/ktrubilo9/tryout/internal/proxy"
	"github.com/ktrubilo9/tryout/internal/version"
)

const shutdownTimeout = 10 * time.Second

type server interface {
	Start() error
	Stop(ctx context.Context) error
}

func main() {
	if version.PrintIfRequested(os.Args[1:], os.Stdout) {
		return
	}
	if args, ok := checkConfigArgs(os.Args[1:]); ok {
		os.Exit(runCheckConfig(args, os.Stdout, os.Stderr))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, proxy.NewProxy(os.Getenv("CONFIG_PATH"))); err != nil {
		log.Fatal("Proxy error: ", err)
	}
}

// checkConfigArgs reports whether args ask to check a configuration file, in
// the forms "-check-config path", "-check-config=path" and their "--" spellings.
// It returns the arguments that follow the flag, which runCheckConfig checks.
func checkConfigArgs(args []string) ([]string, bool) {
	if len(args) == 0 {
		return nil, false
	}
	if args[0] == "-check-config" || args[0] == "--check-config" {
		return args[1:], true
	}
	for _, prefix := range []string{"-check-config=", "--check-config="} {
		if path, ok := strings.CutPrefix(args[0], prefix); ok {
			return append([]string{path}, args[1:]...), true
		}
	}
	return nil, false
}

// runCheckConfig validates one file and returns a process status. It does not
// open a port. 0 means the file is valid, 1 means it is not, and 2 means the
// command itself was used wrong.
func runCheckConfig(args []string, out, errOut io.Writer) int {
	if len(args) != 1 || args[0] == "" {
		_, _ = fmt.Fprintln(errOut, "usage: reverse-proxy -check-config path/to/config.json")
		return 2
	}
	err := config.CheckConfig(args[0])
	if err == nil {
		_, _ = fmt.Fprintln(out, "configuration is valid")
		return 0
	}
	_, _ = fmt.Fprintln(errOut, err.Error())
	return 1
}

// run serves until ctx is canceled. Start returns as soon as a shutdown begins,
// so run also waits for Stop: exiting earlier would cut off requests in progress
// and lose queued log entries.
func run(ctx context.Context, srv server) error {
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		log.Println("Shutting down proxy...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := srv.Stop(shutdownCtx); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("Shutdown error: %v", err)
		}
	}()

	if err := srv.Start(); err != nil {
		return err
	}
	<-stopped
	return nil
}
