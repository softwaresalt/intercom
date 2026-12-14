package copilot

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	copilotsdk "github.com/github/copilot-sdk/go"
	"github.com/github/copilot-sdk/go/rpc"

	"github.com/softwaresalt/intercom-go/internal/agent"
	"github.com/softwaresalt/intercom-go/internal/pathsafe"
)

var _ agent.Agent = (*Adapter)(nil)

// TestResolveCLIPath085004 locks Unit 1.4's spawn-time hardening and fatal
// error policy independently of config validation and the SDK.
func TestResolveCLIPath085004(t *testing.T) {
	for _, ext := range []string{".bat", ".cmd", ".BAT", ".CMD"} {
		for _, viaPATH := range []bool{false, true} {
			name := "direct"
			if viaPATH {
				name = "PATH"
			}
			t.Run(name+ext, func(t *testing.T) {
				defer recoverAdapterCLIPath085004(t)
				dir := t.TempDir()
				file := filepath.Join(dir, "copilot085004"+ext)
				if err := os.WriteFile(file, []byte("echo harness\n"), 0o755); err != nil {
					t.Fatalf("WriteFile: %v", err)
				}
				p := file
				if viaPATH {
					t.Setenv("PATH", dir)
					p = filepath.Base(file)
				}
				got, err := resolveCLIPath(p)
				if got != "" || err == nil || !strings.Contains(err.Error(), "must not be a .bat or .cmd batch script") {
					t.Fatalf("batch resolution = (%q, %v), want fatal batch rejection", got, err)
				}
			})
		}
	}
	t.Run("ADS", func(t *testing.T) {
		defer recoverAdapterCLIPath085004(t)
		got, err := resolveCLIPath(absTestPath(t) + ":stream")
		if got != "" || err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Fatalf("ADS resolution = (%q, %v), want fatal regular-file rejection", got, err)
		}
	})
	t.Run("NotFoundCause", func(t *testing.T) {
		defer recoverAdapterCLIPath085004(t)
		got, err := resolveCLIPath(filepath.Join(t.TempDir(), "missing"))
		var pathErr *os.PathError
		if got != "" || !errors.Is(err, os.ErrNotExist) || !errors.As(err, &pathErr) || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("missing resolution = (%q, %v), want wrapped not-exist PathError", got, err)
		}
	})
	t.Run("LookPathCause", func(t *testing.T) {
		defer recoverAdapterCLIPath085004(t)
		t.Setenv("PATH", t.TempDir())
		got, err := resolveCLIPath("missing-copilot085004")
		var execErr *exec.Error
		if got != "" || !errors.Is(err, exec.ErrNotFound) || !errors.As(err, &execErr) || !strings.Contains(err.Error(), "not found in PATH") {
			t.Fatalf("bare resolution = (%q, %v), want fatal wrapped LookPath error", got, err)
		}
	})
	for _, viaPATH := range []bool{false, true} {
		name := "canonicalDirect"
		if viaPATH {
			name = "canonicalPATH"
		}
		t.Run(name, func(t *testing.T) {
			defer recoverAdapterCLIPath085004(t)
			root, err := pathsafe.NewRoot(t.TempDir())
			if err != nil {
				t.Fatalf("NewRoot: %v", err)
			}
			file := filepath.Join(root.Path(), "copilot085004.exe")
			if err := os.WriteFile(file, []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			p := root.Path() + string(filepath.Separator) + "." + string(filepath.Separator) + filepath.Base(file)
			if viaPATH {
				t.Setenv("PATH", root.Path())
				p = filepath.Base(file)
			}
			got, err := resolveCLIPath(p)
			if got != file || err != nil {
				t.Fatalf("resolution = (%q, %v), want canonical %q and nil", got, err, file)
			}
		})
	}
	t.Run("empty", func(t *testing.T) {
		defer recoverAdapterCLIPath085004(t)
		got, err := resolveCLIPath("")
		if got != "" || err != nil {
			t.Fatalf("empty resolution = (%q, %v), want empty and nil", got, err)
		}
	})
}

