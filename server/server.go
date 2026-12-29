package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/auth"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
)

// queue is how many packets wait for a slow viewer: over half a second of 1080p JPEG.
const queue = 4096

// recheck is how long the server waits before it tries again a channel that cannot work.
const recheck = 10 * time.Second

// Server shares cameras.
type Server struct {
	config   Config
	users    map[string]string
	log      *slog.Logger
	cameras  map[string]*Camera
	channels map[string]*channel // By path, as camera/channel.
	cancel   context.CancelFunc
	workers  sync.WaitGroup
}

// Open starts the cameras and RTSP, and returns before either is ready: what fails is
// logged and tried again, each second or, an encoder, each ten. It fails only for a configuration that cannot work.
// A nil log means slog's default.
func Open(config Config, log *slog.Logger) (*Server, error) {
	config, err := config.complete()
	if err != nil {
		return nil, err
	}
	users, err := readUsers(config.UsersFile)
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{config: config, users: users, log: log, cancel: cancel, cameras: map[string]*Camera{}, channels: map[string]*channel{}}
	for name, camera := range config.Cameras {
		s.cameras[name] = newCamera(ctx, name, camera.Capture, log)
		for channel, c := range camera.Channels {
			path := name + "/" + channel
			s.channels[path] = newChannel(path, s.cameras[name], c, log)
		}
		s.workers.Go(s.cameras[name].run)
	}
	s.workers.Go(func() { s.serve(ctx) })
	return s, nil
}

// Camera returns a camera by its name in the configuration, or nil.
func (s *Server) Camera(name string) *Camera { return s.cameras[name] }

// Close stops RTSP, releases the cameras and waits for both.
func (s *Server) Close() {
	s.cancel()
	s.workers.Wait()
}

func readUsers(path string) (map[string]string, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if err := private(runtime.GOOS, info.Mode()); err != nil {
		return nil, fmt.Errorf("%s holds passwords, and %w", path, err)
	}
	users := map[string]string{}
	if err := decode(f, &users); err != nil {
		return nil, err
	}
	return users, checkUsers(path, users)
}

// private refuses a file that others can read, or may.
func private(platform string, mode os.FileMode) error {
	if platform == "windows" {
		return errors.New("on Windows there is no telling who can read it")
	}
	if mode.Perm()&0o077 != 0 {
		return errors.New("others can read it, want mode 600")
	}
	return nil
}

func checkUsers(path string, users map[string]string) error {
	if len(users) == 0 {
		return fmt.Errorf("%s has no users", path)
	}
	for user, password := range users {
		if user == "" || password == "" {
			return fmt.Errorf("%s has a user without a name or a password", path)
		}
	}
	return nil
}

// serve keeps an RTSP service running. The cameras do not depend on it.
func (s *Server) serve(ctx context.Context) {
	for last := ""; ctx.Err() == nil; sleep(ctx, retry) {
		err := s.listen(ctx)
		if ctx.Err() == nil && fmt.Sprint(err) != last {
			s.log.Error("RTSP stopped, trying each second", "error", err)
		}
		last = fmt.Sprint(err)
	}
}

// listen serves until ctx ends or RTSP fails.
func (s *Server) listen(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	h := &handler{stop: ctx.Done(), entering: map[*gortsplib.ServerConn]*viewer{}, users: s.users, channels: s.channels, streams: map[string]*gortsplib.ServerStream{}}
	service := s.service(h)
	err := service.Start()
	defer service.Close()
	if err != nil {
		cancel()
		return err
	}
	defer context.AfterFunc(ctx, service.Close)()
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel()
	for path, c := range s.channels {
		workers.Go(func() {
			if stream := h.share(ctx, service, path); stream != nil {
				c.run(ctx, stream)
			}
		})
	}
	s.log.Info("serving", "address", s.config.Listen, "transports", s.config.Transports, "password", s.users != nil)
	return service.Wait()
}

func (s *Server) service(h *handler) *gortsplib.Server {
	service := &gortsplib.Server{
		Handler:        h,
		RTSPAddress:    s.config.Listen,
		WriteQueueSize: queue,
		// Basic would send the password as it is.
		AuthMethods: []auth.Method{auth.MethodDigestMD5},
		// How long a viewer over UDP that vanished counts as watching.
		IdleTimeout: 20 * time.Second,
		// Reports say when pictures were captured, which a viewer lacks until the first.
		SenderReportPeriod: time.Second,
	}
	at := netip.MustParseAddrPort(s.config.Listen).Addr()
	if slices.Contains(s.config.Transports, "udp") {
		service.UDPRTPAddress = netip.AddrPortFrom(at, uint16(s.config.UDPPort)).String()
		service.UDPRTCPAddress = netip.AddrPortFrom(at, uint16(s.config.UDPPort+1)).String()
	}
	if s.config.Multicast != "" {
		service.MulticastIPRange = s.config.Multicast
		service.MulticastRTPPort, service.MulticastRTCPPort = s.config.UDPPort+2, s.config.UDPPort+3
	}
	h.tcp = slices.Contains(s.config.Transports, "tcp")
	h.groups = s.groups()
	return service
}

// groups gives each channel a multicast address of its own, the same each time. gortsplib
// would give the next one of the range whenever somebody comes, and in time one in use.
func (s *Server) groups() map[string]gortsplib.StreamMediaMulticastParams {
	groups := map[string]gortsplib.StreamMediaMulticastParams{}
	if s.config.Multicast == "" {
		return groups
	}
	at := netip.MustParsePrefix(s.config.Multicast).Masked().Addr()
	for _, path := range slices.Sorted(maps.Keys(s.channels)) {
		groups[path] = gortsplib.StreamMediaMulticastParams{IP: at.AsSlice(), RTPPort: s.config.UDPPort + 2, RTCPPort: s.config.UDPPort + 3}
		at = at.Next()
	}
	return groups
}

