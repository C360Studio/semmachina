//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/pkg/errs"

	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/testinfra"
	"github.com/c360studio/semmachina/internal/vocabulary"
	"github.com/c360studio/semmachina/internal/world"
)

func TestMain(m *testing.M) { os.Exit(testinfra.RunTests(m)) }

const (
	warmupWorldOrg       = "c360"
	warmupWorldPlatform  = "dep1"
	warmupWorldNamespace = "warmup"
	warmupTemplateID     = "bellweather-maze"
	warmupLocationLocal  = "fete-green-place"
	warmupLocationLabel  = "Bellweather Fete Green Place"
)

// spec: world-graph-projection / Transient index readiness has an accessible explicit retry
// spec: runtime-composition / Read surface composes SemEngine graph-query and strict graph-gateway without semstreams
func TestIntegration_ReadSurfaceGatewayIndexNotReadyAndPermanentRefusals(t *testing.T) {
	harness := testinfra.Require(t)

	worldPrefix := strings.Join([]string{warmupWorldOrg, warmupWorldPlatform, warmupWorldNamespace}, ".")
	locationPrefix := worldPrefix + "." + vocabulary.DomainWorld + "." + string(vocabulary.EntityKindLocation)
	locationID, err := vocabulary.ComposeEntityID(
		warmupWorldOrg, warmupWorldPlatform, warmupWorldNamespace,
		vocabulary.DomainWorld, string(vocabulary.EntityKindLocation), warmupLocationLocal,
	)
	if err != nil {
		t.Fatalf("compose warmup location ID: %v", err)
	}

	materializeWarmupLocation(t, harness, locationID, warmupLocationLabel)

	var mode atomic.Value
	mode.Store("index_not_ready")

	outgoingSubject := queryVerbSubject(t, graph.ResponderGraphIndex, "outgoing")
	sub, err := harness.Client.SubscribeForRequests(t.Context(), outgoingSubject, func(_ context.Context, _ []byte) ([]byte, error) {
		switch mode.Load().(string) {
		case "index_not_ready":
			return nil, errs.ClassifiedCode(errs.ErrorTransient, graph.ErrorCodeIndexNotReady, errors.New("index warming up"))
		case "invalid_request":
			return nil, errs.ClassifiedCode(errs.ErrorInvalid, graph.ErrorCodeInvalidRequest, errors.New("bad pathSearch argument canary"))
		case "internal":
			return nil, errs.ClassifiedCode(errs.ErrorTransient, graph.ErrorCodeInternal, errors.New("internal-secret-canary /var/lib/graph"))
		case "fatal":
			return nil, errors.New("fatal-secret-canary /var/lib/graph")
		case "ready":
			envelope := graph.QueryResponse[graph.OutgoingRelationshipsData]{
				Data:            graph.OutgoingRelationshipsData{Relationships: []graph.OutgoingEntry{}},
				IndexedRevision: 1,
				Producer:        graph.ResponderGraphIndex,
				Timestamp:       time.Now().UTC(),
			}
			return json.Marshal(envelope)
		default:
			return nil, errs.ClassifiedCode(errs.ErrorInvalid, graph.ErrorCodeInvalidRequest, errors.New("unknown test mode"))
		}
	})
	if err != nil {
		t.Fatalf("subscribe %s: %v", outgoingSubject, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })

	graphAddr := freeLoopbackAddr(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	surface, err := startReadSurface(t.Context(), harness.Client, warmupWorldOrg, warmupWorldNamespace, graphAddr, logger)
	if err != nil {
		t.Fatalf("startReadSurface: %v", err)
	}
	t.Cleanup(func() { stopReadSurface(surface) })

	graphqlURL := "http://" + graphAddr + "/graphql"
	awaitPrefixReady(t, graphqlURL, locationPrefix, locationID)

	pathQuery := `query($startEntity:String!){pathSearch(startEntity:$startEntity,direction:"outgoing",maxDepth:1,maxNodes:500){entities{id depth} paths{from predicate to} truncated}}`
	pathVars := map[string]any{"startEntity": locationID}

	t.Run("index_not_ready warmup refusal preserves transient code", func(t *testing.T) {
		mode.Store("index_not_ready")
		status, raw, envelope := postRawGraphQL(t, graphqlURL, pathQuery, pathVars)
		if status != http.StatusOK {
			t.Fatalf("HTTP status = %d, want 200; body = %s", status, raw)
		}
		if envelope.Data["pathSearch"] != nil {
			t.Fatalf("data.pathSearch = %#v, want null; body = %s", envelope.Data["pathSearch"], raw)
		}
		if len(envelope.Errors) != 1 {
			t.Fatalf("errors count = %d, want 1; body = %s", len(envelope.Errors), raw)
		}
		ext := envelope.Errors[0].Extensions
		if ext["class"] != "transient" || ext["code"] != graph.ErrorCodeIndexNotReady {
			t.Fatalf("errors[0].extensions = %#v, want class=transient code=%s", ext, graph.ErrorCodeIndexNotReady)
		}
		if err := probeGraphQL(t.Context(), graphqlURL, worldPrefix, locationPrefix, locationID); err == nil {
			t.Fatal("probeGraphQL() accepted index_not_ready warmup refusal")
		}
	})

	t.Run("permanent invalid_request refusal keeps invalid classification", func(t *testing.T) {
		mode.Store("invalid_request")
		status, raw, envelope := postRawGraphQL(t, graphqlURL, pathQuery, pathVars)
		if status != http.StatusOK {
			t.Fatalf("HTTP status = %d, want 200; body = %s", status, raw)
		}
		if len(envelope.Errors) != 1 {
			t.Fatalf("errors count = %d, want 1; body = %s", len(envelope.Errors), raw)
		}
		ext := envelope.Errors[0].Extensions
		if ext["class"] != "invalid" || ext["code"] != graph.ErrorCodeInvalidRequest {
			t.Fatalf("errors[0].extensions = %#v, want class=invalid code=%s", ext, graph.ErrorCodeInvalidRequest)
		}
	})

	t.Run("internal refusal keeps internal code and redacts responder text", func(t *testing.T) {
		mode.Store("internal")
		status, raw, envelope := postRawGraphQL(t, graphqlURL, pathQuery, pathVars)
		if status != http.StatusOK {
			t.Fatalf("HTTP status = %d, want 200; body = %s", status, raw)
		}
		if strings.Contains(raw, "internal-secret-canary") {
			t.Fatalf("gateway disclosed internal responder detail: %s", raw)
		}
		if len(envelope.Errors) != 1 {
			t.Fatalf("errors count = %d, want 1; body = %s", len(envelope.Errors), raw)
		}
		ext := envelope.Errors[0].Extensions
		if ext["class"] != "transient" || ext["code"] != graph.ErrorCodeInternal {
			t.Fatalf("errors[0].extensions = %#v, want class=transient code=%s", ext, graph.ErrorCodeInternal)
		}
	})

	t.Run("unclassified fatal error is never labeled index_not_ready and redacts detail", func(t *testing.T) {
		mode.Store("fatal")
		status, raw, envelope := postRawGraphQL(t, graphqlURL, pathQuery, pathVars)
		if status != http.StatusOK {
			t.Fatalf("HTTP status = %d, want 200; body = %s", status, raw)
		}
		if strings.Contains(raw, "fatal-secret-canary") {
			t.Fatalf("gateway disclosed unclassified responder detail: %s", raw)
		}
		if len(envelope.Errors) != 1 {
			t.Fatalf("errors count = %d, want 1; body = %s", len(envelope.Errors), raw)
		}
		ext := envelope.Errors[0].Extensions
		if ext["code"] == graph.ErrorCodeIndexNotReady {
			t.Fatalf("unclassified failure mislabeled as index_not_ready: %#v", ext)
		}
	})

	t.Run("warmup completion recovers pathSearch and readiness probe", func(t *testing.T) {
		mode.Store("ready")
		if err := probeGraphQL(t.Context(), graphqlURL, worldPrefix, locationPrefix, locationID); err != nil {
			t.Fatalf("probeGraphQL() after warmup = %v", err)
		}
	})

	if handoffPath := os.Getenv("SEMMACHINA_GATEWAY_WARMUP_HANDOFF_FILE"); handoffPath != "" {
		serveExternalWarmupHandoff(t, handoffPath, graphqlURL, &mode)
	}
}

func materializeWarmupLocation(t *testing.T, harness *testinfra.Harness, locationID, label string) {
	t.Helper()
	at := time.Now().UTC()
	entity := &payload.WorldEntity{
		ID:       locationID,
		Kind:     vocabulary.EntityKindLocation,
		Template: payload.TemplateRef{ID: warmupTemplateID, Version: "test", LocalID: warmupLocationLocal},
		Facts: []payload.WorldFact{
			{Predicate: vocabulary.WorldEntityName, Object: label},
		},
		RecordedAt: at,
	}
	wire, err := json.Marshal(message.NewBaseMessage(
		entity.Schema(), entity, "integration-surface-warmup", message.WithTime(at)))
	if err != nil {
		t.Fatalf("encode warmup location: %v", err)
	}
	if _, err := harness.Client.PublishToStreamWithAck(t.Context(), world.DefaultImportSubject, wire); err != nil {
		t.Fatalf("publish warmup location: %v", err)
	}
	harness.AwaitEntity(t, locationID)
}

func queryVerbSubject(t *testing.T, responder, name string) string {
	t.Helper()
	for _, verb := range graph.QueryVerbs() {
		if verb.Responder == responder && verb.Name == name {
			return verb.Subject
		}
	}
	t.Fatalf("graph.QueryVerbs declares no %s verb %q", responder, name)
	return ""
}

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve loopback port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func awaitPrefixReady(t *testing.T, endpoint, locationPrefix, locationID string) {
	t.Helper()
	query := `query($prefix:String!,$cursor:String){entitiesByPrefix(prefix:$prefix,limit:10,cursor:$cursor){entities{id} next_cursor}}`
	deadline := time.Now().Add(15 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		status, raw, env := postRawGraphQL(t, endpoint, query, map[string]any{"prefix": locationPrefix, "cursor": ""})
		last = raw
		if status == http.StatusOK && len(env.Errors) == 0 && strings.Contains(raw, locationID) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("entitiesByPrefix did not return %s before deadline; last=%s", locationID, last)
}

type rawGraphQLEnvelope struct {
	Data   map[string]any `json:"data"`
	Errors []struct {
		Message    string         `json:"message"`
		Path       []any          `json:"path"`
		Extensions map[string]any `json:"extensions"`
	} `json:"errors"`
}

func postRawGraphQL(t *testing.T, endpoint, query string, variables map[string]any) (int, string, rawGraphQLEnvelope) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		t.Fatalf("marshal GraphQL request: %v", err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build GraphQL request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", endpoint, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxProbeBody+1))
	if err != nil {
		t.Fatalf("read GraphQL response: %v", err)
	}
	var env rawGraphQLEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode GraphQL response %q: %v", string(raw), err)
	}
	return resp.StatusCode, string(raw), env
}

func serveExternalWarmupHandoff(t *testing.T, handoffPath, graphqlURL string, mode *atomic.Value) {
	t.Helper()
	done := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/mode", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 128))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		next := strings.TrimSpace(string(raw))
		switch next {
		case "index_not_ready", "invalid_request", "internal", "fatal", "ready":
			mode.Store(next)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	mux.HandleFunc("/done", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		select {
		case <-done:
		default:
			close(done)
		}
		w.WriteHeader(http.StatusNoContent)
	})

	control := httptest.NewServer(mux)
	defer control.Close()

	handoff, err := json.Marshal(map[string]string{
		"graphql_url": graphqlURL,
		"control_url": control.URL,
	})
	if err != nil {
		t.Fatalf("marshal warmup handoff: %v", err)
	}
	tmpPath := handoffPath + ".tmp"
	if err := os.WriteFile(tmpPath, handoff, 0o600); err != nil {
		t.Fatalf("write warmup handoff temp file: %v", err)
	}
	if err := os.Rename(tmpPath, handoffPath); err != nil {
		t.Fatalf("publish warmup handoff file: %v", err)
	}

	timer := time.NewTimer(60 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
	case <-t.Context().Done():
		t.Fatal("warmup handoff canceled before external caller signaled /done")
	case <-timer.C:
		t.Fatal("warmup handoff timed out waiting for external caller to signal /done")
	}
}
