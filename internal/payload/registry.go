package payload

import (
	"errors"
	"fmt"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/payloadregistry"
	"github.com/c360studio/semengine/storage/objectstore"
	// shortcut: mirror core payload registrations into semstreams/payloadregistry for live semstreams processors in boot/testinfra/cmd; remove in #7-#8
	legacymsg "github.com/c360studio/semstreams/message"
	legacypayloadregistry "github.com/c360studio/semstreams/payloadregistry"
	legacyobj "github.com/c360studio/semstreams/storage/objectstore"
)

type payloadSpec struct {
	domain      string
	category    string
	version     string
	description string
	factory     func() any
}

func payloadSpecs() []payloadSpec {
	return []payloadSpec{
		{
			domain: Domain, category: CategoryPlayerAction, version: SchemaVersion,
			description: "Canonical transport-neutral player action",
			factory:     func() any { return &PlayerAction{} },
		},
		{
			domain: Domain, category: CategoryVerdict, version: SchemaVersion,
			description: "Fiction adjudicator verdict with banded effect intents",
			factory:     func() any { return &Verdict{} },
		},
		{
			domain: Domain, category: CategoryCaseDecision, version: SchemaVersion,
			description: "Casekeeper interpretation of a mystery action",
			factory:     func() any { return &CaseDecision{} },
		},
		{
			domain: Domain, category: CategoryCompanionDecision, version: SchemaVersion,
			description: "Prose-free structural companion decision",
			factory:     func() any { return &CompanionDecision{} },
		},
		{
			domain: Domain, category: CategoryAccusationResult, version: SchemaVersion,
			description: "Deterministic non-revealing accusation verification result",
			factory:     func() any { return &AccusationResult{} },
		},
		{
			domain: Domain, category: CategoryRollResult, version: SchemaVersion,
			description: "Seeded deterministic resolution result",
			factory:     func() any { return &RollResult{} },
		},
		{
			domain: Domain, category: CategoryEffectBatch, version: SchemaVersion,
			description: "Validated effect batch for the selected outcome band",
			factory:     func() any { return &EffectBatch{} },
		},
		{
			domain: Domain, category: CategoryTurnManifest, version: SchemaVersion,
			description: "Append-only campaign-ledger manifest for one resolved turn",
			factory:     func() any { return &TurnManifest{} },
		},
		{
			domain: Domain, category: CategoryWorldEntity, version: SchemaVersion,
			description: "Materialized world entity from a template package (Graphable)",
			factory:     func() any { return &WorldEntity{} },
		},
		{
			domain: Domain, category: CategoryTurnResult, version: SchemaVersion,
			description: "Canonical terminal turn result for the public player protocol",
			factory:     func() any { return &TurnResult{} },
		},
		{
			domain: Domain, category: CategoryPersonaTask, version: SchemaVersion,
			description: "Bounded persona task request on the AGENT stream",
			factory:     func() any { return &TaskMessage{} },
		},
		{
			domain: Domain, category: CategoryLoopFailed, version: SchemaVersion,
			description: "Terminal persona loop failure or iteration-cap exhaustion event",
			factory:     func() any { return &LoopFailedEvent{} },
		},
		{
			domain: Domain, category: CategoryModelCall, version: SchemaVersion,
			description: "Attributable per-call LLM spend event",
			factory:     func() any { return &ModelCallEvent{} },
		},
	}
}

// RegisterPayloads registers every SemMachina turn-loop payload with the
// supplied SemEngine registry. Call it at binary bootstrap, after explicit
// substrate registrations (message.RegisterPayloads, objectstore.RegisterPayloads)
// and before component lifecycle starts, then plumb the registry through
// component.Dependencies.PayloadRegistry.
func RegisterPayloads(reg *payloadregistry.Registry) error {
	var errs []error
	for _, s := range payloadSpecs() {
		r := &payloadregistry.Registration{
			Domain: s.domain, Category: s.category, Version: s.version,
			Description: s.description, Factory: s.factory,
		}
		if err := reg.Register(r); err != nil {
			errs = append(errs, fmt.Errorf("register %s: %w", r.MessageType(), err))
		}
	}
	return errors.Join(errs...)
}

