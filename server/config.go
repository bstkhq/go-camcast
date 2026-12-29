package server

import (
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/bstkhq/go-camcast/internal/capture"
	"github.com/bstkhq/go-camcast/internal/jpegrtp"
)

// Config says which cameras to open, how to share them and where.
type Config struct {
	// Listen is the IP address and port of this computer to serve on. It is never every
	// address: 0.0.0.0 and :: are refused. So is port 0, as nobody would know which one it is.
	Listen string `yaml:"listen"`
	// Transports are how pictures may travel, of tcp, udp and multicast. None said means
	// tcp and udp.
	Transports []string `yaml:"transports"`
	// UDPPort is the even port udp pictures leave from. The next one is used too. Zero
	// means 8000.
	UDPPort int `yaml:"udp_port"`
	// Multicast is where multicast pictures go, as 239.1.1.0/24, an address for each
	// channel. Whoever is on the network gets them, users or not.
	Multicast string `yaml:"multicast"`
	// UsersFile is a YAML file of names and passwords that only its owner can read. With
	// none, no password is asked. Windows cannot have one: who reads a file is not known.
	UsersFile string `yaml:"users_file"`
	// Cameras are the cameras by name, the first part of their channels' addresses.
	Cameras map[string]CameraConfig `yaml:"cameras"`
}

// CameraConfig is a camera and its channels by name.
type CameraConfig struct {
	Capture  Capture            `yaml:"capture"`
	Channels map[string]Channel `yaml:"channels"`
}

// Capture is how a camera is opened. The camera must give JPEG in this mode.
type Capture struct {
	// Device is a path on Linux, better of /dev/v4l/by-id, a DirectShow name on Windows,
	// file: and the path of a recording of consecutive JPEGs, which plays in a loop, or
	// test: for a test picture that moves.
	Device string `yaml:"device"`
	Size   Size   `yaml:"size"`
	FPS    int    `yaml:"fps"`
}

func (c Capture) source() capture.Source {
	return capture.Source{Device: c.Device, Width: c.Size.Width, Height: c.Size.Height, FPS: c.FPS}
}

// Channel is one way to watch a camera.
type Channel struct {
	// Format is jpeg, the pictures as the camera gives them.
	Format string `yaml:"format"`
}

// Size is a picture's width and height, written 1920x1080.
type Size struct{ Width, Height int }

// UnmarshalText reads a size.
func (s *Size) UnmarshalText(text []byte) error {
	width, height, ok := strings.Cut(string(text), "x")
	var bad [2]error
	s.Width, bad[0] = strconv.Atoi(width)
	s.Height, bad[1] = strconv.Atoi(height)
	if !ok || errors.Join(bad[:]...) != nil || s.Width <= 0 || s.Height <= 0 {
		return fmt.Errorf("size %q, want one as 1920x1080", text)
	}
	return nil
}

// ReadConfig reads a configuration from a YAML file. It refuses words it does not know.
func ReadConfig(path string) (Config, error) {
	var c Config
	return c, readYAML(path, &c)
}

func readYAML(path string, into any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return decode(f, into)
}

// decode reads the file's only document.
func decode(f *os.File, into any) error {
	d := yaml.NewDecoder(f)
	d.KnownFields(true)
	if err := d.Decode(into); err != nil {
		return fmt.Errorf("%s: %w", f.Name(), err)
	}
	if err := d.Decode(new(yaml.Node)); err != io.EOF {
		return fmt.Errorf("%s: want one YAML document and nothing after it", f.Name())
	}
	return nil
}

const defaultUDPPort = 8000

var transports = []string{"tcp", "udp", "multicast"}

// complete fills what the configuration leaves unsaid and refuses what cannot work.
func (c Config) complete() (Config, error) {
	// The caller may change its own while the server runs.
	c.Transports = slices.Clone(c.Transports)
	if len(c.Transports) == 0 {
		c.Transports = []string{"tcp", "udp"}
	}
	if c.UDPPort == 0 {
		c.UDPPort = defaultUDPPort
	}
	if err := errors.Join(checkListen(c.Listen), c.checkTransports()); err != nil {
		return c, err
	}
	if len(c.Cameras) == 0 {
		return c, errors.New("no cameras")
	}
	for name, camera := range c.Cameras {
		if err := errors.Join(checkName(name), camera.check()); err != nil {
			return c, fmt.Errorf("camera %q: %w", name, err)
		}
	}
	return c, nil
}

func checkListen(listen string) error {
	at, err := netip.ParseAddrPort(listen)
	if err != nil {
		return fmt.Errorf("listen %q, want this computer's IP address and a port", listen)
	}
	// An IPv4 address written as IPv6, or one with a zone, may be every address too.
	addr := at.Addr().Unmap().WithZone("")
	if addr.IsUnspecified() {
		return fmt.Errorf("listen %q is every address, want one", listen)
	}
	if addr.IsMulticast() || at.Port() == 0 {
		return fmt.Errorf("listen %q, want an address of this computer and a port that is not 0", listen)
	}
	return nil
}

func (c Config) checkTransports() error {
	for _, t := range c.Transports {
		if !slices.Contains(transports, t) {
			return fmt.Errorf("transport %q, want of %v", t, transports)
		}
	}
	// Multicast uses the two ports after the first two.
	if c.UDPPort%2 != 0 || c.UDPPort < 0 || c.UDPPort > 65532 {
		return fmt.Errorf("udp_port %d, want an even one up to 65532", c.UDPPort)
	}
	if slices.Contains(c.Transports, "multicast") != (c.Multicast != "") {
		return errors.New("the multicast transport and the multicast range go together")
	}
	return c.checkMulticast()
}

// checkMulticast refuses a range with addresses that are not multicast, and one with fewer
// than channels: two on the same address would reach their viewers mixed.
func (c Config) checkMulticast() error {
	if c.Multicast == "" {
		return nil
	}
	to, err := netip.ParsePrefix(c.Multicast)
	if err != nil || !to.Addr().Is4() || !to.Addr().IsMulticast() || to.Bits() < 4 {
		return fmt.Errorf("multicast %q, want a range as 239.1.1.0/24", c.Multicast)
	}
	channels := 0
	for _, camera := range c.Cameras {
		channels += len(camera.Channels)
	}
	if room := 1 << (32 - to.Bits()); channels > room {
		return fmt.Errorf("multicast %q has %d addresses for %d channels", c.Multicast, room, channels)
	}
	return nil
}

var validName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func checkName(name string) error {
	if !validName.MatchString(name) {
		return errors.New("a name goes in an address: letters, digits, - and _")
	}
	return nil
}

func (c CameraConfig) check() error {
	if err := c.Capture.source().Check(); err != nil {
		return err
	}
	for name, channel := range c.Channels {
		if err := errors.Join(checkName(name), channel.check(c.Capture.Size)); err != nil {
			return fmt.Errorf("channel %q: %w", name, err)
		}
	}
	return nil
}

func (c Channel) check(camera Size) error {
	if c.Format != "jpeg" {
		return fmt.Errorf("format %q, want jpeg", c.Format)
	}
	return jpegrtp.CheckSize(camera.Width, camera.Height)
}
