package capture

import (
	"bytes"
	"context"
	"errors"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bstkhq/go-ffmpeg-ffi"
	"github.com/bstkhq/go-ffmpeg-ffi/avdevice"
	"github.com/bstkhq/go-ffmpeg-ffi/avutil"
)

func TestARecordingPlaysInALoopAtItsRate(t *testing.T) {
	path, pictures := stream(t, 2)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var got [][]byte
	start := time.Now()
	err := Source{Device: "file:" + path, Width: 64, Height: 48, FPS: 50}.Run(ctx, func(jpeg []byte, _ time.Time) {
		got = append(got, bytes.Clone(jpeg))
		clear(jpeg) // It is ours, and the next round must not notice.
		if len(got) == 5 {
			cancel()
		}
	})
	if err != context.Canceled {
		t.Fatalf("ended with %v", err)
	}
	for i, jpeg := range got {
		if !bytes.Equal(jpeg, pictures[i%2]) {
			t.Errorf("picture %d is not the recording's", i)
		}
	}
	if took := time.Since(start); took < 80*time.Millisecond {
		t.Errorf("five pictures at 50 a second in %v", took)
	}
}

func TestARecordingThatIsCutSaysSo(t *testing.T) {
	path, _ := stream(t, 2)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, info.Size()-10); err != nil {
		t.Fatal(err)
	}
	err = Source{Device: "file:" + path, Width: 64, Height: 48, FPS: 30}.Run(t.Context(), func([]byte, time.Time) {})
	if err == nil || !strings.Contains(err.Error(), "picture 2: JPEG cut") {
		t.Errorf("error %v, want that the second picture is cut", err)
	}
}

func TestASourceThatCannotWorkIsRefused(t *testing.T) {
	for _, c := range []struct {
		source Source
		want   string
	}{
		{Source{"test:", 0, 48, 30}, "cannot give 0x48"},
		{Source{"test:", 64, -1, 30}, "cannot give 64x-1"},
		{Source{"test:", 64, 48, 0}, "at 0 fps"},
		{Source{"file:/nowhere", 64, 48, -30}, "at -30 fps"},
		{Source{"file:/nowhere", 64, 48, 1000000001}, "1000 fps"},
		{Source{"/dev/nowhere", 65536, 48, 30}, "65535 pixels"},
		{Source{"test:", math.MaxInt, 48, 30}, "3840 pixels"},
		{Source{"test:", 64, 48, 121}, "120 fps"},
		{Source{"file:", 64, 48, 30}, "without its path"},
		{Source{"", 64, 48, 30}, "no device"},
	} {
		if err := c.source.Run(t.Context(), func([]byte, time.Time) {}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: error %v, want one about %q", c.source, err, c.want)
		}
	}
}

func TestARecordingThatIsNoFileIsRefusedAtOnce(t *testing.T) {
	err := Source{Device: "file:" + t.TempDir(), Width: 64, Height: 48, FPS: 30}.Run(t.Context(), func([]byte, time.Time) {})
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("a directory: error %v, want that it is not a regular file", err)
	}
}

func TestATestPictureThatNobodyWantsIsNotDrawn(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	start := time.Now()
	err := Source{Device: "test:", Width: 3840, Height: 2160, FPS: 120}.Run(ctx, func([]byte, time.Time) {})
	if err != context.Canceled || time.Since(start) > time.Second {
		t.Errorf("%v after %v, want at once that it was cancelled", err, time.Since(start))
	}
}

func TestAFileWithoutPicturesSaysSo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "camera.mjpg")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := Source{Device: "file:" + path, Width: 1, Height: 1, FPS: 30}.Run(t.Context(), func([]byte, time.Time) {})
	if err == nil || !strings.Contains(err.Error(), "no JPEG") {
		t.Errorf("error %v, want that the file has no JPEG", err)
	}
}

func TestAMissingCameraSaysSo(t *testing.T) {
	err := Source{Device: "file:/nowhere", Width: 1, Height: 1, FPS: 30}.Run(t.Context(), func([]byte, time.Time) {})
	if !os.IsNotExist(err) {
		t.Errorf("error %v, want that it does not exist", err)
	}
}

// needFFmpeg skips a test where FFmpeg's libraries are missing, but never in CI.
func needFFmpeg(t *testing.T, load func() error) {
	t.Helper()
	if err := load(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("needs FFmpeg's libraries:", err)
	}
}

