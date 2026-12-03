package core

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"os/signal"
	"path"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/encodeous/nylon/perf"
	"github.com/encodeous/nylon/polyamide"
	"github.com/encodeous/nylon/state"
	"github.com/encodeous/tint"
	"github.com/jellydator/ttlcache/v3"
	slogmulti "github.com/samber/slog-multi"
)

type Nylon struct {
	Trace *NylonTrace

	// tunables and options
	state.RouterTunables
	state.NylonOptions

	// state
	state.ConfigState
	RouterState      *state.RouterState
	AppliedSystem    AppliedSystemState
	PingBuf          *ttlcache.Cache[uint64, EpPing]
	PeerMap          atomic.Pointer[map[state.NyPublicKey]state.NodeId]
	DNSResolver      *state.DNSResolver
	EndpointResolver *state.EndpointResolver
	prefixHealth     map[netip.Prefix]advertisedPrefixHealth

	router struct {
		LastStarvationRequest time.Time
		IO                    map[state.NodeId]*IOPending

		// Tables is published atomically so forwarding and exit routes always
		// belong to the same state generation.
		Tables atomic.Pointer[ForwardingTables]
		log    *slog.Logger
	}

	// runtime/application
	DispatchChannel chan func() error
	Log             *slog.Logger
	ConfigPath      string

	// resources
	Tun       polyamide.TUNDevice
	Interface string
	// Transports are the registered transports. The first is the default.
	Transports        []polyamide.Transport
	linksForNeighbour func(state.NodeId) []LinkConfig
	observability     *observabilityServer
	peerHandles       map[state.NodeId]map[polyamide.Transport]polyamide.Peer
	neighbourLinks    map[state.NodeId][]neighbourLink
	// peerReceived is when each peer last received a packet. It ranks links without health.
	peerReceived map[polyamide.Peer]time.Time
	tunWorkers   sync.WaitGroup
	// t2mReader reads the TUN. Its MTU follows TUN MTU changes.
	t2mReader atomic.Pointer[polyamide.T2MReader]
	// ipc serves nylon's socket. It is nil for custom runtimes.
	ipc             *ipcServer
	resourceCleanup sync.Once
	// systemConfigured is set once startup begins configuring the host with
	// pre-up commands. Only then does cleanup undo host configuration, so a
	// failed start cannot tear down another instance using the same interface.
	systemConfigured   bool
	resourceCleanupErr error

	// only used for debugging & tests
	AuxConfig map[string]any

	// lifecycle
	Context     context.Context
	Cancel      context.CancelCauseFunc
	cleanupOnce sync.Once
}

type AppliedSystemState struct {
	Routes  []netip.Prefix
	Aliases []netip.Addr
	Peers   map[state.NodeId]state.NyPublicKey
}

// Runtime supplies the transports and TUN device. Nylon owns them and closes
// them if initialization fails.
type Runtime struct {
	// The first transport is the default. It carries configured endpoints.
	Transports []polyamide.Transport
	// Called on the dispatcher. Nil binds configured endpoints to the default transport.
	LinksForNeighbour func(state.NodeId) []LinkConfig
	TUN               polyamide.TUNDevice
}

func (rt Runtime) validate() error {
	if len(rt.Transports) == 0 || slices.Contains(rt.Transports, nil) || rt.TUN == nil {
		return errors.New("runtime requires a TUN device and at least one transport")
	}
	for i, transport := range rt.Transports {
		if slices.Contains(rt.Transports[:i], transport) {
			return errors.New("runtime contains a duplicate transport")
		}
	}
	return nil
}

func (rt Runtime) close() {
	if rt.TUN != nil {
		_ = rt.TUN.Close()
	}
	for _, transport := range rt.Transports {
		if transport != nil {
			_ = transport.Close()
		}
	}
}

// useRuntime attaches a validated runtime.
func (n *Nylon) useRuntime(rt Runtime) {
	n.Transports = slices.Clone(rt.Transports)
	n.linksForNeighbour = rt.LinksForNeighbour
	n.Tun = rt.TUN
}

func NewNylon(ccfg state.CentralCfg, ncfg state.LocalCfg, logLevel slog.Level, configPath string, aux map[string]any, opts state.NylonOptions, tunables *state.RouterTunables) (*Nylon, error) {
	return newNylon(ccfg, ncfg, logLevel, configPath, aux, opts, tunables, nil)
}

