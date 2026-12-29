# go-camcast [![Go Reference](https://pkg.go.dev/badge/github.com/bstkhq/go-camcast.svg)](https://pkg.go.dev/github.com/bstkhq/go-camcast)

Share one webcam over RTSP: watch it in VLC, on an NVR and in your Go programs at once, with
low latency.

An operating system gives a webcam to one program at a time. That program opens it with this
library and goes on using its pictures, while others watch the same camera over the network.

This project includes:

- `server`: opens each camera once, gives its pictures to your program and serves them on as
  many channels as you say: the camera's own JPEGs, untouched, or H.264 and H.265.
- `client`: watches a channel, gives the newest picture and connects again on its own.
- `cmd/camcast`: the server on its own, with a YAML file, for a computer where no other
  program uses the camera.
- `cmd/camwatch`: the client on its own, to measure pictures a second, delay and losses.

It does not record, and has no sound, motion detection or web player. It is no general media
server either: to take in streams, turn them into other protocols or record them, use
[MediaMTX](https://github.com/bluenviron/mediamtx).

## Try it without a camera

It needs Go and FFmpeg, as [below](#install).

```sh
git clone https://github.com/bstkhq/go-camcast && cd go-camcast
go run ./examples/server      # shares a test picture that moves, until Ctrl+C
```

Then watch it, from another terminal in the same directory. Any of these does:

```sh
ffplay rtsp://127.0.0.1:8554/room/live      # or VLC: Media, Open Network Stream
go run ./cmd/camwatch rtsp://127.0.0.1:8554/room/live      # pictures a second and delay
go run -C examples/viewer . rtsp://127.0.0.1:8554/room/original      # in a window
```

`camwatch` goes on until Ctrl+C, or for a day, and then says what was lost and the longest gap.

- [`examples/server`](examples/server) is a program that uses the camera and shares it. Give
  it a webcam with `-device /dev/video0`, or on Windows with the camera's name.
- [`examples/viewer`](examples/viewer) shows a channel in a window, with
  [Ebitengine](https://ebitengine.org), which on Linux needs a C compiler and
  [some packages](https://ebitengine.org/en/documents/install.html). It is a module of its
  own, so the library does not depend on Ebitengine.
- [`cmd/camcast/camcast.yml`](cmd/camcast/camcast.yml) is the same for the server on its own:
  `go run ./cmd/camcast cmd/camcast/camcast.yml`. Stop the example first, as both use the
  same address.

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
		Channels: map[string]server.Channel{"original": {Format: "jpeg"}, "live": {Format: "h264"}},
	}},
}, slog.Default())
if err != nil {
	// ...
}
defer cameras.Close()

room := cameras.Camera("room")
frame, ok := room.Latest()                  // the newest JPEG, if it is of the last second
for frame := range room.Subscribe(ctx, 1) { // each JPEG, or the newest if you are slow
	// ...
}
```

It is watched at `rtsp://192.168.1.20:8554/room/original` and `.../room/live`. With no camera
at hand, the device `test:` is a test picture that moves.

The cameras do not depend on RTSP. With its port busy, a viewer stuck or nobody watching,
your program gets its pictures all the same, and what fails is tried again: each second, or
each ten for an encoder.

## Client

```go
camera, err := client.Open("rtsp://192.168.1.20:8554/room/live", client.Options{})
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

A program that does not show the camera for a while can let the client rest:

```go
camera.Rest(true)  // it gives no picture, and stays connected
camera.Rest(false) // it gives the next one that comes
```

On a JPEG channel this saves the work of decoding. In H.264 and H.265 it saves nothing: each
picture needs those before it, so the client goes on decoding them, and the first one after a
rest is whole. `Stats.Rested` counts the pictures not given, apart from the lost and the
skipped.

`Options.Transport` is TCP unless said. UDP drops a picture for each packet lost.

## Configuration

`cmd/camcast` reads it from a YAML file, and so does `server.ReadConfig`:

```yaml
listen: "192.168.1.20:8554"
cameras:
  room:
    capture: {device: /dev/v4l/by-id/usb-camera, size: 1920x1080, fps: 30}
    channels:
      original: {format: jpeg}
      live: {format: h264, bitrate: 7M}
      recorder: {format: h265, size: 1280x720, fps: 15, bitrate: 2M, encoder: gpu}
