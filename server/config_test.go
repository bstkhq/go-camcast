package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const usual = `
listen: "127.0.0.1:8554"
cameras:
  room:
    capture: {device: /dev/video0, size: 1920x1080, fps: 30}
    channels:
      original: {format: jpeg}
`

func read(t *testing.T, text string) (Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "camcast.yml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := ReadConfig(path)
	if err != nil {
		return c, err
	}
	return c.complete()
}

func TestConfigFillsWhatIsNotSaid(t *testing.T) {
	c, err := read(t, usual)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := c.Cameras["room"].Capture, (Capture{"/dev/video0", Size{1920, 1080}, 30}); got != want {
		t.Errorf("capture = %+v, want %+v", got, want)
	}
	if strings.Join(c.Transports, " ") != "tcp udp" || c.UDPPort != 8000 || c.UsersFile != "" {
		t.Errorf("transports %v, UDP port %d and users %q, want tcp udp, 8000 and none", c.Transports, c.UDPPort, c.UsersFile)
	}
}

func TestConfigRefusesWhatCannotWork(t *testing.T) {
	for name, c := range map[string]struct{ old, new, want string }{
		"every address":      {"127.0.0.1", "0.0.0.0", "every address"},
		"every IPv6 address": {"127.0.0.1", "[::]", "every address"},
		"no address":         {"127.0.0.1", "", "IP address"},
		"unknown word":       {"listen", "lisen", "lisen"},
		"unknown format":     {"format: jpeg", "format: png", "png"},
		"bad size":           {"1920x1080", "1920", "1920x1080"},
		"name with a slash":  {"original:", "a/b:", "letters"},
		"camera with none":   {"room:", "\"\":", "letters"},
		"no device":          {"device: /dev/video0, ", "", "device"},
		"no rate":            {", fps: 30", "", "fps"},
		"unknown transport":  {"cameras:", "transports: [smoke]\ncameras:", "smoke"},
		"odd UDP port":       {"cameras:", "udp_port: 8001\ncameras:", "even"},
		"UDP port too high":  {"cameras:", "udp_port: 70000\ncameras:", "65532"},
		"multicast alone":    {"cameras:", "transports: [multicast]\ncameras:", "go together"},
		"multicast to one":   {"cameras:", "transports: [multicast]\nmulticast: 192.168.1.0/24\ncameras:", "239.1.1.0/24"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := read(t, strings.Replace(usual, c.old, c.new, 1)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want one about %q", err, c.want)
			}
		})
	}
	if _, err := Open(Config{Listen: "127.0.0.1:8554"}, nil); err == nil || !strings.Contains(err.Error(), "no cameras") {
		t.Errorf("without cameras: error %v", err)
	}
	if _, err := ReadConfig("/nowhere"); !os.IsNotExist(err) {
		t.Errorf("without a file: error %v", err)
	}
}

func TestUsersFileThatCannotBeTrustedIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		text string
		mode os.FileMode
		want string
	}{
		"others read it": {"ana: secret\n", 0o644, "600"},
		"nobody in it":   {"{}\n", 0o600, "no users"},
		"no password":    {"ana: \n", 0o600, "without a name or a password"},
		"not of users":   {"- ana\n", 0o600, "users.yml"},
	} {
		path := filepath.Join(t.TempDir(), "users.yml")
		if err := os.WriteFile(path, []byte(c.text), c.mode); err != nil {
			t.Fatal(err)
		}
		if _, err := readUsers(path); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want one about %q", name, err, c.want)
		}
	}
	if _, err := readUsers("/nowhere"); !os.IsNotExist(err) {
		t.Errorf("without the file: error %v", err)
	}
}