func TestResolveCLIPathSanitizesWrappedDiagnostics(t *testing.T) {
	for _, viaPATH := range []bool{false, true} {
		name := "stat"
		if viaPATH {
			name = "PATH"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			p := "missing-copilot\n\x1b\u202e'\xff"
			if !viaPATH {
				p = filepath.Join(dir, p)
			}
			got, err := resolveCLIPath(p)
			if got != "" || err == nil {
				t.Fatalf("resolution = (%q, %v), want a wrapped failure", got, err)
			}
			var cause error
			if viaPATH {
				var lookupErr *exec.Error
				if !errors.As(err, &lookupErr) || lookupErr.Name != p {
					t.Fatalf("error = %v, want original lookup cause", err)
				}
				cause = lookupErr
				if !errors.Is(err, lookupErr.Err) {
					t.Fatal("lookup cause identity was lost")
				}
			} else {
				var pathErr *os.PathError
				if !errors.As(err, &pathErr) || pathErr.Path != p {
					t.Fatalf("error = %v, want original filesystem cause", err)
				}
				cause = pathErr
				if !errors.Is(err, pathErr.Err) {
					t.Fatal("filesystem cause identity was lost")
				}
			}
			message := err.Error()
			if !utf8.ValidString(message) {
				t.Fatalf("diagnostic is invalid UTF-8: %q", message)
			}
			for _, unsafe := range []string{"\n", "\x1b", "\u202e"} {
				if strings.Contains(message, unsafe) {
					t.Fatalf("diagnostic contains raw unsafe text: %q", message)
				}
			}
			if want := pathsafe.SanitizeCLIPathForMessage(cause.Error()); !strings.HasSuffix(message, want) {
				t.Fatalf("diagnostic = %q, want sanitized cause suffix %q", message, want)
			}
		})
	}
}

func recoverAdapterCLIPath085004(t *testing.T) {
	t.Helper()
	if p := recover(); p != nil {
		t.Fatalf("CLI path harness panic: %v", p)
	}
}

// absTestPath returns an existing regular executable file inside a test
// temp directory so cli_path regular-file validation succeeds.
func absTestPath(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "copilot")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return p
}

// ---- fake SDK seam ----

type fakeSession struct {
	mu                  sync.Mutex
	handler             copilotsdk.SessionEventHandler
	sendCtxHasDeadline  bool
	sentPrompt          string
	sendErr             error
	abortErr            error
	abortCtxHasDeadline bool
	aborts              atomic.Int32
	abortHook           func() // runs inside Abort: a real session answers with an idle event
	disconnects         atomic.Int32
	disconnectBlock     chan struct{} // when non-nil, Disconnect blocks until closed
	sendBlock           bool          // Send blocks until its ctx is done
}

