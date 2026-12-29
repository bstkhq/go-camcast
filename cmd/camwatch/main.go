// Command camwatch watches a channel with package client and prints, each second, how many
// pictures were ready to paint and how long each took since the camera gave it. The delay
// is right only if both computers' clocks agree.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"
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
	names := strings.Join(slices.Sorted(maps.Keys(transports)), "|")
	by := flags.String("transport", "tcp", "how pictures travel: "+names)
	last := flags.Duration("for", 24*time.Hour, "stop after this long")
	if err := flags.Parse(args); err != nil {
		return err
	}
	transport, ok := transports[*by]
	if !ok || *last <= 0 || flags.NArg() != 1 {
		return fmt.Errorf("usage: camwatch [-transport %s] [-for 60s] rtsp://host:8554/camera/channel", names)
	}
	c, err := client.Open(flags.Arg(0), client.Options{Transport: transport})
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(ctx, *last)
	defer cancel()
	return measure(ctx, c, out)
}

// channel is what camwatch needs of a client.
type channel interface {
	Latest() (client.Picture, bool)
	Stats() client.Stats
	Close()
}

// measure watches a channel until ctx ends, and prints what it saw.
func measure(ctx context.Context, c channel, out io.Writer) error {
	seen, err := watch(ctx, c, out)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%+v\n%s", seen.stats, seen.total())
	return err
}

// unread is how many lines may wait for who reads them. One that stops for longer misses some.
const unread = 60

// watch looks for a new picture each millisecond, as a program that paints would, and
// prints a line each second. Whoever reads the lines may stop for a while: that says nothing
// of the channel, so they are written apart. It closes the client when the time ends.
func watch(ctx context.Context, c channel, out io.Writer) (*summary, error) {
	look, second := time.NewTicker(time.Millisecond), time.NewTicker(time.Second)
	defer look.Stop()
	defer second.Stop()
	lines, written := make(chan string, unread), make(chan error, 1)
	go func() { written <- write(out, lines) }()
	var seen summary
	for {
		select {
		case <-ctx.Done():
			// Before the wait for who reads the lines.
			seen.stats = c.Stats()
			c.Close()
			close(lines)
			return &seen, <-written
		case err := <-written:
			return nil, err
		case <-second.C:
			select {
			case lines <- seen.second():
			default:
			}
		case <-look.C:
			if p, ok := c.Latest(); ok {
				seen.add(p)
			}
		}
	}
}

// write writes each line until there are no more, or one cannot be written.
func write(out io.Writer, lines <-chan string) error {
	for line := range lines {
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	return nil
}