// NewNylonWithRuntime uses rt instead of creating the platform runtime.
func NewNylonWithRuntime(ccfg state.CentralCfg, ncfg state.LocalCfg, logLevel slog.Level, configPath string, aux map[string]any, opts state.NylonOptions, tunables *state.RouterTunables, rt Runtime) (*Nylon, error) {
	return newNylon(ccfg, ncfg, logLevel, configPath, aux, opts, tunables, &rt)
}

func newNylon(ccfg state.CentralCfg, ncfg state.LocalCfg, logLevel slog.Level, configPath string, aux map[string]any, opts state.NylonOptions, tunables *state.RouterTunables, supplied *Runtime) (*Nylon, error) {
	attached := false
	defer func() {
		if !attached && supplied != nil {
			supplied.close()
		}
	}()
	if supplied != nil {
		if err := supplied.validate(); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithCancelCause(context.Background())

	dispatch := make(chan func() error, 128)
	err, runtimeCfg := ccfg.Clone()
	if err != nil {
		cancel(err)
		return nil, err
	}
	state.ExpandCentralConfig(runtimeCfg)
	dnsResolver := state.NewDNSResolver(ncfg.DnsResolvers)

	var rt state.RouterTunables
	if tunables != nil {
		rt = *tunables
	} else {
		rt = state.DefaultRouterTunables()
	}

	handlers := make([]slog.Handler, 0)
	if opts.DBG_log_json {
		handlers = append(handlers,
			slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
				Level: logLevel,
			}),
		)
	} else {
		handlers = append(handlers,
			tint.NewHandler(os.Stderr, &tint.Options{
				Level:        logLevel,
				AddSource:    false,
				CustomPrefix: string(ncfg.Id),
				ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
					if attr.Key == "time" {
						return slog.Attr{}
					}
					return attr
				},
			}))
	}

	if ncfg.LogPath != "" {
		err := os.MkdirAll(path.Dir(ncfg.LogPath), 0600)
		if err != nil {
			return nil, err
		}
		f, err := os.OpenFile(ncfg.LogPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
		if err != nil {
			return nil, err
		}
		handlers = append(handlers, slog.NewTextHandler(f, &slog.HandlerOptions{Level: logLevel}))
	}

	logger := slog.New(
		slogmulti.Fanout(handlers...))

	if ncfg.InterfaceName == "" {
		ncfg.InterfaceName = "nylon"
	}

	n := &Nylon{
		Trace:          &NylonTrace{},
		RouterTunables: rt,
		NylonOptions:   opts,
		ConfigState: state.ConfigState{
			CentralCfg: *runtimeCfg,
			LocalCfg:   ncfg,
		},
		Context:          ctx,
		Cancel:           cancel,
		DispatchChannel:  dispatch,
		Log:              logger,
		ConfigPath:       configPath,
		AuxConfig:        aux,
		DNSResolver:      dnsResolver,
		EndpointResolver: state.NewEndpointResolver(dnsResolver),
		peerHandles:      make(map[state.NodeId]map[polyamide.Transport]polyamide.Peer),
	}
	if supplied != nil {
		n.useRuntime(*supplied)
	}

	attached = true
	n.Log.Info("init modules")

	err = n.Init()
	if err != nil {
		n.Cancel(err)
		_ = n.Cleanup()
		return nil, err
	}
	return n, nil
}

