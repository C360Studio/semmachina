// Command bellweather-surface-stack starts the paid Bellweather engine and its
// real SemEngine read surface for a separate same-origin browser acceptance run.
package main

import (
	"bytes"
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
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/c360studio/semengine/component"
	ssconfig "github.com/c360studio/semengine/config"
	graphgateway "github.com/c360studio/semengine/gateway/graph-gateway"
	"github.com/c360studio/semengine/natsclient"
	sepayloadregistry "github.com/c360studio/semengine/payloadregistry"
	graphquery "github.com/c360studio/semengine/processor/graph-query"
	"github.com/c360studio/semengine/service"
	"github.com/c360studio/semengine/types"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/c360studio/semmachina/internal/boot"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/vocabulary"
	"github.com/c360studio/semmachina/internal/world"
)

const (
	defaultConfigPath = "configs/instance.gemini35-flash-lite.bellweather.example.json"
	defaultWorldPath  = "fixtures/worlds/bellweather-maze"
	natsImage         = "nats:2.15.3-alpine"
)

type options struct {
	configPath, worldPath                 string
	playerAddr, graphAddr, diagnosticAddr string
}

type manifest struct {
	Status              string `json:"status"`
	PlayerWebSocketURL  string `json:"player_websocket_url"`
	GraphQLURL          string `json:"graphql_url"`
	DiagnosticsURL      string `json:"diagnostics_url"`
	WorldPrefix         string `json:"world_prefix"`
	WorldTemplate       string `json:"world_template"`
	PlayerID            string `json:"player_id"`
	ReadinessLocationID string `json:"readiness_location_id"`
	CampaignID          string `json:"campaign_id"`
}

// httpRouteRegistrar matches SemEngine's single-method gateway registration
// seam (service/service_manager_http.go), since graph-gateway does not
// implement OpenAPISpec.
type httpRouteRegistrar interface {
	RegisterHTTPHandlers(prefix string, mux *http.ServeMux)
}

type readSurfaceHandle struct {
	manager       componentStopper
	configManager componentStopper
	server        diagnosticServer
	serveErrors   <-chan error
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
	if err := validateOptions(opts); err != nil {
		return err
	}

	engineLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg, packageRoot, pkg, err := loadConfig(opts.configPath, opts.worldPath, engineLogger)
	if err != nil {
		return fmt.Errorf("load world binding: %w", err)
	}
	defer packageRoot.Close() //nolint:errcheck
	requiredKeys, err := requiredAPIKeyEnvVars(cfg)
	if err != nil {
		return fmt.Errorf("validate instance model credentials: %w", err)
	}
	if err := requirePaidOptIn(os.Getenv, requiredKeys); err != nil {
		return err
	}

	natsURL, stopNATS, err := startFreshNATS(ctx)
	if err != nil {
		return fmt.Errorf("start fresh NATS broker: %w", err)
	}
	defer stopNATS()
	cfg.NATSURL = natsURL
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

	surfaceClient, closeSurfaceClient, err := connectSurfaceClient(runtimeCtx, natsURL, engineLogger)
	if err != nil {
		return err
	}
	defer closeSurfaceClient()

	surface, err := startReadSurface(runtimeCtx, surfaceClient, cfg.Org, cfg.WorldNS,
		opts.graphAddr, engineLogger)
	if err != nil {
		return err
	}
	defer stopReadSurface(surface)

	platform := resolvedPlatform(cfg.Platform)
	worldPrefix := strings.Join([]string{cfg.Org, platform, cfg.WorldNS}, ".")
	locationPrefix := worldPrefix + "." + vocabulary.DomainWorld + "." + string(vocabulary.EntityKindLocation)
	locationID, caseID, worldTemplate, err := resolveWorldSurfaceMetadata(
		pkg, cfg.Org, platform, cfg.WorldNS, engine.SceneID(),
	)
	if err != nil {
		return fmt.Errorf("resolve world surface metadata: %w", err)
	}
	graphqlURL := "http://" + opts.graphAddr + "/graphql"
	if err := awaitGraphQL(runtimeCtx, graphqlURL, worldPrefix, locationPrefix, locationID); err != nil {
		return fmt.Errorf("SemEngine GraphQL readiness: %w", err)
	}

	observer, err := newProductionObserver(surfaceClient, engine)
	if err != nil {
		return fmt.Errorf("open authoritative observer: %w", err)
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

	ready := buildReadyManifest(
		opts, cfg.Socket.Path, graphqlURL, worldPrefix, worldTemplate,
		engine.PlayerID(), locationID, engine.CampaignID(),
	)
	if err := json.NewEncoder(os.Stdout).Encode(ready); err != nil {
		return fmt.Errorf("write ready manifest: %w", err)
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-surface.serveErrors:
		return err
	case err := <-diagnosticErrors:
		return err
	case <-runtimeCtx.Done():
		if ctx.Err() != nil {
			return nil
		}
		return context.Cause(runtimeCtx)
	}
}

func startFreshNATS(ctx context.Context) (string, func(), error) {
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        natsImage,
			ExposedPorts: []string{"4222/tcp"},
			Cmd:          []string{"-js"},
			WaitingFor:   wait.ForListeningPort("4222/tcp").WithStartupTimeout(30 * time.Second),
		},
		Started: true,
	})
	if err != nil {
		return "", nil, fmt.Errorf("start %s container: %w", natsImage, err)
	}
	host, err := ctr.Host(ctx)
	if err != nil {
		_ = ctr.Terminate(context.Background())
		return "", nil, fmt.Errorf("read NATS container host: %w", err)
	}
	port, err := ctr.MappedPort(ctx, "4222/tcp")
	if err != nil {
		_ = ctr.Terminate(context.Background())
		return "", nil, fmt.Errorf("read NATS container port: %w", err)
	}
	cleanup := func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = ctr.Terminate(stopCtx)
	}
	return fmt.Sprintf("nats://%s:%s", host, port.Port()), cleanup, nil
}