```

| Setting | Meaning |
| --- | --- |
| `listen` | This computer's IP address and a port. Every address, as `0.0.0.0` and `::`, is refused. |
| `transports` | Of `tcp`, `udp` and `multicast`. `[tcp, udp]` unless said. |
| `udp_port` | Even port that UDP pictures leave from; the next one is used too, and the two after them for multicast. 8000 unless said. |
| `multicast` | Range for multicast, as `239.1.1.0/24`, with an address for each channel. Everyone on the network gets the packets. |
| `users_file` | YAML file of `name: password`, mode 600. Not on Windows, where who can read a file is not checked. **Without it anyone who reaches the address can watch.** |
| `capture.device` | A V4L2 path on Linux or a DirectShow name on Windows, of a camera that gives JPEG in this mode. Also `file:` and a recording of consecutive JPEGs, or `test:` for a test picture of up to 3840 pixels a side and 120 fps. |
| `format` | `jpeg` is what the camera gives, untouched. `h264` and `h265` are compressed only while someone watches, once for all who do. |
| `size`, `fps` | Of a compressed channel. The camera's unless said, and no more pictures a second than it gives. |
| `bitrate` | Of a compressed channel, as `7M` or `800k`. `6M` unless said. |
| `encoder` | `auto` (the graphics card, or else the processor), `gpu`, `cpu` or a name of FFmpeg's. `auto` unless said. |

The log says who watches, from which address, on which channel and until when.

An encoder is tried as the server opens. While a channel has none that works, the log says
why and the other channels go on. If the one that worked fails later, as a graphics card that
is busy, the next one is used.

A viewer of a compressed channel begins with a whole picture. The first one gets it at once,
and those who come later within a second or so. With no picture for 2.5 s, because the camera
gives none, the server answers that it is unavailable. Where the first one comes late, the
viewer waits up to 2.5 s more for the next, and begins with it.

**`jpeg` or `h264`?** `jpeg` has the least delay and costs the server almost nothing, but
takes some ten times the network: 50 to 75 Mbit/s for each viewer at 1080p30.

## Delay

The server sends a picture 5 to 30 ms after the camera gives it. Players then keep it back on
purpose, so ask them for less:

- **VLC**: *Media, Open Network Stream, Show more options, Caching: 150 ms*, each time it is
  opened, or `vlc --network-caching=150 rtsp://...`. A `camera.m3u` file does the same with a
  double click:

  ```
  #EXTM3U
  #EXTVLCOPT:network-caching=150
  rtsp://192.168.1.20:8554/room/live
  ```

- **ffplay**: `ffplay -fflags nobuffer -flags low_delay rtsp://...`

From a picture captured to the same one shown, at 1080p30, with all on one busy desktop
computer. What the camera takes before it gives a picture is not counted:

| | `jpeg` | `h264` |
| --- | --- | --- |
| `client`, picture ready to paint | 10 ms | 24 ms |
| ffplay with those options | 0.22 s | 0.30 s |
| ffplay as it comes | 0.6 to 0.7 s | 0.96 s |
| VLC 3.0.21 at 150 ms | 0.42 s | 0.43 s |
| VLC 3.0.21 as it comes, 1000 ms | 1.27 s | 1.28 s |

VLC adds some 270 ms to its cache, whatever it is. A viewer over UDP adds 12 ms for everyone
on its channel, because the packets of a picture leave spread.

## Limits

- RTP carries JPEG of up to 2040 pixels a side, in multiples of 8, baseline, in 4:2:0 or
  4:2:2 and with the standard Huffman tables. A `jpeg` channel of another size is
  refused, and the log says so when a camera's pictures cannot travel for the rest. A
  compressed channel has no such limit.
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
- It has been tried with VLC, ffplay and its own client, not yet with an NVR.
- A viewer over UDP that vanishes without a goodbye gets pictures for 20 s more. Over TCP it
  is noticed at once, or after 10 s if it hangs.
- A computer that stops for a moment sends the pictures that waited, and the delay comes back.
  One that is always too slow skips pictures, and adds no more delay.
- In early trials on a busy computer, viewers missed single pictures, in H.265 and in H.264
  from a graphics card. The network lost none. The records point to the server, which skipped
  them because it took the computer for a slow one after only nine pictures. It looks at
  thirty now, and all 1350 arrived in a later trial of each format. The old rule did not fail
  again in those trials either, so it is not proven to be the whole cause.

## Test

```sh
go test -race ./...
go test -C examples/viewer ./...      # opens a window, and needs FFmpeg
```

No camera is needed. The library's tests that need FFmpeg skip without it.

## License

MIT, see [LICENSE](LICENSE). What it uses has licenses of its own:

| | License | |
| --- | --- | --- |
| [gortsplib](https://github.com/bluenviron/gortsplib), [mediacommon](https://github.com/bluenviron/mediacommon), [pion/rtp](https://github.com/pion/rtp) | MIT | In the program |
| [go-ffmpeg-ffi](https://github.com/bstkhq/go-ffmpeg-ffi), [purego](https://github.com/ebitengine/purego) | Apache 2.0 | In the program |
| [go-yaml](https://github.com/yaml/go-yaml) | MIT and Apache 2.0 | In the program |
| [Ebitengine](https://github.com/hajimehoshi/ebiten) | Apache 2.0 | Only in the example `viewer` |
| [FFmpeg](https://ffmpeg.org/legal.html) | LGPL 2.1 or later, or GPL if it is built with GPL parts | Not included: found when it runs |
| x264, x265 | GPL 2 or later, or commercial | Only inside an FFmpeg that has them |

If you ship FFmpeg with your program, its license is yours to follow. A build without x264
and x265 still compresses with the graphics card or, for H.264, OpenH264, if it has them.
A `jpeg` channel compresses nothing.
