package server

import (
	"os"
	"path/filepath"
	"runtime"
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

const compressed = usual + `
      vlc: {format: h264, bitrate: 7M}
      recorder: {format: h265, size: 1280x720, fps: 15, bitrate: 800k, encoder: cpu}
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

func TestABitrateIsTheSameInAnyUnit(t *testing.T) {
	for text, want := range map[string]Bitrate{"1001": 1001, "1.001k": 1001, "1000001": 1000001, "1.000001M": 1000001, "7M": 7000000, "800k": 800000} {
		var got Bitrate
		if err := got.UnmarshalText([]byte(text)); err != nil || got != want {
			t.Errorf("%s is %d, want %d, with %v", text, got, want, err)
		}
	}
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

func TestACompressedChannelIsAsTheCameraUnlessSaid(t *testing.T) {
	c, err := read(t, compressed)
	if err != nil {
		t.Fatal(err)
	}
	channels := c.Cameras["room"].Channels
	for name, want := range map[string]Channel{
		"original": {Format: "jpeg"},
		"vlc":      {"h264", Size{1920, 1080}, 30, 7_000_000, "auto"},
		"recorder": {"h265", Size{1280, 720}, 15, 800_000, "cpu"},
	} {
		if got := channels[name]; got != want {
			t.Errorf("%s = %+v, want %+v", name, got, want)
		}
	}
}

func TestCompressedChannelsThatCannotWorkAreRefused(t *testing.T) {
	for name, c := range map[string]struct{ old, new, want string }{
		"jpeg resized":       {"format: jpeg", "format: jpeg, size: 640x480", "no other setting"},
		"faster than camera": {"fps: 15", "fps: 60", "camera gives 30"},
		"no speed":           {"fps: 15", "fps: -1", "-1 fps"},
		"bad bitrate":        {"7M", "fast", "bitrate"},
		"endless bitrate":    {"7M", "infM", "bitrate"},
		"no number":          {"7M", "nan", "bitrate"},
		"huge bitrate":       {"7M", "7000M", "bitrate"},
		"negative bitrate":   {"7M", "-7M", "bitrate"},
		"odd size":           {"1280x720", "1281x720", "even"},
		"huge size":          {"1280x720", "8194x720", "8192"},
	} {
		if _, err := read(t, strings.Replace(compressed, c.old, c.new, 1)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want one about %q", name, err, c.want)
		}
	}
	// A program may write what a file cannot say.
	for _, c := range []Channel{{Format: "h264", Bitrate: -1}, {Format: "h264", Bitrate: 2_000_000_000}, {Format: "h264", Size: Size{0, 720}}} {
		if _, err := c.complete(Capture{"test:", Size{1280, 720}, 30}); err == nil {
			t.Errorf("%+v was taken", c)
		}
	}
}

func TestConfigRefusesWhatCannotWork(t *testing.T) {
	for name, c := range map[string]struct{ old, new, want string }{
		"every address":              {"127.0.0.1", "0.0.0.0", "every address"},
		"every IPv6 address":         {"127.0.0.1", "[::]", "every address"},
		"every IPv4 address as IPv6": {"127.0.0.1", "[::ffff:0.0.0.0]", "every address"},
		"every address of a zone":    {"127.0.0.1", "[::%lo]", "every address"},
		"a multicast address":        {"127.0.0.1", "239.1.1.1", "of this computer"},
		"no port":                    {"8554", "0", "not 0"},
		"no address":                 {"127.0.0.1", "", "IP address"},
		"unknown word":               {"listen", "lisen", "lisen"},
		"unknown format":             {"format: jpeg", "format: png", "png"},
		"bad size":                   {"1920x1080", "1920", "1920x1080"},
		"name with a slash":          {"original:", "a/b:", "letters"},
		"camera with none":           {"room:", "\"\":", "letters"},
		"no device":                  {"device: /dev/video0, ", "", "device"},
		"no rate":                    {", fps: 30", "", "fps"},
		"unknown transport":          {"cameras:", "transports: [smoke]\ncameras:", "smoke"},
		"odd UDP port":               {"cameras:", "udp_port: 8001\ncameras:", "even"},
		"UDP port too high":          {"cameras:", "udp_port: 70000\ncameras:", "65532"},
		"multicast alone":            {"cameras:", "transports: [multicast]\ncameras:", "go together"},
		"multicast to one":           {"cameras:", "transports: [multicast]\nmulticast: 192.168.1.0/24\ncameras:", "239.1.1.0/24"},
		"multicast to all":           {"cameras:", "transports: [multicast]\nmulticast: 239.1.1.0/0\ncameras:", "239.1.1.0/24"},
		"multicast to IPv6":          {"cameras:", "transports: [multicast]\nmulticast: ff02::/64\ncameras:", "239.1.1.0/24"},
		"multicast too small":        {"original: {format: jpeg}\n", "{a: {format: jpeg}, b: {format: jpeg}}\ntransports: [multicast]\nmulticast: 239.1.1.1/32\n", "1 addresses for 2 channels"},
		"a second document":          {"format: jpeg}\n", "format: jpeg}\n---\nunknown: true\n", "one YAML document"},
		"an absurd rate":             {"fps: 30", "fps: 1000000001", "1000 fps"},
		"an absurd size":             {"/dev/video0, size: 1920x1080", "\"test:\", size: 9223372036854775807x1080", "3840 pixels"},
		"no recording":               {"/dev/video0", "\"file:\"", "without its path"},
		"a size not of RTP":          {"1920x1080", "321x241", "multiples of 8"},
		"a size over RTP's":          {"1920x1080", "3840x2160", "2040"},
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

func TestAnyRangeWithRoomIsForMulticast(t *testing.T) {
	for _, to := range []string{"239.1.1.0/24", "239.1.1.1/32", "224.0.0.0/4"} {
		if _, err := read(t, strings.Replace(usual, "cameras:", "transports: [multicast]\nmulticast: "+to+"\ncameras:", 1)); err != nil {
			t.Errorf("%s: %v", to, err)
		}
	}
}

func TestTheCallersConfigurationIsItsOwn(t *testing.T) {
	mine := Config{Listen: "127.0.0.1:8554", Transports: []string{"tcp"}, Cameras: map[string]CameraConfig{"room": {Capture: Capture{"test:", Size{64, 48}, 30}}}}
	c, err := mine.complete()
	if err != nil {
		t.Fatal(err)
	}
	if mine.Transports[0] = "udp"; c.Transports[0] != "tcp" {
		t.Error("the server's transports changed with the caller's")
	}
}

func TestOnlyAFileThatNobodyElseReadsIsPrivate(t *testing.T) {
	for _, c := range []struct {
		platform string
		mode     os.FileMode
		want     string
	}{{"linux", 0o600, ""}, {"linux", 0o400, ""}, {"linux", 0o640, "600"}, {"darwin", 0o604, "600"}, {"windows", 0o600, "Windows"}} {
		if err := private(c.platform, c.mode); (err != nil) != (c.want != "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v on %s: error %v, want one about %q", c.mode, c.platform, err, c.want)
		}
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
		"two documents":  {"ana: secret\n---\neva: secret\n", 0o600, "one YAML document"},
	} {
		if runtime.GOOS == "windows" {
			c.want = "Windows"
		}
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
