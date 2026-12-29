// Command camwatch watches a channel with package client and prints, each second, how many
// pictures were ready to paint and how long each took since the camera gave it. The delay
// is right only if both computers' clocks agree.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/bstkhq/go-camcast/client"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "camwatch:", err)
		os.Exit(1)
	}
}

var transports = map[string]client.Transport{"tcp": client.TCP, "udp": client.UDP, "multicast": client.Multicast}

// run watches as the arguments say until ctx or the time they give ends, and then prints a
// summary.
func run(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("camwatch", flag.ContinueOnError)
	by := flags.String("transport", "tcp", "how pictures travel: tcp, udp or multicast")
	last := flags.Duration("for", 24*time.Hour, "stop after this long")
	if err := flags.Parse(args); err != nil {
		return err
	}
	transport, ok := transports[*by]
	if !ok || *last <= 0 || flags.NArg() != 1 {
		return errors.New("usage: camwatch [-transport tcp|udp|multicast] [-for 60s] rtsp://host:8554/camera/channel")
	}
	c, err := client.Open(flags.Arg(0), client.Options{Transport: transport})
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(ctx, *last)
	defer cancel()
	seen, err := watch(ctx, c, out)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%+v\n%s", c.Stats(), seen.total())
	return err
}

// watch looks for a new picture each millisecond, as a program that paints would, and
// prints a line each second.
func watch(ctx context.Context, c *client.Client, out io.Writer) (*summary, error) {
	look, second := time.NewTicker(time.Millisecond), time.NewTicker(time.Second)
	defer look.Stop()
	defer second.Stop()
	var seen summary
	for {
		select {
		case <-ctx.Done():
			return &seen, nil
		case <-second.C:
			if _, err := fmt.Fprintln(out, seen.second()); err != nil {
				return nil, err
			}
		case <-look.C:
			if p, ok := c.Latest(); ok {
				seen.add(p)
			}
		}
	}
}