// RegisterAllPayloads registers SemEngine's explicit substrate payloads
// (message + objectstore) together with SemMachina's core payloads.
func RegisterAllPayloads(reg *payloadregistry.Registry) error {
	return errors.Join(
		message.RegisterPayloads(reg),
		objectstore.RegisterPayloads(reg),
		RegisterPayloads(reg),
	)
}

// RegisterLegacyPayloads mirrors the same core payload definitions into a
// legacy semstreams payload registry alongside explicit per-package legacy
// substrate registrations for live semstreams processor consumers until issues
// #7-#8 migrate them to SemEngine.
// shortcut: remove in #7-#8 when semstreams component/service managers leave boot/testinfra/cmd
func RegisterLegacyPayloads(reg *legacypayloadregistry.Registry) error {
	errs := []error{
		legacymsg.RegisterPayloads(reg),
		legacyobj.RegisterPayloads(reg),
	}
	for _, s := range payloadSpecs() {
		factory := s.factory
		r := &legacypayloadregistry.Registration{
			Domain: s.domain, Category: s.category, Version: s.version,
			Description: s.description,
			Factory:     func() any { return wrapLegacyPayload(factory()) },
		}
		if err := reg.Register(r); err != nil {
			errs = append(errs, fmt.Errorf("register legacy %s: %w", r.MessageType(), err))
		}
	}
	return errors.Join(errs...)
}

type legacyPayloadAdapter struct {
	inner message.Payload
}

func (a *legacyPayloadAdapter) Schema() legacymsg.Type {
	t := a.inner.Schema()
	return legacymsg.Type{Domain: t.Domain, Category: t.Category, Version: t.Version}
}

func (a *legacyPayloadAdapter) Validate() error                { return a.inner.Validate() }
func (a *legacyPayloadAdapter) MarshalJSON() ([]byte, error)   { return a.inner.MarshalJSON() }
func (a *legacyPayloadAdapter) UnmarshalJSON(raw []byte) error { return a.inner.UnmarshalJSON(raw) }

type legacyGraphablePayloadAdapter struct {
	legacyPayloadAdapter
	graphable graph.Graphable
}

func (a *legacyGraphablePayloadAdapter) EntityID() string { return a.graphable.EntityID() }

func (a *legacyGraphablePayloadAdapter) Triples() []legacymsg.Triple {
	src := a.graphable.Triples()
	out := make([]legacymsg.Triple, len(src))
	for i, tr := range src {
		legacy := legacymsg.Triple{
			Subject:    tr.Subject,
			Predicate:  tr.Predicate,
			Object:     tr.Object,
			Source:     tr.Source,
			Timestamp:  tr.Timestamp,
			Confidence: tr.Confidence,
			Context:    tr.Context,
			Datatype:   tr.Datatype,
		}
		if tr.ExpiresAt != nil {
			exp := *tr.ExpiresAt
			legacy.ExpiresAt = &exp
		}
		out[i] = legacy
	}
	return out
}

type legacyIndexingGraphableAdapter struct {
	legacyGraphablePayloadAdapter
	profiler message.IndexingProfiler
}

func (a *legacyIndexingGraphableAdapter) IndexingProfile() string {
	return a.profiler.IndexingProfile()
}

func wrapLegacyPayload(v any) any {
	p, ok := v.(message.Payload)
	if !ok {
		return v
	}
	if g, ok := v.(graph.Graphable); ok {
		base := legacyGraphablePayloadAdapter{
			legacyPayloadAdapter: legacyPayloadAdapter{inner: p},
			graphable:            g,
		}
		if profiler, ok := v.(message.IndexingProfiler); ok {
			return &legacyIndexingGraphableAdapter{
				legacyGraphablePayloadAdapter: base,
				profiler:                      profiler,
			}
		}
		return &base
	}
	return &legacyPayloadAdapter{inner: p}
}