func (s *fakeSession) ID() string { return "sess-1" }
func (s *fakeSession) emit(ev copilotsdk.SessionEvent) {
	s.mu.Lock()
	h := s.handler
	s.mu.Unlock()
	h(ev)
}
func (s *fakeSession) Send(ctx context.Context, o copilotsdk.MessageOptions) (string, error) {
	_, s.sendCtxHasDeadline = ctx.Deadline()
	s.sentPrompt = o.Prompt
	if s.sendBlock {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return "m", s.sendErr
}
func (s *fakeSession) Abort(ctx context.Context) error {
	_, s.abortCtxHasDeadline = ctx.Deadline()
	s.aborts.Add(1)
	if s.abortHook != nil {
		s.abortHook()
	}
	return s.abortErr
}
func (s *fakeSession) Disconnect() error {
	s.disconnects.Add(1)
	if s.disconnectBlock != nil {
		<-s.disconnectBlock
	}
	return nil
}

type fakeClient struct {
	startBlock    bool
	startEntered  chan struct{}             // closed when a blocking Start is entered
	preEvents     []copilotsdk.SessionEvent // delivered through OnEvent during CreateSession, before it returns
	startErr      error
	status        *copilotsdk.GetStatusResponse
	statusErr     error
	session       *fakeSession
	createCfg     *copilotsdk.SessionConfig
	createCalls   atomic.Int32
	stopErr       error
	stops         atomic.Int32
	forceStops    atomic.Int32
	createGate    chan struct{} // when non-nil, CreateSession signals createEntered then blocks (ignoring ctx) until closed
	createEntered chan struct{}
	stopBlock     chan struct{} // when non-nil, Stop blocks until closed
	forceBlock    chan struct{} // when non-nil, ForceStop blocks until closed
	// childAlive models the CLI child process: true once Start succeeds,
	// false once a Stop that returned cleanly or a ForceStop has terminated it.
	// A test that ends with childAlive true has stranded a CLI child.
	childAlive atomic.Bool
	onStop     func() // runs at the start of Stop, before any blocking
}

func newFakeClient() *fakeClient {
	return &fakeClient{
		status:       &copilotsdk.GetStatusResponse{Version: ValidatedCLIVersion, ProtocolVersion: copilotsdk.SDKProtocolVersion},
		session:      &fakeSession{},
		startEntered: make(chan struct{}),
	}
}

func (c *fakeClient) Start(ctx context.Context) error {
	if c.startBlock {
		close(c.startEntered)
		<-ctx.Done()
		return ctx.Err()
	}
	if c.startErr == nil {
		c.childAlive.Store(true) // the CLI child is up
	}
	return c.startErr
}
func (c *fakeClient) GetStatus(context.Context) (*copilotsdk.GetStatusResponse, error) {
	return c.status, c.statusErr
}
func (c *fakeClient) CreateSession(_ context.Context, cfg *copilotsdk.SessionConfig) (sdkSession, error) {
	c.createCalls.Add(1)
	c.createCfg = cfg
	c.session.mu.Lock()
	c.session.handler = cfg.OnEvent
	c.session.mu.Unlock()
	for _, ev := range c.preEvents {
		cfg.OnEvent(ev)
	}
	if c.createGate != nil {
		close(c.createEntered)
		<-c.createGate
	}
	return c.session, nil
}
func (c *fakeClient) Stop() error {
	c.stops.Add(1)
	if c.onStop != nil {
		c.onStop()
	}
	if c.stopBlock != nil {
		<-c.stopBlock
	}
	if c.stopErr == nil {
		c.childAlive.Store(false) // a clean Stop terminates the child
	}
	return c.stopErr
}
func (c *fakeClient) ForceStop() {
	c.forceStops.Add(1)
	if c.forceBlock != nil {
		<-c.forceBlock
	}
	c.childAlive.Store(false) // ForceStop kills the child unconditionally
}

type harness struct {
	ad      *Adapter
	client  *fakeClient
	ingress chan agent.Event
	asks    chan agent.PermissionAsk
	hubDone chan struct{}
}

func newHarness(t *testing.T, mutate func(*Config, *fakeClient)) *harness {
	t.Helper()
	h := &harness{
		client:  newFakeClient(),
		ingress: make(chan agent.Event, 8),
		asks:    make(chan agent.PermissionAsk, 1),
		hubDone: make(chan struct{}),
	}
	cfg := Config{
		WorkingDirectory: t.TempDir(),
		StartupTimeout:   time.Second,
		StopTimeout:      time.Second,
		Ingress:          h.ingress,
		Asks:             h.asks,
		HubDone:          h.hubDone,
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if mutate != nil {
		mutate(&cfg, h.client)
	}
	ad, err := newWithClient(cfg, h.client)
	if err != nil {
		t.Fatalf("newWithClient: %v", err)
	}
	h.ad = ad
	return h
}

// ---- 065.004-T: Start ----

func TestStartCreatesSingleSessionAndConfiguresIt(t *testing.T) {
	h := newHarness(t, nil)
	handle, err := h.ad.Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if handle.ID != "sess-1" {
		t.Errorf("handle = %+v", handle)
	}
	cfg := h.client.createCfg
	if cfg == nil || cfg.OnPermissionRequest == nil {
		t.Fatal("session must be created with a permission handler")
	}
	if cfg.Streaming == nil || !*cfg.Streaming {
		t.Error("streaming must be enabled so deltas flow")
	}
	if cfg.WorkingDirectory == "" {
		t.Error("working directory must be passed to the session")
	}
	if _, err := h.ad.Start(context.Background()); err == nil {
		t.Fatal("second Start must fail: one session per process (ADR MVP-D7)")
	}
	if h.client.createCalls.Load() != 1 {
		t.Errorf("CreateSession called %d times, want 1", h.client.createCalls.Load())
	}
}

func TestStartHonoursConfiguredDeadline(t *testing.T) {
	h := newHarness(t, func(c *Config, f *fakeClient) {
		c.StartupTimeout = 50 * time.Millisecond
		f.startBlock = true
	})
	start := time.Now()
	_, err := h.ad.Start(context.Background())
	if err == nil {
		t.Fatal("Start must surface the deadline as an error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error should wrap DeadlineExceeded, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Error("Start overran its configured deadline")
	}
	if h.client.forceStops.Load() == 0 {
		t.Error("a failed Start must tear the client down")
	}
}

func TestStartSurfacesClientErrors(t *testing.T) {
	h := newHarness(t, func(_ *Config, f *fakeClient) { f.startErr = errors.New("boom") })
	if _, err := h.ad.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Start error = %v, want wrapped boom", err)
	}
}

func TestStartRejectsVersionMismatch(t *testing.T) {
	cases := []struct {
		name    string
		status  copilotsdk.GetStatusResponse
		wantMsg string
	}{
		{"old version", copilotsdk.GetStatusResponse{Version: "1.0.83", ProtocolVersion: 3}, "1.0.84-1"},
		{"old revision", copilotsdk.GetStatusResponse{Version: "1.0.84-0", ProtocolVersion: 3}, "1.0.84-1"},
		{"unparseable", copilotsdk.GetStatusResponse{Version: "dev", ProtocolVersion: 3}, "unparseable"},
		{"protocol mismatch", copilotsdk.GetStatusResponse{Version: "1.0.84-1", ProtocolVersion: 2}, "protocol"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(_ *Config, f *fakeClient) { st := tc.status; f.status = &st })
			_, err := h.ad.Start(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("Start error = %v, want containing %q", err, tc.wantMsg)
			}
			if h.client.createCalls.Load() != 0 {
				t.Error("no session may be created on a version mismatch")
			}
			if h.client.forceStops.Load() == 0 {
				t.Error("client must be torn down on a version mismatch")
			}
		})
	}
}

