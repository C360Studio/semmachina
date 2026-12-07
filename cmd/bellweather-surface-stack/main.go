// Command bellweather-surface-stack starts the paid Bellweather engine and its
// real beta.160 read surface for a separate same-origin browser acceptance run.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	senats "github.com/c360studio/semengine/natsclient"
	sepayloadregistry "github.com/c360studio/semengine/payloadregistry"
	"github.com/c360studio/semstreams/component"
	ssconfig "github.com/c360studio/semstreams/config"
	graphgateway "github.com/c360studio/semstreams/gateway/graph-gateway"
	"github.com/c360studio/semstreams/natsclient"
	"github.com/c360studio/semstreams/payloadregistry"
	graphquery "github.com/c360studio/semstreams/processor/graph-query"
	"github.com/c360studio/semstreams/service"
	"github.com/c360studio/semstreams/types"

	"github.com/c360studio/semmachina/internal/boot"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/vocabulary"
	"github.com/c360studio/semmachina/internal/world"
)

const (
	defaultConfigPath = "configs/instance.gemini35-flash-lite.bellweather.example.json"
	defaultWorldPath  = "fixtures/worlds/bellweather-maze"
	templateID        = "bellweather-maze"
)

type options struct {
	configPath, worldPath                 string
	playerAddr, graphAddr, diagnosticAddr string
}

type manifest struct {
	Status             string `json:"status"`
	PlayerWebSocketURL string `json:"player_websocket_url"`
	GraphQLURL         string `json:"graphql_url"`
	DiagnosticsURL     string `json:"diagnostics_url"`
	WorldPrefix        string `json:"world_prefix"`
	CampaignID         string `json:"campaign_id"`
}