func buildReadyManifest(
	opts options,
	socketPath, graphqlURL, worldPrefix, worldTemplate, playerID, readinessLocationID, campaignID string,
) manifest {
	return manifest{
		Status:              "ready",
		PlayerWebSocketURL:  "ws://" + opts.playerAddr + socketPath,
		GraphQLURL:          graphqlURL,
		DiagnosticsURL:      "http://" + opts.diagnosticAddr,
		WorldPrefix:         worldPrefix,
		WorldTemplate:       worldTemplate,
		PlayerID:            playerID,
		ReadinessLocationID: readinessLocationID,
		CampaignID:          campaignID,
	}
}

func resolveWorldSurfaceMetadata(
	pkg *world.Package,
	org, platform, worldNS, sceneID string,
) (locationID, caseID, worldTemplate string, err error) {
	if pkg == nil {
		return "", "", "", errors.New("world package is nil")
	}
	lastDot := strings.LastIndex(sceneID, ".")
	if lastDot < 0 || lastDot == len(sceneID)-1 {
		return "", "", "", fmt.Errorf("invalid active scene entity ID %q", sceneID)
	}
	sceneLocalID := sceneID[lastDot+1:]
	var locationLocalID string
	for _, entity := range pkg.Entities {
		if entity.Kind != vocabulary.EntityKindScene || entity.LocalID != sceneLocalID {
			continue
		}
		for _, fact := range entity.Facts {
			if fact.Predicate == vocabulary.SceneLocationCurrent && fact.LocalRef != "" {
				locationLocalID = fact.LocalRef
				break
			}
		}
		break
	}
	if locationLocalID == "" {
		return "", "", "", fmt.Errorf("active scene %q declares no %s location", sceneLocalID, vocabulary.SceneLocationCurrent)
	}
	locationID, err = vocabulary.ComposeEntityID(
		org, platform, worldNS,
		vocabulary.DomainWorld, string(vocabulary.EntityKindLocation), locationLocalID,
	)
	if err != nil {
		return "", "", "", fmt.Errorf("compose readiness location: %w", err)
	}
	if pkg.Mystery != nil && pkg.Mystery.ID != "" {
		caseID, err = vocabulary.ComposeEntityID(
			org, platform, worldNS,
			vocabulary.DomainMystery, string(vocabulary.EntityKindCase), pkg.Mystery.ID,
		)
		if err != nil {
			return "", "", "", fmt.Errorf("compose case identity: %w", err)
		}
	}
	return locationID, caseID, pkg.Manifest.ID, nil
}

var validAPIKeyEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// requiredAPIKeyEnvVars extracts every endpoint's verbatim api_key_env name
// without trimming so startup validation matches semengine model.ResolveEndpoint's
// verbatim os.Getenv(ep.APIKeyEnv) lookup. Non-empty names containing whitespace
// or invalid env-var characters fail closed.
func requiredAPIKeyEnvVars(cfg boot.Config) ([]string, error) {
	if cfg.Models == nil {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(cfg.Models.Endpoints))
	names := make([]string, 0, len(cfg.Models.Endpoints))
	endpointNames := make([]string, 0, len(cfg.Models.Endpoints))
	for name := range cfg.Models.Endpoints {
		endpointNames = append(endpointNames, name)
	}
	slices.Sort(endpointNames)
	for _, endpointName := range endpointNames {
		endpoint := cfg.Models.Endpoints[endpointName]
		if endpoint == nil || endpoint.APIKeyEnv == "" {
			continue
		}
		if !validAPIKeyEnvName.MatchString(endpoint.APIKeyEnv) {
			return nil, fmt.Errorf("endpoint %q has invalid api_key_env %q", endpointName, endpoint.APIKeyEnv)
		}
		if _, exists := seen[endpoint.APIKeyEnv]; exists {
			continue
		}
		seen[endpoint.APIKeyEnv] = struct{}{}
		names = append(names, endpoint.APIKeyEnv)
	}
	slices.Sort(names)
	return names, nil
}

