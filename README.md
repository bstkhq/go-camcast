# go-camcast [![Go Reference](https://pkg.go.dev/badge/github.com/bstkhq/go-camcast.svg)](https://pkg.go.dev/github.com/bstkhq/go-camcast)

Share one webcam over RTSP: watch it in VLC, on an NVR and in your Go programs at once, with
low latency.

An operating system gives a webcam to one program at a time. That program opens it with this
library and goes on using its pictures, while others watch the same camera over the network.

It does not record, and has no sound, motion detection or web player. It is no general media
server either: to take in streams, turn them into other protocols or record them, use
[MediaMTX](https://github.com/bluenviron/mediamtx).

**It is being built.** What is here shares a camera's own JPEGs and watches them. The
[issues](https://github.com/bstkhq/go-camcast/issues) say what comes next.

## Install

```sh
go get github.com/bstkhq/go-camcast
```

It needs Go 1.26 and, when it runs, FFmpeg's shared libraries, any version from 5.1 to 9:

- **Debian and Ubuntu**: `apt install ffmpeg`.
- **Windows**: a *shared* build, with its `bin` directory in `PATH`.
- **Elsewhere**: `LD_LIBRARY_PATH`, as [go-ffmpeg-ffi](https://github.com/bstkhq/go-ffmpeg-ffi)
  explains.

It is tested on Linux. It builds for Windows, where it has not been tried yet.

## Server

```go
cameras, err := server.Open(server.Config{
	Listen: "192.168.1.20:8554",
	Cameras: map[string]server.CameraConfig{"room": {
		Capture:  server.Capture{Device: "/dev/video0", Size: server.Size{Width: 1920, Height: 1080}, FPS: 30},
		Channels: map[string]server.Channel{"original": {Format: "jpeg"}},
	}},
}, slog.Default())
if err != nil {
	// ...
}
defer cameras.Close()

room := cameras.Camera("room")
frame, ok := room.Latest()                  // the newest JPEG, if it is of the last second
for frame := range room.Subscribe(ctx, 1) { // every JPEG, with the time it was captured
	// ...
}
```

It is watched at `rtsp://192.168.1.20:8554/room/original`. With no camera at hand, the device
`test:` is a test picture that moves.

The cameras do not depend on RTSP. With its port busy, a viewer stuck or nobody watching,
your program gets its pictures all the same, and what fails is tried again each second.

## Client

```go
camera, err := client.Open("rtsp://192.168.1.20:8554/room/original", client.Options{})
if err != nil {
	// ...
}
defer camera.Close()

if p, ok := camera.Latest(); ok && p.Number != last { // never waits
	last = p.Number
	paint(p.Image) // *image.RGBA
}
```

It watches this library's server or any RTSP camera, in JPEG, H.264 or H.265, and connects
again on its own. `Picture.Captured` is when the server's computer had the picture, by its
clock. It is zero until the server says what time that clock has. This library's server says
it as a connection begins; other cameras may take some seconds, or never do.

`Options.Transport` is TCP unless said. UDP drops a picture for each packet lost.

## Configuration

`server.ReadConfig` reads the same from a YAML file:

```yaml
listen: "192.168.1.20:8554"
cameras:
  room:
    capture: {device: /dev/v4l/by-id/usb-camera, size: 1920x1080, fps: 30}
    channels:
      original: {format: jpeg}
```

| Setting | Meaning |
| --- | --- |
| `listen` | This computer's IP address and a port. Every address, as `0.0.0.0` and `::`, is refused. |
| `transports` | Of `tcp`, `udp` and `multicast`. `[tcp, udp]` unless said. |
| `udp_port` | Even port that UDP pictures leave from; the next one is used too, and the two after them for multicast. 8000 unless said. |
| `multicast` | Range for multicast, as `239.1.1.0/24`, with an address for each channel. Everyone on the network gets the packets. |
| `users_file` | YAML file of `name: password`, mode 600. Not on Windows, where who can read a file is not checked. **Without it anyone who reaches the address can watch.** |
| `capture.device` | A V4L2 path on Linux or a DirectShow name on Windows, of a camera that gives JPEG in this mode. Also `file:` and a recording of consecutive JPEGs, or `test:` for a test picture of up to 3840 pixels a side and 120 fps. |
| `format` | `jpeg` is what the camera gives, untouched. |

The log says who watches, from which address, on which channel and until when.

`jpeg` has little delay and costs the server almost nothing, but takes 50 to 75 Mbit/s for
each viewer at 1080p30.

## Limits

- RTP carries JPEG of up to 2040 pixels a side, in multiples of 8, baseline, in 4:2:0 or
  4:2:2 and with the standard Huffman tables. A channel of another size is refused, and the
  log says so when a camera's pictures cannot travel for the rest.
- On Windows, a camera that offers raw video at the size and rate it is asked for, besides
  JPEG, may open as raw video. It is refused then, and the error says so. DirectShow picks the
  first mode that fits, and [go-ffmpeg-ffi](https://github.com/bstkhq/go-ffmpeg-ffi) cannot ask
  it for JPEG yet.
- A camera that leaves the last part of a picture unsent or cuts it, and says that nothing is
  missing, may make the client show it as FFmpeg mends it, as FFmpeg does not always tell: in
  H.264 it misses some cuts of a few bytes, and in H.265 one part cut of several. What the
  network loses is noticed.
- A camera that sends its pictures out of order (B-frames, as some IP cameras do) makes the
  client wait for one or two more before it has each. This library's server never does.
- In H.264 only an IDR picture is taken for a whole one. With a camera that seldom sends one, the
  client shows nothing until it comes, as a connection begins or after a loss.
- The video is not encrypted. Use a private network.
- A viewer over UDP that vanishes without a goodbye gets pictures for 20 s more. Over TCP it
  is noticed at once, or after 10 s if it hangs.
- A computer that stops for a moment sends the pictures that waited, and the delay comes back.
  One that is always too slow skips pictures, and adds no more delay.

## Test

```sh
go test -race ./...
```

No camera is needed. Tests that need FFmpeg's libraries skip without them.

## License

MIT, see [LICENSE](LICENSE). What it uses has licenses of its own:

| | License | |
| --- | --- | --- |
| [gortsplib](https://github.com/bluenviron/gortsplib), [mediacommon](https://github.com/bluenviron/mediacommon), [pion/rtp](https://github.com/pion/rtp) | MIT | In the program |
| [go-ffmpeg-ffi](https://github.com/bstkhq/go-ffmpeg-ffi), [purego](https://github.com/ebitengine/purego) | Apache 2.0 | In the program |
| [go-yaml](https://github.com/yaml/go-yaml) | MIT and Apache 2.0 | In the program |
| [FFmpeg](https://ffmpeg.org/legal.html) | LGPL 2.1 or later, or GPL if it is built with GPL parts | Not included: found when it runs |
