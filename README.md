# go-camcast [![Go Reference](https://pkg.go.dev/badge/github.com/bstkhq/go-camcast.svg)](https://pkg.go.dev/github.com/bstkhq/go-camcast)

Share one webcam over RTSP: watch it in VLC, on an NVR and in your Go programs at once, with
low latency.

An operating system gives a webcam to one program at a time. That program opens it with this
library and goes on using its pictures, while others watch the same camera over the network.

It does not record, and has no sound, motion detection or web player. It is no general media
server either: to take in streams, turn them into other protocols or record them, use
[MediaMTX](https://github.com/bluenviron/mediamtx).

**It is being built, and cannot be used yet.** What is here reads the camera and prepares its
pictures for RTP. The [issues](https://github.com/bstkhq/go-camcast/issues) say what comes next.

## Limits

- On Windows, a camera that offers raw video at the size and rate it is asked for, besides
  JPEG, may open as raw video. It is refused then, and the error says so. DirectShow picks the
  first mode that fits, and [go-ffmpeg-ffi](https://github.com/bstkhq/go-ffmpeg-ffi) cannot ask
  it for JPEG yet.

## Test

```sh
go test -race ./...
```

It needs Go 1.26 and FFmpeg's shared libraries, any version from 5.1 to 9. On Debian and Ubuntu,
`apt install ffmpeg`. No camera is needed. Tests that need FFmpeg skip without it.

## License

MIT, see [LICENSE](LICENSE). What it uses has licenses of its own:

| | License | |
| --- | --- | --- |
| [go-ffmpeg-ffi](https://github.com/bstkhq/go-ffmpeg-ffi), [purego](https://github.com/ebitengine/purego) | Apache 2.0 | In the program |
| [FFmpeg](https://ffmpeg.org/legal.html) | LGPL 2.1 or later, or GPL if it is built with GPL parts | Not included: found when it runs |
| [gortsplib](https://github.com/bluenviron/gortsplib) | MIT | Only in the tests |