func main() {
	var opts options
	flag.StringVar(&opts.configPath, "config", defaultConfigPath, "Bellweather Gemini instance configuration")
	flag.StringVar(&opts.worldPath, "world", defaultWorldPath, "Bellweather world package directory")
	flag.StringVar(&opts.playerAddr, "player-addr", "127.0.0.1:43101", "explicit loopback player address")
	flag.StringVar(&opts.graphAddr, "graphql-addr", "127.0.0.1:43102", "explicit loopback GraphQL address")
	flag.StringVar(&opts.diagnosticAddr, "diagnostic-addr", "127.0.0.1:43103", "explicit loopback diagnostic address")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, opts); err != nil {
		fmt.Fprintf(os.Stderr, "bellweather surface stack: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, opts options) (runErr error) {
	if err := requirePaidOptIn(os.Getenv); err != nil {
		return err
	}
	if err := validateOptions(opts); err != nil {
		return err
	}

	engineLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	freshNATS, err := natsclient.NewSharedTestClient(
		natsclient.WithJetStream(),
		natsclient.WithNATSVersion("2.14.4"),
		natsclient.WithFileStorage(),
	)
	if err != nil {
		return fmt.Errorf("start fresh NATS broker: %w", err)
	}
	defer freshNATS.Terminate() //nolint:errcheck

	cfg, packageRoot, err := loadConfig(opts.configPath, opts.worldPath, engineLogger)
	if err != nil {
		return fmt.Errorf("load Bellweather binding: %w", err)
	}
	defer packageRoot.Close() //nolint:errcheck
	cfg.NATSURL = freshNATS.URL
	cfg.WorldNS = fmt.Sprintf("%s-%d", cfg.WorldNS, time.Now().UTC().UnixNano())
	cfg.Socket.Addr = opts.playerAddr

	engine, err := boot.New(cfg)
	if err != nil {
		return fmt.Errorf("build engine: %w", err)
	}
	runtimeCtx, cancelRuntime := context.WithCancelCause(ctx)
	engineDone := make(chan struct{})
	go func() {
		err := engine.Run(runtimeCtx)
		if err != nil {
			cancelRuntime(fmt.Errorf("player engine stopped: %w", err))
		} else if ctx.Err() == nil && runtimeCtx.Err() == nil {
			cancelRuntime(errors.New("player engine stopped unexpectedly"))
		}
		close(engineDone)
	}()
	defer func() {
		if err := stopEngineSupervisor(cancelRuntime, engineDone, boot.DefaultStopTimeout); err != nil {
			runErr = errors.Join(runErr, err)
		}
	}()
	if err := awaitEngineReady(runtimeCtx, opts.playerAddr); err != nil {
		return fmt.Errorf("start engine: %w", err)
	}

	queryClient, err := natsclient.NewClient(freshNATS.URL,
		natsclient.WithName("bellweather-surface-query"), natsclient.WithLogger(engineLogger))
	if err != nil {
		return fmt.Errorf("build query client: %w", err)
	}
	if err := queryClient.Connect(runtimeCtx); err != nil {
		return fmt.Errorf("connect query client: %w", err)
	}
	defer closeClient(queryClient)

	legacyPayloads := payloadregistry.New()
	if err := payload.RegisterLegacyPayloads(legacyPayloads); err != nil {
		return fmt.Errorf("register legacy surface payloads: %w", err)
	}
	readSurface, err := startReadSurface(runtimeCtx, queryClient, legacyPayloads, cfg.Org, cfg.WorldNS,
		opts.graphAddr, engineLogger)
	if err != nil {
		return err
	}
	defer stopReadSurface(readSurface)

	seObserverClient, closeObserver, err := connectObserverClient(runtimeCtx, freshNATS.URL, engineLogger)
	if err != nil {
		return err
	}
	defer closeObserver()

	platform := resolvedPlatform(cfg.Platform)
	worldPrefix := strings.Join([]string{cfg.Org, platform, cfg.WorldNS}, ".")
	locationPrefix := worldPrefix + "." + vocabulary.DomainWorld + "." + string(vocabulary.EntityKindLocation)
	locationID, err := vocabulary.ComposeEntityID(cfg.Org, platform, cfg.WorldNS,
		vocabulary.DomainWorld, string(vocabulary.EntityKindLocation), "fete-green-place")
	if err != nil {
		return fmt.Errorf("compose readiness location: %w", err)
	}
	graphqlURL := "http://" + opts.graphAddr + "/graphql"
	if err := awaitGraphQL(runtimeCtx, graphqlURL, locationPrefix, locationID); err != nil {
		return fmt.Errorf("beta.160 GraphQL readiness: %w", err)
	}

	observer, err := newProductionObserver(seObserverClient, engine)
	if err != nil {
		return fmt.Errorf("open authoritative observer: %w", err)
	}
	caseID, err := vocabulary.ComposeEntityID(cfg.Org, platform, cfg.WorldNS,
		vocabulary.DomainMystery, string(vocabulary.EntityKindCase), "bellweather-case")
	if err != nil {
		return fmt.Errorf("compose case identity: %w", err)
	}
	diagnosticListener, err := net.Listen("tcp", opts.diagnosticAddr)
	if err != nil {
		return fmt.Errorf("bind diagnostic endpoint: %w", err)
	}
	diagnosticServer := &http.Server{Handler: diagnosticHandler(observer, worldPrefix, caseID), ReadHeaderTimeout: 5 * time.Second}
	defer shutdownDiagnostic(diagnosticServer, 5*time.Second)
	diagnosticErrors := make(chan error, 1)
	go func() {
		if err := diagnosticServer.Serve(diagnosticListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			diagnosticErrors <- errors.New("diagnostic server stopped")
		}
	}()

	ready := buildReadyManifest(opts, cfg.Socket.Path, graphqlURL, worldPrefix, engine.CampaignID())
	if err := json.NewEncoder(os.Stdout).Encode(ready); err != nil {
		return fmt.Errorf("write ready manifest: %w", err)
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-diagnosticErrors:
		return err
	case <-runtimeCtx.Done():
		if ctx.Err() != nil {
			return nil
		}
		return context.Cause(runtimeCtx)
	}
}

func buildReadyManifest(opts options, socketPath, graphqlURL, worldPrefix, campaignID string) manifest {
	return manifest{
		Status:             "ready",
		PlayerWebSocketURL: "ws://" + opts.playerAddr + socketPath,
		GraphQLURL:         graphqlURL,
		DiagnosticsURL:     "http://" + opts.diagnosticAddr,
		WorldPrefix:        worldPrefix,
		CampaignID:         campaignID,
	}
}

func validateOptions(opts options) error {
	for name, address := range map[string]string{"player": opts.playerAddr, "GraphQL": opts.graphAddr, "diagnostic": opts.diagnosticAddr} {
		host, port, err := net.SplitHostPort(address)
		if err != nil || port == "" || port == "0" {
			return fmt.Errorf("%s address requires an explicit port", name)
		}
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("%s address must use a literal loopback IP", name)
		}
	}
	return nil
}

func requirePaidOptIn(getenv func(string) string) error {
	if getenv("SEMMACHINA_PAID_SMOKE") != "1" {
		return errors.New("paid smoke is disabled; set SEMMACHINA_PAID_SMOKE=1 explicitly")
	}
	if strings.TrimSpace(getenv("GEMINI_API_KEY")) == "" {
		return errors.New("GEMINI_API_KEY is empty")
	}
	return nil
}

func loadConfig(configPath, worldPath string, logger *slog.Logger) (boot.Config, *world.PackageDirectory, error) {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return boot.Config{}, nil, fmt.Errorf("read instance file: %w", err)
	}
	cfg, err := boot.LoadConfig(raw)
	if err != nil {
		return boot.Config{}, nil, err
	}
	registry := sepayloadregistry.New()
	if err := payload.RegisterAllPayloads(registry); err != nil {
		return boot.Config{}, nil, err
	}
	if err := vocabulary.RegisterPredicates(); err != nil {
		return boot.Config{}, nil, err
	}
	packageRoot, err := world.OpenPackageDirectory(worldPath)
	if err != nil {
		return boot.Config{}, nil, err
	}
	if _, err := fs.Stat(packageRoot, world.ManifestFile); err != nil {
		_ = packageRoot.Close()
		return boot.Config{}, nil, err
	}
	cfg.Registry, cfg.World, cfg.Logger = registry, packageRoot, logger
	return cfg, packageRoot, nil
}