func (n *Nylon) Init() error {
	n.Log.Debug("init nylon")

	err := n.Trace.Init(n)
	if err != nil {
		return err
	}
	err = n.InitRouter()
	if err != nil {
		return err
	}

	if n.AppliedSystem.Peers == nil {
		n.AppliedSystem.Peers = make(map[state.NodeId]state.NyPublicKey)
	}
	err = n.reconcileRouterState(&n.CentralCfg)
	if err != nil {
		return err
	}

	n.PingBuf = ttlcache.New[uint64, EpPing](
		ttlcache.WithTTL[uint64, EpPing](5*time.Second),
		ttlcache.WithDisableTouchOnHit[uint64, EpPing](),
	)
	go n.PingBuf.Start()

	n.RepeatTask(func() error {
		return nylonGc(n)
	}, n.GcDelay)

	err = n.initTransport()
	if err != nil {
		return err
	}

	// endpoint probing
	n.RepeatTask(func() error {
		return n.probeLinks(true)
	}, n.ProbeDelay)
	n.RepeatTask(func() error {
		// refresh dynamic endpoints
		seen := make(map[string]struct{})
		for _, neigh := range n.RouterState.Neighbours {
			for _, ep := range neigh.Eps {
				address := ep.AsNylonEndpoint().Address
				if _, ok := seen[address]; ok {
					continue
				}
				seen[address] = struct{}{}
				go func() {
					_, err := n.EndpointResolver.Resolve(address, n.EndpointResolveExpiry)
					if err != nil {
						n.Log.Debug("failed to resolve endpoint", "ep", address, "err", err.Error())
					}
				}()
			}
		}
		return nil
	}, n.EndpointResolveDelay)
	n.RepeatTask(func() error {
		return n.probeLinks(false)
	}, n.ProbeRecoveryDelay)
	n.RepeatTask(func() error {
		return n.probeNew()
	}, n.ProbeDiscoveryDelay)

	n.reconcileAdvertisedPrefixes(&n.CentralCfg)

	err = n.initPassiveClient()
	if err != nil {
		return err
	}

	// check for central config updates
	if n.CentralCfg.Dist != nil {
		for _, repo := range n.CentralCfg.Dist.Repos {
			n.Log.Info("config source", "repo", repo)
		}
		n.RepeatTask(func() error { return checkForConfigUpdates(n) }, n.CentralUpdateDelay)
	}
	return nil
}

var errShutdownSignal = errors.New("received shutdown signal")

func (n *Nylon) Start() error {
	n.Log.Info("init modules complete")

	if err := n.startObservability(); err != nil {
		return err
	}

	n.Log.Info("Nylon has been initialized. To gracefully exit, send SIGINT or Ctrl+C.")

	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		select {
		case _ = <-c:
			n.Cancel(errShutdownSignal)
		case <-n.Context.Done():
			return
		}
	}()

	err := n.mainLoop()
	if err != nil {
		return err
	}
	return nil
}

func (n *Nylon) Stop() {
	n.cleanupOnce.Do(func() {
		n.Cancel(context.Canceled)
		if n.Context.Err() == nil {
			select {
			case n.DispatchChannel <- nil: // instead of close(), which can cause a data race
			case <-n.Context.Done():
			}
		}
	})
}

func (n *Nylon) mainLoop() error {
	n.Log.Debug("started main loop")
	for {
		select {
		case fun := <-n.DispatchChannel:
			if fun == nil {
				goto endLoop
			}
			//n.Log.Debug("start")
			start := time.Now()
			err := fun()
			if err != nil {
				n.Log.Error("error occurred during dispatch: ", "error", err)
				n.Cancel(err)
			}
			elapsed := time.Since(start)
			perf.DispatchLatency.Add(float64(elapsed.Microseconds()))
			if elapsed > time.Millisecond*4 {
				n.Log.Warn("dispatch took a long time!", "fun", runtime.FuncForPC(reflect.ValueOf(fun).Pointer()).Name(), "elapsed", elapsed, "len", len(n.DispatchChannel))
			}
			//n.Log.Debug("done", "elapsed", elapsed)
		case <-n.Context.Done():
			goto endLoop
		}
	}
endLoop:
	n.Log.Info("stopped main loop", "reason", context.Cause(n.Context).Error())
	n.Stop()
	n.Log.Info("cleaning up modules")
	err := n.Cleanup()
	if err != nil {
		n.Log.Error("error occurred during Stop: ", "error", err)
	}
	n.Log.Info("stopped")
	// report fatal errors so the process exits non-zero
	cause := context.Cause(n.Context)
	if errors.Is(cause, context.Canceled) || errors.Is(cause, errShutdownSignal) {
		return nil
	}
	return cause
}

func (n *Nylon) Cleanup() error {
	n.resourceCleanup.Do(func() { n.resourceCleanupErr = n.cleanup() })
	return n.resourceCleanupErr
}

func (n *Nylon) cleanup() error {
	n.Cancel(context.Canceled)
	if n.observability != nil {
		n.observability.close()
	}
	if n.PingBuf != nil {
		n.PingBuf.Stop()
	}
	for _, health := range n.prefixHealth {
		health.monitor.Stop()
	}

	err := n.cleanupTransport()
	n.CleanupRouter()
	if n.Trace != nil && n.Trace.Broadcaster != nil {
		_ = n.Trace.Cleanup()
	}
	return err
}
