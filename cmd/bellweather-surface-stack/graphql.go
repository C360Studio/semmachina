package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	semtypes "github.com/c360studio/semengine/pkg/types"

	"github.com/c360studio/semmachina/internal/vocabulary"
)

const (
	maxProbeBody       = 1 << 20
	maxPathSearchNodes = 500
)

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

type graphqlExtensions struct {
	DamagedEntities int `json:"damagedEntities"`
}

func probeGraphQL(ctx context.Context, endpoint, worldPrefix, locationPrefix, locationID string) error {
	found := false
	cursor := ""
	seenCursors := make(map[string]bool)
	for page := 0; page < 16; page++ {
		var prefixResponse struct {
			Data struct {
				Page struct {
					Entities []struct {
						ID string `json:"id"`
					} `json:"entities"`
					NextCursor string `json:"next_cursor"`
				} `json:"entitiesByPrefix"`
			} `json:"data"`
			Errors []struct {
				Message string `json:"message"`
			} `json:"errors"`
			Extensions *graphqlExtensions `json:"extensions"`
		}
		if err := postGraphQL(ctx, endpoint,
			`query($prefix:String!,$cursor:String){entitiesByPrefix(prefix:$prefix,limit:999,cursor:$cursor){entities{id} next_cursor}}`,
			map[string]any{"prefix": locationPrefix, "cursor": cursor}, &prefixResponse); err != nil {
			return err
		}
		if len(prefixResponse.Errors) != 0 {
			return errors.New("entitiesByPrefix returned a GraphQL error")
		}
		if prefixResponse.Extensions != nil && prefixResponse.Extensions.DamagedEntities > 0 {
			return errors.New("entitiesByPrefix reported damaged entities")
		}
		for _, entity := range prefixResponse.Data.Page.Entities {
			if entity.ID == locationID {
				found = true
				break
			}
		}
		if found || prefixResponse.Data.Page.NextCursor == "" {
			break
		}
		cursor = prefixResponse.Data.Page.NextCursor
		if seenCursors[cursor] {
			return errors.New("entitiesByPrefix repeated a cursor")
		}
		seenCursors[cursor] = true
	}
	if !found {
		return errors.New("known Bellweather location is absent")
	}

	var pathResponse struct {
		Data struct {
			PathSearch json.RawMessage `json:"pathSearch"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
		Extensions *graphqlExtensions `json:"extensions"`
	}
	if err := postGraphQL(ctx, endpoint,
		`query($startEntity:String!){pathSearch(startEntity:$startEntity,direction:"outgoing",maxDepth:1,maxNodes:500){entities{id depth} paths{from predicate to} truncated}}`,
		map[string]any{"startEntity": locationID}, &pathResponse); err != nil {
		return err
	}
	if len(pathResponse.Errors) != 0 {
		return errors.New("pathSearch returned a GraphQL error")
	}
	if pathResponse.Extensions != nil && pathResponse.Extensions.DamagedEntities > 0 {
		return errors.New("pathSearch reported damaged entities")
	}
	return validatePathSearchProbe(pathResponse.Data.PathSearch, worldPrefix, locationID)
}

func isScopedEntityID(id, worldPrefix string) bool {
	if worldPrefix == "" || semtypes.ValidateEntityID(id) != nil {
		return false
	}
	parts := strings.Split(id, ".")
	prefixParts := strings.Split(worldPrefix, ".")
	if len(prefixParts) != 3 || len(parts) != 6 {
		return false
	}
	return parts[0] == prefixParts[0] && parts[1] == prefixParts[1] && parts[2] == prefixParts[2]
}

func validatePathSearchProbe(raw json.RawMessage, worldPrefix, locationID string) error {
	if !isScopedEntityID(locationID, worldPrefix) {
		return errors.New("pathSearch start entity is outside configured world scope")
	}
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return errors.New("pathSearch result is absent")
	}
	var result struct {
		Entities []struct {
			ID    string `json:"id"`
			Depth *int   `json:"depth"`
		} `json:"entities"`
		Paths     []json.RawMessage `json:"paths"`
		Truncated *bool             `json:"truncated"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return errors.New("pathSearch result is malformed")
	}
	if result.Truncated == nil {
		return errors.New("pathSearch truncated field is absent")
	}
	if *result.Truncated {
		return errors.New("pathSearch result was truncated")
	}
	if len(result.Entities) == 0 || len(result.Entities) > maxPathSearchNodes {
		return errors.New("pathSearch entity count is outside [1, 500]")
	}
	if result.Entities[0].ID != locationID || result.Entities[0].Depth == nil || *result.Entities[0].Depth != 0 {
		return errors.New("pathSearch start entity is missing or mismatched")
	}
	if len(result.Paths) != len(result.Entities) || !bytes.Equal(bytes.TrimSpace(result.Paths[0]), []byte("[]")) {
		return errors.New("pathSearch paths do not align with entities")
	}
	seen := map[string]bool{locationID: true}
	for idx := 1; idx < len(result.Entities); idx++ {
		node := result.Entities[idx]
		if node.Depth == nil || *node.Depth != 1 {
			return errors.New("pathSearch neighbor depth is missing or not 1")
		}
		if !isScopedEntityID(node.ID, worldPrefix) {
			return errors.New("pathSearch neighbor is outside configured world scope")
		}
		if seen[node.ID] {
			return errors.New("pathSearch repeated a node")
		}
		seen[node.ID] = true

		if bytes.Equal(bytes.TrimSpace(result.Paths[idx]), []byte("null")) {
			return errors.New("pathSearch depth-1 path is null")
		}
		var path []map[string]json.RawMessage
		if err := json.Unmarshal(result.Paths[idx], &path); err != nil || len(path) != 1 {
			return errors.New("pathSearch depth-1 path is malformed")
		}
		edge := path[0]
		for _, retired := range []string{"from_entity_id", "to_entity_id", "edge_type"} {
			if _, present := edge[retired]; present {
				return errors.New("pathSearch edge contains a retired beta.159 member")
			}
		}
		normalized, ok, err := readRelationshipRepresentation(edge, [3]string{"from", "to", "predicate"})
		if err != nil {
			return err
		}
		if !ok || normalized.From != locationID || normalized.To != node.ID {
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
		if !ok || json.Unmarshal(raw, &values[index]) != nil || strings.TrimSpace(values[index]) == "" {
			return normalizedRelationship{}, true, errors.New("pathSearch edge contains an incomplete member")
		}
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
