// Command camcast shares webcams over RTSP, as its YAML file says.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/bstkhq/go-camcast/server"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "camcast:", err)
		os.Exit(1)
	}
}

// run shares the cameras of the file until ctx ends.
func run(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: camcast camcast.yml")
	}
	config, err := server.ReadConfig(args[0])
	if err != nil {
		return err
	}
	s, err := server.Open(config, nil)
	if err != nil {
		return err
	}
	defer s.Close()
	<-ctx.Done()
	return nil
}