// stream is a file of pictures of 64x48, which FFmpeg reads as it reads a webcam.
func stream(t *testing.T, n int) (path string, pictures [][]byte) {
	t.Helper()
	pictures, err := pattern(t.Context(), 64, 48, 30)
	if err != nil {
		t.Fatal(err)
	}
	pictures = pictures[:n]
	path = filepath.Join(t.TempDir(), "camera.mjpg")
	if err := os.WriteFile(path, slices.Concat(pictures...), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, pictures
}

// mode is the one of the pictures of stream.
var mode = Source{Device: "webcam", Width: 64, Height: 48, FPS: 30}

func TestFFmpegGivesEachPictureUntouchedUntilTheCameraIsLost(t *testing.T) {
	needFFmpeg(t, ffmpeg.Init)
	path, pictures := stream(t, 5)
	var got [][]byte
	err := mode.film(t.Context(), "mjpeg", path, map[string]string{"framerate": "30"}, func(jpeg []byte, captured time.Time) {
		got = append(got, jpeg)
		if age := time.Since(captured); age < 0 || age > time.Second {
			t.Errorf("picture %d captured %v ago", len(got), age)
		}
	})
	if !avutil.IsEOF(err) {
		t.Errorf("ended with %v, want the end of the file", err)
	}
	if !slices.EqualFunc(got, pictures, bytes.Equal) {
		t.Errorf("%d pictures that are not the camera's %d", len(got), len(pictures))
	}
}

func TestACameraIsLetGoWhenNobodyWantsIt(t *testing.T) {
	needFFmpeg(t, ffmpeg.Init)
	path, _ := stream(t, 5)
	ctx, cancel := context.WithCancel(t.Context())
	count := 0
	err := mode.film(ctx, "mjpeg", path, map[string]string{"framerate": "30"}, func([]byte, time.Time) {
		if count++; count == 2 {
			cancel()
		}
	})
	if err != context.Canceled || count != 2 {
		t.Errorf("%d pictures and %v, want 2 and that it was cancelled", count, err)
	}
}

func TestAWebcamThatIsNotThereSaysWhichAndWhatWasAsked(t *testing.T) {
	needFFmpeg(t, avdevice.RegisterAll)
	err := Source{Device: "/dev/nowhere", Width: 640, Height: 480, FPS: 30}.Run(t.Context(), func([]byte, time.Time) {})
	if err == nil || !strings.Contains(err.Error(), "/dev/nowhere") || !strings.Contains(err.Error(), "JPEG of 640x480 at 30 fps") {
		t.Errorf("error %v, want one with the camera and the mode", err)
	}
	var cause *avutil.Error
	if !errors.As(err, &cause) {
		t.Errorf("error %v hides FFmpeg's", err)
	}
}

func TestACameraThatCannotBeUsedSaysWhy(t *testing.T) {
	needFFmpeg(t, ffmpeg.Init)
	path, _ := stream(t, 5)
	for name, c := range map[string]struct {
		format, device string
		options        map[string]string
		want           string
	}{
		"raw video":      {"rawvideo", path, map[string]string{"video_size": "64x48", "pixel_format": "gray", "framerate": "30"}, "without JPEG"},
		"another rate":   {"mjpeg", path, map[string]string{"framerate": "15"}, "it gives 15 fps, and not 64x48 at 30 fps"},
		"missing":        {"mjpeg", "/nowhere", nil, "JPEG of 64x48 at 30 fps: "},
		"unknown system": {"nothing", path, nil, "no nothing input"},
	} {
		err := mode.film(t.Context(), c.format, c.device, c.options, func([]byte, time.Time) {})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want one about %q", name, err, c.want)
		}
	}
}