func startReadSurface(ctx context.Context, client *natsclient.Client, payloads *payloadregistry.Registry,
	org, worldNS, graphAddr string, logger *slog.Logger) (*service.ComponentManager, error) {
	queryCfg := graphquery.DefaultConfig()
	queryRaw, err := json.Marshal(queryCfg)
	if err != nil {
		return nil, fmt.Errorf("encode graph-query: %w", err)
	}

	gatewayCfg := graphgateway.DefaultConfig()
	gatewayCfg.StandaloneServer, gatewayCfg.BindAddress = true, graphAddr
	gatewayRaw, err := json.Marshal(gatewayCfg)
	if err != nil {
		return nil, fmt.Errorf("encode graph-gateway: %w", err)
	}
	componentRegistry := component.NewRegistry(component.WithLogger(logger))
	if err := graphquery.Register(componentRegistry); err != nil {
		return nil, fmt.Errorf("register graph-query: %w", err)
	}
	if err := graphgateway.Register(componentRegistry); err != nil {
		return nil, fmt.Errorf("register graph-gateway: %w", err)
	}
	configManager, err := ssconfig.NewConfigManager(&ssconfig.Config{
		Version: "1.1.0",
		Platform: ssconfig.PlatformConfig{Org: org, ID: "semmachina-surface-" + worldNS,
			Type: "application", Environment: "acceptance"},
		Components: ssconfig.ComponentConfigs{
			"graph-query":   componentConfig("graph-query", types.ComponentTypeProcessor, queryRaw),
			"graph-gateway": componentConfig("graph-gateway", types.ComponentTypeGateway, gatewayRaw),
		},
	}, client, logger)
	if err != nil {
		return nil, fmt.Errorf("build read-surface config manager: %w", err)
	}
	constructed, err := service.NewComponentManager(json.RawMessage(`{"watch_config":false}`), &service.Dependencies{
		NATSClient: client, Logger: logger,
		Platform: types.PlatformMeta{Org: org, Platform: "semmachina-surface-" + worldNS},
		Manager:  configManager, ComponentRegistry: componentRegistry, PayloadRegistry: payloads,
	})
	if err != nil {
		return nil, fmt.Errorf("build read-surface component manager: %w", err)
	}
	manager, ok := constructed.(*service.ComponentManager)
	if !ok {
		return nil, fmt.Errorf("read-surface constructor returned %T", constructed)
	}
	if len(manager.GetManagedComponents()) != 2 {
		return nil, fmt.Errorf("read-surface manager did not admit both configured components")
	}
	if err := manager.Start(ctx); err != nil {
		_ = manager.Stop(5 * time.Second)
		return nil, fmt.Errorf("start read-surface component manager: %w", err)
	}
	return manager, nil
}

func componentConfig(name string, kind types.ComponentType, raw json.RawMessage) types.ComponentConfig {
	return types.ComponentConfig{Type: kind, Name: name, Enabled: true, Config: raw}
}

type componentStopper interface{ Stop(time.Duration) error }

func stopReadSurface(manager componentStopper) {
	if manager != nil {
		_ = manager.Stop(5 * time.Second)
	}
}

type diagnosticServer interface {
	Shutdown(context.Context) error
	Close() error
}

func shutdownDiagnostic(server diagnosticServer, timeout time.Duration) {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		_ = server.Close()
	}
}

var playerDialContext = (&net.Dialer{Timeout: 250 * time.Millisecond}).DialContext

func awaitEngineReady(ctx context.Context, address string) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		conn, err := playerDialContext(ctx, "tcp", address)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-ticker.C:
		}
	}
}

func stopEngineSupervisor(cancel context.CancelCauseFunc, done <-chan struct{}, timeout time.Duration) error {
	cancel(errors.New("surface stack stopping"))
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		return fmt.Errorf("player engine teardown timeout after %s", timeout)
	}
}

func resolvedPlatform(platform string) string {
	if platform == "" {
		return boot.DefaultPlatform
	}
	return platform
}

func closeClient(client *natsclient.Client) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = client.Close(ctx)
}

func connectObserverClient(ctx context.Context, url string, logger *slog.Logger) (*senats.Client, func(), error) {
	client, err := senats.NewClient(url, senats.WithName("bellweather-surface-observer"), senats.WithLogger(logger))
	if err != nil {
		return nil, nil, fmt.Errorf("build SemEngine observer client: %w", err)
	}
	if err := client.Connect(ctx); err != nil {
		return nil, nil, fmt.Errorf("connect SemEngine observer client: %w", err)
	}
	closeFn := func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = client.Close(closeCtx)
	}
	return client, closeFn, nil
}