// handler answers what viewers ask of one RTSP service.
type handler struct {
	users    map[string]string
	channels map[string]*channel
	tcp      bool
	groups   map[string]gortsplib.StreamMediaMulticastParams // By path, for multicast.

	stop <-chan struct{} // Closed as the service ends.

	mu       sync.Mutex
	streams  map[string]*gortsplib.ServerStream
	entering map[*gortsplib.ServerConn]*viewer // Those whose turn came, until they are told.
}

// share lets viewers find a channel, and returns the stream it writes to. One that cannot
// work, as with an encoder that is not here, is tried again now and then until ctx ends, and
// the others do not wait for it.
func (h *handler) share(ctx context.Context, service *gortsplib.Server, path string) *gortsplib.ServerStream {
	c := h.channels[path]
	for last := ""; ctx.Err() == nil; sleep(ctx, recheck) {
		stream, err := h.open(service, path)
		if err == nil {
			return stream
		}
		if err.Error() != last {
			last = err.Error()
			c.log.Error("channel unavailable, trying now and then", "error", err)
		}
	}
	return nil
}

// open prepares a channel and gives it a stream, which viewers can find from then on.
func (h *handler) open(service *gortsplib.Server, path string) (*gortsplib.ServerStream, error) {
	c := h.channels[path]
	if err := c.prepare(); err != nil {
		return nil, err
	}
	stream := &gortsplib.ServerStream{Server: service, Desc: &description.Session{Medias: []*description.Media{c.media}}}
	if group, ok := h.groups[path]; ok {
		stream.MulticastParams = map[*description.Media]gortsplib.StreamMediaMulticastParams{c.media: group}
	}
	if err := stream.Initialize(); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.streams[path] = stream
	return stream, nil
}

// find returns the stream of a path, for a viewer that may watch it.
func (h *handler) find(conn *gortsplib.ServerConn, request *base.Request, path string) (*base.Response, *gortsplib.ServerStream, error) {
	if !h.allowed(conn, request) {
		return &base.Response{StatusCode: base.StatusUnauthorized}, nil, liberrors.ErrServerAuth{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	stream, ok := h.streams[strings.Trim(path, "/")]
	if !ok {
		return &base.Response{StatusCode: base.StatusNotFound}, nil, errors.New("no such channel")
	}
	return &base.Response{StatusCode: base.StatusOK}, stream, nil
}

// allowed reports whether the request may go on, and notes its user.
func (h *handler) allowed(conn *gortsplib.ServerConn, request *base.Request) bool {
	if h.users == nil {
		return true
	}
	for user, password := range h.users {
		if conn.VerifyCredentials(request, user, password) {
			conn.SetUserData(user)
			return true
		}
	}
	return false
}

// OnDescribe implements gortsplib.ServerHandlerOnDescribe.
func (h *handler) OnDescribe(c *gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return h.find(c.Conn, c.Request, c.Path)
}

// OnSetup implements gortsplib.ServerHandlerOnSetup.
func (h *handler) OnSetup(c *gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	if c.Transport.Protocol == gortsplib.ProtocolTCP && !h.tcp {
		return &base.Response{StatusCode: base.StatusUnsupportedTransport}, nil, nil
	}
	return h.find(c.Conn, c.Request, c.Path)
}

// OnPlay implements gortsplib.ServerHandlerOnPlay. It answers when there is a picture that the
// viewer can begin with.
func (h *handler) OnPlay(c *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	channel := h.channel(c.Session)
	if channel == nil {
		return &base.Response{StatusCode: base.StatusNotFound}, nil
	}
	user, _ := c.Conn.UserData().(string)
	v := newViewer(c.Conn.NetConn().RemoteAddr().String(), user, c.Session.Transport().Protocol, c.Session.Close)
	channel.join(c.Session, v)
	if !v.wait(h.stop) {
		channel.leave(c.Session, errors.New("no picture to begin with"))
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.entering[c.Conn] = v
	return &base.Response{StatusCode: base.StatusOK}, nil
}

// OnResponse implements gortsplib.ServerHandlerOnResponse. A viewer that is told to play gets
// from then on what the channel sends. One that took too long is told that it cannot.
func (h *handler) OnResponse(conn *gortsplib.ServerConn, response *base.Response) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if v, ok := h.entering[conn]; ok {
		delete(h.entering, conn)
		if !v.sit() {
			*response = base.Response{StatusCode: base.StatusServiceUnavailable, Header: base.Header{"CSeq": response.Header["CSeq"]}}
		}
	}
}

// OnPause implements gortsplib.ServerHandlerOnPause.
func (h *handler) OnPause(c *gortsplib.ServerHandlerOnPauseCtx) (*base.Response, error) {
	h.gone(c.Session, errors.New("paused"))
	return &base.Response{StatusCode: base.StatusOK}, nil
}

// OnSessionClose implements gortsplib.ServerHandlerOnSessionClose.
func (h *handler) OnSessionClose(c *gortsplib.ServerHandlerOnSessionCloseCtx) {
	h.gone(c.Session, c.Error)
}

func (h *handler) gone(session *gortsplib.ServerSession, reason error) {
	if channel := h.channel(session); channel != nil {
		channel.leave(session, reason)
	}
}

// channel is the one a session set up, or nil.
func (h *handler) channel(session *gortsplib.ServerSession) *channel {
	return h.channels[strings.Trim(session.Path(), "/")]
}

// OnStreamWriteError implements gortsplib.ServerHandlerOnStreamWriteError. A slow viewer
// causes one for each packet it misses, and gortsplib would print them.
func (h *handler) OnStreamWriteError(*gortsplib.ServerHandlerOnStreamWriteErrorCtx) {}