func TestOnlyTheModeThatWasAskedForIsAccepted(t *testing.T) {
	for _, c := range []struct {
		fps, width, height, frames, seconds int
		ok                                  bool
	}{
		{30, 1280, 720, 30, 1, true},
		{30, 1280, 720, 30000, 1001, true}, // Many cameras say 30 and give 29.97.
		{60, 1280, 720, 60000, 1001, true},
		{30, 1280, 720, 10000000, 333333, true}, // DirectShow counts in units of 100 ns.
		{30, 1280, 720, 0, 0, true},             // Not known.
		{1, 1280, 720, 1, 1, true},
		{30, 640, 480, 30, 1, false},
		{30, 1280, 960, 30, 1, false},
		{30, 1280, 720, 15, 1, false},
		{30, 1280, 720, 60, 1, false},
		{29, 1280, 720, 30000, 1001, false},
		{1, 1280, 720, 1, 2, false},
		{1, 1280, 720, 1, 5, false},
		{1, 1280, 720, 3, 2, false},
	} {
		s := Source{Width: 1280, Height: 720, FPS: c.fps}
		if err := s.accept(c.width, c.height, c.frames, c.seconds); (err == nil) != c.ok {
			t.Errorf("%dx%d at %d/%d for %d fps: %v", c.width, c.height, c.frames, c.seconds, c.fps, err)
		}
	}
}

func TestASilentCameraIsGivenUp(t *testing.T) {
	again := &avutil.Error{Code: avutil.AVERROR_EAGAIN}
	err := await(t.Context(), 20*time.Millisecond, func() error { return again })
	if err == nil || !strings.Contains(err.Error(), "stopped giving pictures") {
		t.Errorf("error %v, want that the camera stopped", err)
	}
	reads := 0
	err = await(t.Context(), 10*time.Second, func() error {
		if reads++; reads < 3 {
			return again
		}
		return nil
	})
	if err != nil || reads != 3 {
		t.Errorf("%v after %d reads, want the picture of the third", err, reads)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := await(ctx, 10*time.Second, func() error { return again }); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v, want that it was cancelled", err)
	}
}

func TestEachPlatformOpensItsOwnWay(t *testing.T) {
	s := Source{Device: "Cam", Width: 1920, Height: 1080, FPS: 30}
	if format, device, options := s.input("windows"); format != "dshow" || device != "video=Cam" || options["video_size"] != "1920x1080" {
		t.Errorf("Windows opens %s %s %v", format, device, options)
	}
	if format, device, options := s.input("linux"); format != "v4l2" || device != "Cam" || options["input_format"] != "mjpeg" {
		t.Errorf("Linux opens %s %s %v", format, device, options)
	}
}

func TestMomentTakesTheDriversTimeOnlyIfItIsTheWallClocks(t *testing.T) {
	now := time.Now()
	for _, ago := range []time.Duration{20 * time.Millisecond, 1500 * time.Millisecond, time.Minute} {
		drivers := now.Add(-ago).Truncate(time.Microsecond)
		if got := moment(now, drivers.UnixMicro()); !got.Equal(drivers) {
			t.Errorf("moment = %v, want the driver's %v", got, drivers)
		}
	}
	for name, pts := range map[string]int64{"since boot": 5_000_000, "none": -1 << 63, "ahead": now.Add(time.Minute).UnixMicro()} {
		if got := moment(now, pts); !got.Equal(now) {
			t.Errorf("%s: moment = %v, want now", name, got)
		}
	}
}

func TestTheTestPictureMovesAndComesRound(t *testing.T) {
	for _, c := range []struct{ fps, round int }{{20, 20}, {1, steps}} {
		pictures, err := pattern(t.Context(), 64, 48, c.fps)
		if err != nil || len(pictures) != c.round {
			t.Errorf("at %d fps a round has %d pictures and %v, want %d", c.fps, len(pictures), err, c.round)
		}
	}
	const fps = 10
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var got [][]byte
	err := Source{Device: "test:", Width: 320, Height: 240, FPS: fps}.Run(ctx, func(jpeg []byte, _ time.Time) {
		if got = append(got, jpeg); len(got) == fps+1 {
			cancel()
		}
	})
	if err != context.Canceled {
		t.Fatalf("ended with %v", err)
	}
	for i, data := range got[:fps] {
		m, err := jpeg.Decode(bytes.NewReader(data))
		if err != nil || m.Bounds().Dx() != 320 || m.Bounds().Dy() != 240 {
			t.Fatalf("picture %d is not a JPEG of 320x240: %v", i, err)
		}
		if bytes.Equal(data, got[i+1]) {
			t.Errorf("picture %d is the same as the next one", i)
		}
	}
	if !bytes.Equal(got[0], got[fps]) {
		t.Error("the picture jumps where it begins again")
	}
}