func TestStartAcceptsNewerVersions(t *testing.T) {
	for _, v := range []string{"1.0.84-1", "1.0.84-2", "1.0.85", "1.1.0", "2.0.0-1"} {
		h := newHarness(t, func(_ *Config, f *fakeClient) {
			f.status = &copilotsdk.GetStatusResponse{Version: v, ProtocolVersion: 3}
		})
		if _, err := h.ad.Start(context.Background()); err != nil {
			t.Errorf("version %q rejected: %v", v, err)
		}
	}
}

func TestVersionAtLeast(t *testing.T) {
	cases := []struct {
		got, floor string
		want       bool
		wantErr    bool
	}{
		{"1.0.84-1", "1.0.84-1", true, false},
		// "-N" is a prerelease marker: the final 1.0.84 outranks 1.0.84-1.
		{"1.0.84", "1.0.84-1", true, false},
		{"v1.0.84-1", "1.0.84-1", true, false},
		{"1.0.84-1+build.7", "1.0.84-1", true, false},
		{"1.0.84-0", "1.0.84-1", false, false},
		{"1.0.83", "1.0.84-1", false, false},
		{"1.0.83-9", "1.0.84-1", false, false},
		{"1.0.84-10", "1.0.84-2", true, false},
		{"x", "1.0.84-1", false, true},
		{"1.0", "1.0.84-1", false, true},
		{"1.0.84-beta", "1.0.84-1", false, true},
		{"", "1.0.84-1", false, true},
	}
	for _, tc := range cases {
		got, err := versionAtLeast(tc.got, tc.floor)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("versionAtLeast(%q,%q) = %v,%v want %v err=%v", tc.got, tc.floor, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestNewValidatesConfig(t *testing.T) {
	binDir := t.TempDir()
	for _, name := range []string{"copilot", "copilot.exe"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	t.Setenv("PATH", binDir)
	base := func() Config {
		return Config{
			StartupTimeout: time.Second,
			Ingress:        make(chan agent.Event, 1),
			Asks:           make(chan agent.PermissionAsk, 1),
			HubDone:        make(chan struct{}),
		}
	}
	cases := []struct {
		name   string
		mutate func(*Config)
		ok     bool
	}{
		{"valid empty cli path", func(*Config) {}, true},
		{"bare name", func(c *Config) { c.CLIPath = "copilot" }, true},
		{"unresolvable bare name", func(c *Config) { c.CLIPath = "no-such-copilot-binary-xyz123" }, false},
		{"absolute", func(c *Config) { c.CLIPath = absTestPath(t) }, true},
		{"absolute missing", func(c *Config) { c.CLIPath = filepath.Join(t.TempDir(), "missing") }, false},
		{"absolute directory", func(c *Config) { c.CLIPath = t.TempDir() }, false},
		{"relative dot", func(c *Config) { c.CLIPath = "./bin/copilot" }, false},
		{"relative dotdot", func(c *Config) { c.CLIPath = `..\x\copilot` }, false},
		{"relative subdir", func(c *Config) { c.CLIPath = "bin/copilot" }, false},
		{"relative single dot", func(c *Config) { c.CLIPath = "." }, false},
		{"drive relative", func(c *Config) { c.CLIPath = "C:copilot" }, false},
		{"unc backslash", func(c *Config) { c.CLIPath = `\\server\share\copilot.exe` }, false},
		{"unc slash", func(c *Config) { c.CLIPath = "//server/share/copilot" }, false},
		{"unc mixed", func(c *Config) { c.CLIPath = `\/server\share\copilot.exe` }, false},
		{"device question", func(c *Config) { c.CLIPath = `\\?\C:\copilot.exe` }, false},
		{"device dot", func(c *Config) { c.CLIPath = `\\.\pipe\copilot` }, false},
		{"device nt", func(c *Config) { c.CLIPath = `\??\C:\copilot.exe` }, false},
		{"nil ingress", func(c *Config) { c.Ingress = nil }, false},
		{"nil asks", func(c *Config) { c.Asks = nil }, false},
		{"nil hubdone", func(c *Config) { c.HubDone = nil }, false},
		{"zero startup timeout", func(c *Config) { c.StartupTimeout = 0 }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base()
			tc.mutate(&cfg)
			ad, err := New(cfg)
			if (err == nil) != tc.ok {
				t.Fatalf("New error = %v, want ok=%v", err, tc.ok)
			}
			if tc.ok && tc.name == "bare name" && !filepath.IsAbs(ad.cfg.CLIPath) {
				t.Fatalf("bare cli_path resolved to %q, want an absolute path", ad.cfg.CLIPath)
			}
		})
	}
}

// ---- event flow (065.002/005 wiring, callback contract 4.2) ----

func TestCallbackDeliversNormalizedEventToIngress(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.ad.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.client.session.emit(copilotsdk.SessionEvent{Data: &rpc.AssistantMessageDeltaData{MessageID: "m", DeltaContent: "x"}})
	select {
	case ev := <-h.ingress:
		if ev.Kind != agent.KindDelta || ev.Text != "x" {
			t.Fatalf("ev = %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("no event delivered")
	}
}

func TestCallbackUnknownEventIsForwardedNotDropped(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.ad.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.client.session.emit(copilotsdk.SessionEvent{Data: &rpc.SessionErrorData{}})
	select {
	case ev := <-h.ingress:
		if ev.Kind != agent.KindUnknown {
			t.Fatalf("ev = %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("unknown event dropped")
	}
}

func TestCallbackInformationalEventIsNotForwarded(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.ad.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.client.session.emit(copilotsdk.SessionEvent{Data: &rpc.SessionUsageInfoData{}})
	h.client.session.emit(copilotsdk.SessionEvent{Data: &rpc.AssistantMessageDeltaData{MessageID: "m", DeltaContent: "x"}})
	select {
	case ev := <-h.ingress:
		if ev.Kind != agent.KindDelta {
			t.Fatalf("informational event leaked to ingress: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("no event delivered")
	}
}

func TestCallbackBlockingSendNeverDropsWhenIngressFull(t *testing.T) {
	h := newHarness(t, func(c *Config, _ *fakeClient) { c.Ingress = make(chan agent.Event) })
	// replace harness ingress with the unbuffered one for reading
	ing := make(chan agent.Event)
	h.ad.cfg.Ingress = ing
	if _, err := h.ad.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	delivered := make(chan struct{})
	go func() {
		h.client.session.emit(copilotsdk.SessionEvent{Data: &rpc.AssistantTurnStartData{TurnID: "t"}})
		close(delivered)
	}()
	select {
	case <-delivered:
		t.Fatal("callback returned without the ingress consuming (silent drop)")
	case <-time.After(50 * time.Millisecond):
	}
	if ev := <-ing; ev.Kind != agent.KindTurnStart {
		t.Fatalf("ev = %+v", ev)
	}
	<-delivered
}

// ---- 065.005-T: quiesce ----

func TestStopReleasesBlockedCallbackAndNeverClosesIngress(t *testing.T) {
	h := newHarness(t, nil)
	ing := make(chan agent.Event) // unbuffered, nobody reads: callback blocks
	h.ad.cfg.Ingress = ing
	if _, err := h.ad.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	cbDone := make(chan struct{})
	go func() {
		h.client.session.emit(copilotsdk.SessionEvent{Data: &rpc.AssistantTurnStartData{TurnID: "t"}})
		close(cbDone)
	}()
	time.Sleep(50 * time.Millisecond)

	stopped := make(chan error, 1)
	go func() { stopped <- h.ad.Stop(context.Background()) }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Stop did not return within its quiesce deadline")
	}
	select {
	case <-cbDone:
	case <-time.After(time.Second):
		t.Fatal("blocked callback was not released by Stop")
	}
	// Events arriving after Stop must not panic or deliver (SDK keeps the
	// OnEvent handler until Disconnect).
	select {
	case _, ok := <-ing:
		if !ok {
			t.Fatal("ingress channel was closed by the adapter")
		}
	default:
	}
	// A late callback after Stop must neither panic nor deliver.
	h.client.session.emit(copilotsdk.SessionEvent{Data: &rpc.AssistantTurnEndData{TurnID: "t"}})
}

func TestStopIsIdempotentAndSafeBeforeStart(t *testing.T) {
	h := newHarness(t, nil)
	if err := h.ad.Stop(context.Background()); err != nil {
		t.Fatalf("Stop before Start: %v", err)
	}
	h2 := newHarness(t, nil)
	if _, err := h2.ad.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h2.ad.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h2.ad.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	if h2.client.stops.Load() != 1 {
		t.Errorf("client.Stop called %d times, want 1", h2.client.stops.Load())
	}
}

func TestStopFallsBackToForceStop(t *testing.T) {
	h := newHarness(t, func(_ *Config, f *fakeClient) { f.stopErr = errors.New("stuck") })
	if _, err := h.ad.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h.ad.Stop(context.Background()); err == nil {
		t.Fatal("Stop must report the client stop failure")
	}
	if h.client.forceStops.Load() != 1 {
		t.Error("failed Stop must escalate to ForceStop")
	}
}

func TestStopRaceWithCallbacks(t *testing.T) {
	h := newHarness(t, nil)
	h.ad.cfg.Ingress = make(chan agent.Event, 1)
	if _, err := h.ad.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				h.client.session.emit(copilotsdk.SessionEvent{Data: &rpc.AssistantTurnStartData{TurnID: "t"}})
			}
		}()
	}
	if err := h.ad.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	wg.Wait()
}

// ---- 065.006-T: Send / Abort ----

func TestSendAndAbortRequireStart(t *testing.T) {
	h := newHarness(t, nil)
	if err := h.ad.Send(context.Background(), "hi"); err == nil {
		t.Error("Send before Start must fail")
	}
	if err := h.ad.Abort(context.Background()); err == nil {
		t.Error("Abort before Start must fail")
	}
}

func TestSendEnforcesDefaultDeadline(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.ad.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h.ad.Send(context.Background(), "hello"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !h.client.session.sendCtxHasDeadline {
		t.Error("Send must always pass a deadline-bearing context to the SDK")
	}
	if h.client.session.sentPrompt != "hello" {
		t.Errorf("prompt = %q", h.client.session.sentPrompt)
	}
	if err := h.ad.Abort(context.Background()); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if !h.client.session.abortCtxHasDeadline {
		t.Error("Abort must always pass a deadline-bearing context to the SDK")
	}
}

func TestSendAbortWrapErrors(t *testing.T) {
	sentinel := errors.New("sdk failure")
	h := newHarness(t, nil)
	h.client.session.sendErr = sentinel
	h.client.session.abortErr = sentinel
	if _, err := h.ad.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"send":  h.ad.Send(context.Background(), "x"),
		"abort": h.ad.Abort(context.Background()),
	} {
		if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), name) {
			t.Errorf("%s error = %v, want wrapped with context", name, err)
		}
	}
}

func TestSendRejectsEmptyPromptAndCancelledContext(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.ad.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h.ad.Send(context.Background(), "  "); err == nil {
		t.Error("blank prompt must be rejected")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.ad.Send(ctx, "x"); err == nil {
		t.Error("cancelled context must be rejected")
	}
}

// SQ-a: Abort must return promptly even while a permission handler is blocked
// waiting on the hub.
func TestAbortReturnsPromptlyWithBlockedPermissionHandler(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.ad.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	handler := h.client.createCfg.OnPermissionRequest
	blocked := make(chan struct{})
	go func() {
		close(blocked)
		_, _ = handler(&rpc.PermissionRequestShell{FullCommandText: "x"}, copilotsdk.PermissionInvocation{})
	}()
	<-blocked
	<-h.asks // handler is now parked waiting for a reply

	start := time.Now()
	if err := h.ad.Abort(context.Background()); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Error("Abort did not return promptly with a blocked permission handler")
	}
	close(h.hubDone) // release the parked handler
}

func TestCallbackMapsReasoningAndRateLimitsRepeatedUnmappedEventWarnLogs(t *testing.T) {
	log, buf := newBufLogger()
	h := newHarness(t, func(cfg *Config, _ *fakeClient) { cfg.Logger = log })
	if _, err := h.ad.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	sess := h.client.session
	sess.emit(copilotsdk.SessionEvent{Data: &rpc.AssistantReasoningData{ReasoningID: "r1", Content: "thinking"}})
	sess.emit(copilotsdk.SessionEvent{Data: &rpc.AssistantReasoningDeltaData{ReasoningID: "r1", DeltaContent: "th"}})
	for range 3 {
		sess.emit(copilotsdk.SessionEvent{Data: &rpc.SessionErrorData{}})
	}
	next := func() agent.Event {
		t.Helper()
		select {
		case ev := <-h.ingress:
			return ev
		case <-time.After(time.Second):
			t.Fatal("event not delivered")
			return agent.Event{}
		}
	}
	if ev := next(); ev.Kind != agent.KindReasoning || ev.MessageID != "r1" || ev.Text != "thinking" {
		t.Errorf("reasoning event = %+v", ev)
	}
	if ev := next(); ev.Kind != agent.KindReasoningDelta || ev.MessageID != "r1" || ev.Text != "th" {
		t.Errorf("reasoning delta event = %+v", ev)
	}
	for range 3 {
		if ev := next(); ev.Kind != agent.KindUnknown {
			t.Errorf("unmapped event = %+v", ev)
		}
	}
	out := buf.String()
	if n := strings.Count(out, "level=WARN msg=\"unhandled agent SDK event type\""); n != 1 {
		t.Errorf("unhandled WARN count = %d, want 1\n%s", n, out)
	}
}
