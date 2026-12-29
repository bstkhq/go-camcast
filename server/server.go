package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
// logged and tried again each second. It fails only for a configuration that cannot work.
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
		for channel := range camera.Channels {
			path := name + "/" + channel
			s.channels[path] = newChannel(path, s.cameras[name], log)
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
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s holds passwords and others can read it, want mode 600", path)
	}
	users := map[string]string{}
	if err := readYAML(path, &users); err != nil {
		return nil, err
	}
	return users, checkUsers(path, users)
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
	h := &handler{users: s.users, channels: s.channels, streams: map[string]*gortsplib.ServerStream{}}
	service := s.service(h)
	err := h.start(service)
	defer service.Close()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer context.AfterFunc(ctx, service.Close)()
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel()
	for path, stream := range h.streams {
		workers.Go(func() { s.channels[path].run(ctx, stream) })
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
	return service
}

// handler answers what viewers ask of one RTSP service.
type handler struct {
	users    map[string]string
	channels map[string]*channel
	tcp      bool

	mu      sync.Mutex
	streams map[string]*gortsplib.ServerStream
}

// start starts a service and gives each channel its stream. Until then nobody is answered.
func (h *handler) start(service *gortsplib.Server) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := service.Start(); err != nil {
		return err
	}
	for path, c := range h.channels {
		stream := &gortsplib.ServerStream{Server: service, Desc: &description.Session{Medias: []*description.Media{c.media}}}
		if err := stream.Initialize(); err != nil {
			return err
		}
		h.streams[path] = stream
	}
	return nil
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

// OnPlay implements gortsplib.ServerHandlerOnPlay.
func (h *handler) OnPlay(c *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	if channel := h.channels[strings.Trim(c.Session.Path(), "/")]; channel != nil {
		user, _ := c.Conn.UserData().(string)
		channel.join(c.Session, viewer{c.Conn.NetConn().RemoteAddr().String(), user, c.Session.Transport().Protocol, time.Now()})
	}
	return &base.Response{StatusCode: base.StatusOK}, nil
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
	for _, channel := range h.channels {
		channel.leave(session, reason)
	}
}

// OnStreamWriteError implements gortsplib.ServerHandlerOnStreamWriteError. A slow viewer
// causes one for each packet it misses, and gortsplib would print them.
func (h *handler) OnStreamWriteError(*gortsplib.ServerHandlerOnStreamWriteErrorCtx) {}
