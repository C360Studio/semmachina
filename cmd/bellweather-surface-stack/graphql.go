package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/c360studio/semmachina/internal/vocabulary"
)

const (
	maxProbeBody       = 1 << 20
	maxPathSearchNodes = 500
	maxEntityIDBytes   = 256
)

// surfaceEntityComponent matches web/src/lib/server/deployment-config.ts COMPONENT
// so the Go readiness probe and browser projection agree on every valid entity ID.
var surfaceEntityComponent = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`)

var graphqlHTTPClient = &http.Client{Timeout: 5 * time.Second}

func awaitGraphQL(ctx context.Context, endpoint, worldPrefix, locationPrefix, locationID string) error {
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	var last error
	for {
		err := probeGraphQL(ctx, endpoint, worldPrefix, locationPrefix, locationID)
		if err == nil {
			return nil
		}
		last = err
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-deadline.C:
			return fmt.Errorf("real entity and pathSearch probes did not pass: %w", last)
		case <-ticker.C:
		}
	}
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func decodeRequiredString(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", errors.New("JSON string is absent or null")
	}
	var value string
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return "", errors.New("value is not a JSON string")
	}
	return value, nil
}

func decodeRequiredInt(raw json.RawMessage) (int, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, errors.New("JSON integer is absent or null")
	}
	var value int
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return 0, errors.New("value is not a JSON integer")
	}
	return value, nil
}

func decodeRequiredBool(raw json.RawMessage) (bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false, errors.New("JSON boolean is absent or null")
	}
	var value bool
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return false, errors.New("value is not a JSON boolean")
	}
	return value, nil
}

func decodeExactObject(raw json.RawMessage, allowed ...string) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("JSON object is absent or null")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, errors.New("value is not a JSON object")
	}
	allowedSet := make(map[string]bool, len(allowed))
	for _, key := range allowed {
		allowedSet[key] = true
	}
	for key := range obj {
		if !allowedSet[key] {
			return nil, errors.New("JSON object contains unexpected key")
		}
	}
	return obj, nil
}

func extractGraphQLField(raw json.RawMessage, field string) (json.RawMessage, error) {
	root, err := decodeExactObject(raw, "data", "errors", "extensions")
	if err != nil {
		return nil, fmt.Errorf("%s root malformed: %w", field, err)
	}
	if rawErrors, ok := root["errors"]; ok {
		list, err := decodeNonNullArray(rawErrors)
		if err != nil || len(list) > 0 {
			return nil, fmt.Errorf("%s returned a GraphQL error", field)
		}
	}
	if rawExt, ok := root["extensions"]; ok {
		ext, err := decodeExactObject(rawExt, "damagedEntities")
		if err != nil {
			return nil, fmt.Errorf("%s extensions malformed: %w", field, err)
		}
		if rawDamaged, ok := ext["damagedEntities"]; ok {
			damaged, err := decodeRequiredInt(rawDamaged)
			if err != nil || damaged != 0 {
				return nil, fmt.Errorf("%s reported damaged entities", field)
			}
		}
	}
	rawData, ok := root["data"]
	if !ok {
		return nil, fmt.Errorf("%s data is absent", field)
	}
	data, err := decodeExactObject(rawData, field)
	if err != nil {
		return nil, fmt.Errorf("%s data malformed: %w", field, err)
	}
	value, ok := data[field]
	if !ok {
		return nil, fmt.Errorf("%s result is absent", field)
	}
	return value, nil
}

func probeGraphQL(ctx context.Context, endpoint, worldPrefix, locationPrefix, locationID string) error {
	found := false
	cursor := ""
	seenCursors := make(map[string]bool)
	for page := 0; page < 16; page++ {
		var rawEnvelope json.RawMessage
		if err := postGraphQL(ctx, endpoint,
			`query($prefix:String!,$cursor:String){entitiesByPrefix(prefix:$prefix,limit:999,cursor:$cursor){entities{id} next_cursor}}`,
			map[string]any{"prefix": locationPrefix, "cursor": cursor}, &rawEnvelope); err != nil {
			return err
		}
		rawPage, err := extractGraphQLField(rawEnvelope, "entitiesByPrefix")
		if err != nil {
			return err
		}
		pageObj, err := decodeExactObject(rawPage, "entities", "next_cursor")
		if err != nil {
			return fmt.Errorf("entitiesByPrefix page malformed: %w", err)
		}
		rawEntities, ok := pageObj["entities"]
		if !ok {
			return errors.New("entitiesByPrefix entities is absent")
		}
		entities, err := decodeNonNullArray(rawEntities)
		if err != nil {
			return errors.New("entitiesByPrefix entities is not an array")
		}
		for _, rawEntity := range entities {
			entObj, err := decodeExactObject(rawEntity, "id")
			if err != nil {
				return fmt.Errorf("entitiesByPrefix entity malformed: %w", err)
			}
			rawID, ok := entObj["id"]
			if !ok {
				return errors.New("entitiesByPrefix entity id is missing")
			}
			id, err := decodeRequiredString(rawID)
			if err != nil {
				return errors.New("entitiesByPrefix entity id is missing")
			}
			if id == locationID {
				found = true
				break
			}
		}
		rawCursor, ok := pageObj["next_cursor"]
		if !ok {
			return errors.New("entitiesByPrefix next_cursor is absent")
		}
		nextCursor := ""
		if !isJSONNull(rawCursor) {
			parsedCursor, err := decodeRequiredString(rawCursor)
			if err != nil || parsedCursor == "" {
				return errors.New("entitiesByPrefix next_cursor is malformed")
			}
			nextCursor = parsedCursor
		}
		if found || nextCursor == "" {
			break
		}
		cursor = nextCursor
		if seenCursors[cursor] {
			return errors.New("entitiesByPrefix repeated a cursor")
		}
		seenCursors[cursor] = true
	}
	if !found {
		return errors.New("known Bellweather location is absent")
	}

	var rawPathEnvelope json.RawMessage
	if err := postGraphQL(ctx, endpoint,
		`query($startEntity:String!){pathSearch(startEntity:$startEntity,direction:"outgoing",maxDepth:1,maxNodes:500){entities{id depth} paths{from predicate to} truncated}}`,
		map[string]any{"startEntity": locationID}, &rawPathEnvelope); err != nil {
		return err
	}
	rawPathSearch, err := extractGraphQLField(rawPathEnvelope, "pathSearch")
	if err != nil {
		return err
	}
	return validatePathSearchProbe(rawPathSearch, worldPrefix, locationID)
}

func isSurfaceEntityID(id string) bool {
	if len(id) == 0 || len(id) > maxEntityIDBytes {
		return false
	}
	parts := strings.Split(id, ".")
	if len(parts) != 6 {
		return false
	}
	for _, part := range parts {
		if !surfaceEntityComponent.MatchString(part) {
			return false
		}
	}
	return true
}

func isScopedEntityID(id, worldPrefix string) bool {
	if worldPrefix == "" || !isSurfaceEntityID(id) {
		return false
	}
	parts := strings.Split(id, ".")
	prefixParts := strings.Split(worldPrefix, ".")
	if len(prefixParts) != 3 {
		return false
	}
	return parts[0] == prefixParts[0] && parts[1] == prefixParts[1] && parts[2] == prefixParts[2]
}

func decodeExactPathNode(raw json.RawMessage) (string, int, error) {
	obj, err := decodeExactObject(raw, "id", "depth")
	if err != nil {
		return "", 0, err
	}
	rawID, okID := obj["id"]
	rawDepth, okDepth := obj["depth"]
	if !okID || !okDepth {
		return "", 0, errors.New("pathSearch node missing id or depth")
	}
	id, err := decodeRequiredString(rawID)
	if err != nil {
		return "", 0, errors.New("pathSearch node id is not a string")
	}
	depth, err := decodeRequiredInt(rawDepth)
	if err != nil {
		return "", 0, errors.New("pathSearch node depth is not an int")
	}
	return id, depth, nil
}

func decodeNonNullArray(raw json.RawMessage) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("JSON array is absent or null")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, errors.New("value is not a JSON array")
	}
	return items, nil
}

func validatePathSearchProbe(raw json.RawMessage, worldPrefix, locationID string) error {
	if !isScopedEntityID(locationID, worldPrefix) {
		return errors.New("pathSearch start entity is outside configured world scope")
	}
	obj, err := decodeExactObject(raw, "entities", "paths", "truncated")
	if err != nil {
		return fmt.Errorf("pathSearch result is malformed: %w", err)
	}
	rawTruncated, okTrunc := obj["truncated"]
	if !okTrunc {
		return errors.New("pathSearch truncated field is absent")
	}
	truncated, err := decodeRequiredBool(rawTruncated)
	if err != nil {
		return errors.New("pathSearch truncated field is not a boolean")
	}
	if truncated {
		return errors.New("pathSearch result was truncated")
	}
	rawEntities, okEntities := obj["entities"]
	rawPaths, okPaths := obj["paths"]
	if !okEntities || !okPaths {
		return errors.New("pathSearch entities or paths is absent")
	}
	entities, err := decodeNonNullArray(rawEntities)
	if err != nil {
		return fmt.Errorf("pathSearch entities malformed: %w", err)
	}
	paths, err := decodeNonNullArray(rawPaths)
	if err != nil {
		return fmt.Errorf("pathSearch paths malformed: %w", err)
	}
	if len(entities) == 0 || len(entities) > maxPathSearchNodes {
		return errors.New("pathSearch entity count is outside [1, 500]")
	}
	if len(paths) != len(entities) {
		return errors.New("pathSearch paths do not align with entities")
	}
	startID, startDepth, err := decodeExactPathNode(entities[0])
	if err != nil || startID != locationID || startDepth != 0 {
		return errors.New("pathSearch start entity is missing or mismatched")
	}
	startPath, err := decodeNonNullArray(paths[0])
	if err != nil || len(startPath) != 0 {
		return errors.New("pathSearch start path must be a non-null empty array")
	}

	seen := map[string]bool{locationID: true}
	for idx := 1; idx < len(entities); idx++ {
		nodeID, nodeDepth, err := decodeExactPathNode(entities[idx])
		if err != nil || nodeDepth != 1 {
			return errors.New("pathSearch neighbor depth is missing or not 1")
		}
		if !isScopedEntityID(nodeID, worldPrefix) {
			return errors.New("pathSearch neighbor is outside configured world scope")
		}
		if seen[nodeID] {
			return errors.New("pathSearch repeated a node")
		}
		seen[nodeID] = true

		pathEdges, err := decodeNonNullArray(paths[idx])
		if err != nil || len(pathEdges) != 1 {
			return errors.New("pathSearch depth-1 path is malformed")
		}
		edge, err := decodeExactObject(pathEdges[0], "from", "to", "predicate")
		if err != nil {
			return fmt.Errorf("pathSearch edge malformed: %w", err)
		}
		normalized, ok, err := readRelationshipRepresentation(edge, [3]string{"from", "to", "predicate"})
		if err != nil {
			return err
		}
		if !ok || normalized.From != locationID || normalized.To != nodeID {
			return errors.New("pathSearch edge does not match start and neighbor")
		}
		if !isScopedEntityID(normalized.From, worldPrefix) || !isScopedEntityID(normalized.To, worldPrefix) {
			return errors.New("pathSearch edge endpoint is outside configured world scope")
		}
		if err := vocabulary.ValidatePredicate(vocabulary.Predicate(normalized.Predicate)); err != nil {
			return errors.New("pathSearch edge predicate is not canonical")
		}
	}
	return nil
}

type normalizedRelationship struct{ From, To, Predicate string }

func readRelationshipRepresentation(candidate map[string]json.RawMessage, keys [3]string) (normalizedRelationship, bool, error) {
	if len(candidate) != len(keys) {
		return normalizedRelationship{}, true, errors.New("pathSearch edge contains unexpected members")
	}
	present := false
	for _, key := range keys {
		if _, ok := candidate[key]; ok {
			present = true
		}
	}
	if !present {
		return normalizedRelationship{}, false, nil
	}
	values := [3]string{}
	for index, key := range keys {
		raw, ok := candidate[key]
		if !ok {
			return normalizedRelationship{}, true, errors.New("pathSearch edge contains an incomplete member")
		}
		value, err := decodeRequiredString(raw)
		if err != nil || strings.TrimSpace(value) == "" {
			return normalizedRelationship{}, true, errors.New("pathSearch edge contains an incomplete member")
		}
		values[index] = value
	}
	return normalizedRelationship{From: values[0], To: values[1], Predicate: values[2]}, true, nil
}

func postGraphQL(ctx context.Context, endpoint, query string, variables map[string]any, target any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return fmt.Errorf("encode GraphQL probe: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build GraphQL probe: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := graphqlHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("send GraphQL probe: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GraphQL probe status %d", resp.StatusCode)
	}
	limited := io.LimitReader(resp.Body, maxProbeBody+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return fmt.Errorf("read GraphQL probe: %w", err)
	}
	if len(raw) > maxProbeBody {
		return errors.New("GraphQL probe exceeded response limit")
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return fmt.Errorf("decode GraphQL probe: %w", err)
	}
	return nil
}