// validateInstanceConfigJSON enforces cross-language JSON key rules on the raw
// instance config before boot.LoadConfig runs:
//   - Go struct objects (root, player, model_registry, and each endpoint struct)
//     must use ASCII-only field names (preventing Unicode simple case-folding
//     divergence such as U+017F -> 's' or U+212A -> 'k' between Go's
//     encoding/json and Node's launcher) and reject exact duplicates or
//     ASCII case-colliding aliases.
//   - Map objects (model_registry.endpoints) preserve case-sensitive operator
//     endpoint names (e.g. "Main" and "main" are distinct) and reject only
//     exact duplicate raw JSON keys.
func validateInstanceConfigJSON(raw []byte) error {
	root, err := decodeRawJSONObject(raw, "instance config", true)
	if err != nil {
		return err
	}
	if playerRaw, ok := root["player"]; ok && !isJSONNull(playerRaw) {
		if _, err := decodeRawJSONObject(playerRaw, "player", true); err != nil {
			return err
		}
	}
	if registryRaw, ok := root["model_registry"]; ok && !isJSONNull(registryRaw) {
		registryObj, err := decodeRawJSONObject(registryRaw, "model_registry", true)
		if err != nil {
			return err
		}
		if endpointsRaw, ok := registryObj["endpoints"]; ok && !isJSONNull(endpointsRaw) {
			endpointsObj, err := decodeRawJSONObject(endpointsRaw, "model_registry.endpoints", false)
			if err != nil {
				return err
			}
			for endpointName, epRaw := range endpointsObj {
				if isJSONNull(epRaw) {
					continue
				}
				if _, err := decodeRawJSONObject(epRaw, "model_registry.endpoints."+endpointName, true); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func decodeRawJSONObject(raw []byte, label string, structKeys bool) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", label, err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, fmt.Errorf("%s must be a JSON object", label)
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("%s key malformed: %w", label, err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, fmt.Errorf("%s key must be a string", label)
		}
		canonicalKey := key
		if structKeys {
			if !isASCIIString(key) {
				return nil, fmt.Errorf("%s contains non-ASCII field name %q", label, key)
			}
			canonicalKey = strings.ToLower(key)
		}
		if _, exists := fields[canonicalKey]; exists {
			if structKeys {
				return nil, fmt.Errorf("%s contains ambiguous alias for field %q", label, canonicalKey)
			}
			return nil, fmt.Errorf("%s contains duplicate key %q", label, canonicalKey)
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, fmt.Errorf("%s.%s malformed: %w", label, key, err)
		}
		fields[canonicalKey] = val
	}
	endTok, err := dec.Token()
	if err != nil || endTok != json.Delim('}') {
		return nil, fmt.Errorf("%s is malformed", label)
	}
	if extraTok, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("%s has unexpected trailing token %v", label, extraTok)
	}
	return fields, nil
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

func requirePaidOptIn(getenv func(string) string, requiredKeyEnvs []string) error {
	if getenv("SEMMACHINA_PAID_SMOKE") != "1" {
		return errors.New("paid smoke is disabled; set SEMMACHINA_PAID_SMOKE=1 explicitly")
	}
	for _, envName := range requiredKeyEnvs {
		if strings.TrimSpace(getenv(envName)) == "" {
			return fmt.Errorf("%s is empty", envName)
		}
	}
	return nil
}

func loadConfig(configPath, worldPath string, logger *slog.Logger) (boot.Config, *world.PackageDirectory, *world.Package, error) {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return boot.Config{}, nil, nil, fmt.Errorf("read instance file: %w", err)
	}
	if err := validateInstanceConfigJSON(raw); err != nil {
		return boot.Config{}, nil, nil, err
	}
	cfg, err := boot.LoadConfig(raw)
	if err != nil {
		return boot.Config{}, nil, nil, err
	}
	registry := sepayloadregistry.New()
	if err := payload.RegisterAllPayloads(registry); err != nil {
		return boot.Config{}, nil, nil, err
	}
	if err := vocabulary.RegisterPredicates(); err != nil {
		return boot.Config{}, nil, nil, err
	}
	packageRoot, err := world.OpenPackageDirectory(worldPath)
	if err != nil {
		return boot.Config{}, nil, nil, err
	}
	if _, err := fs.Stat(packageRoot, world.ManifestFile); err != nil {
		_ = packageRoot.Close()
		return boot.Config{}, nil, nil, err
	}
	pkg, err := world.LoadPackage(packageRoot, world.LoadOptions{})
	if err != nil {
		_ = packageRoot.Close()
		return boot.Config{}, nil, nil, err
	}
	cfg.Registry, cfg.World, cfg.Logger = registry, packageRoot, logger
	return cfg, packageRoot, pkg, nil
}

func startReadSurface(ctx context.Context, client *natsclient.Client,
	org, worldNS, graphAddr string, logger *slog.Logger) (*readSurfaceHandle, error) {
	queryCfg := graphquery.DefaultConfig()
	queryRaw, err := json.Marshal(queryCfg)
	if err != nil {
		return nil, fmt.Errorf("encode graph-query: %w", err)
	}

	gatewayCfg := graphgateway.DefaultConfig()
	gatewayRaw, err := json.Marshal(gatewayCfg)
	if err != nil {
		return nil, fmt.Errorf("encode graph-gateway: %w", err)
	}
	componentRegistry := component.NewRegistry()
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
	if err := configManager.Start(ctx); err != nil {
		return nil, fmt.Errorf("start read-surface config manager: %w", err)
	}
	stopConfigManager := func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = configManager.Stop(stopCtx)
	}

	platformCfg := configManager.GetConfig().Get().Platform
	constructed, err := service.NewComponentManager(nil, &service.Dependencies{
		NATSClient: client, Logger: logger,
		Platform: types.PlatformMeta{Org: platformCfg.Org, Platform: platformCfg.ID},
		Manager:  configManager, ComponentRegistry: componentRegistry,
	})
	if err != nil {
		stopConfigManager()
		return nil, fmt.Errorf("build read-surface component manager: %w", err)
	}
	manager, ok := constructed.(*service.ComponentManager)
	if !ok {
		stopConfigManager()
		return nil, fmt.Errorf("read-surface constructor returned %T", constructed)
	}
	if len(manager.GetComponentStatus()) != 2 {
		stopConfigManager()
		return nil, fmt.Errorf("read-surface manager did not admit both configured components")
	}

	services := service.NewServiceManager(service.NewServiceRegistry())
	if err := services.RegisterInstance("component-manager", manager); err != nil {
		stopConfigManager()
		return nil, fmt.Errorf("register read-surface component manager: %w", err)
	}
	mux, err := mountSingleGatewayHandler(services)
	if err != nil {
		stopConfigManager()
		return nil, err
	}

	if err := manager.Start(ctx); err != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = manager.Stop(stopCtx)
		cancel()
		stopConfigManager()
		return nil, fmt.Errorf("start read-surface component manager: %w", err)
	}

	listener, err := net.Listen("tcp", graphAddr)
	if err != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = manager.Stop(stopCtx)
		cancel()
		stopConfigManager()
		return nil, fmt.Errorf("bind GraphQL endpoint: %w", err)
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	serveErrors := make(chan error, 1)
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErrors <- fmt.Errorf("GraphQL server stopped: %w", err)
		}
	}()
	return &readSurfaceHandle{
		manager:       manager,
		configManager: configManager,
		server:        server,
		serveErrors:   serveErrors,
	}, nil
}

func mountSingleGatewayHandler(services *service.Manager) (*http.ServeMux, error) {
	registrars := service.ComponentsImplementing[httpRouteRegistrar](services)
	if len(registrars) != 1 {
		return nil, fmt.Errorf("read-surface manager admitted %d HTTP route registrars, want 1", len(registrars))
	}
	mux := http.NewServeMux()
	registrars[0].RegisterHTTPHandlers("", mux)
	return mux, nil
}

func componentConfig(name string, kind types.ComponentType, raw json.RawMessage) types.ComponentConfig {
	return types.ComponentConfig{Type: kind, Name: name, Enabled: true, Config: raw}
}

type componentStopper interface{ Stop(context.Context) error }

func stopReadSurface(handle *readSurfaceHandle) {
	if handle == nil {
		return
	}
	if handle.server != nil {
		shutdownDiagnostic(handle.server, 5*time.Second)
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if handle.manager != nil {
		_ = handle.manager.Stop(stopCtx)
	}
	if handle.configManager != nil {
		_ = handle.configManager.Stop(stopCtx)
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

func connectSurfaceClient(ctx context.Context, url string, logger *slog.Logger) (*natsclient.Client, func(), error) {
	client, err := natsclient.NewClient(url, natsclient.WithName("bellweather-surface"), natsclient.WithLogger(logger))
	if err != nil {
		return nil, nil, fmt.Errorf("build SemEngine surface client: %w", err)
	}
	if err := client.Connect(ctx); err != nil {
		return nil, nil, fmt.Errorf("connect SemEngine surface client: %w", err)
	}
	closeFn := func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = client.Close(closeCtx)
	}
	return client, closeFn, nil
}
