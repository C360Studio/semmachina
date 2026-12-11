package payload

import (
	"errors"
	"fmt"

	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/payloadregistry"
	"github.com/c360studio/semengine/pkg/lifecycle"
	"github.com/c360studio/semengine/storage/objectstore"
)

// entityProvenancePayload is a minimal message.Payload carrier for entity-only
// projection-contract MessageTypes (never published on wire streams) that
// SemEngine's graph-ingest validates against the deployment PayloadRegistry on
// entity.create.
type entityProvenancePayload struct {
	schema message.Type
}

func (p *entityProvenancePayload) Schema() message.Type       { return p.schema }
func (*entityProvenancePayload) Validate() error              { return nil }
func (*entityProvenancePayload) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }
func (*entityProvenancePayload) UnmarshalJSON([]byte) error   { return nil }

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

func entityProvenanceSpecs() []payloadSpec {
	return []payloadSpec{
		{
			domain: Domain, category: CategoryCampaignEntity, version: SchemaVersion,
			description: "Campaign entity provenance envelope for atomic entity.create",
			factory: func() any {
				return &entityProvenancePayload{schema: message.Type{Domain: Domain, Category: CategoryCampaignEntity, Version: SchemaVersion}}
			},
		},
		{
			domain: Domain, category: CategoryTurnState, version: SchemaVersion,
			description: "Turn entity provenance envelope for atomic entity.create",
			factory:     func() any { return &TurnState{} },
		},
		{
			domain: Domain, category: "knowledge_grant_entity", version: SchemaVersion,
			description: "Knowledge grant entity provenance envelope for atomic entity.create",
			factory: func() any {
				return &entityProvenancePayload{schema: message.Type{Domain: Domain, Category: "knowledge_grant_entity", Version: SchemaVersion}}
			},
		},
		{
			domain: Domain, category: "revelation_receipt_entity", version: SchemaVersion,
			description: "Revelation receipt entity provenance envelope for atomic entity.create",
			factory: func() any {
				return &entityProvenancePayload{schema: message.Type{Domain: Domain, Category: "revelation_receipt_entity", Version: SchemaVersion}}
			},
		},
		{
			domain: Domain, category: CategoryChronicleEntity, version: SchemaVersion,
			description: "Chronicle lore entity provenance envelope for atomic entity.create",
			factory: func() any {
				return &entityProvenancePayload{schema: message.Type{Domain: Domain, Category: CategoryChronicleEntity, Version: SchemaVersion}}
			},
		},
	}
}

func registerEntityProvenancePayloads(reg *payloadregistry.Registry) error {
	var errs []error
	for _, s := range entityProvenanceSpecs() {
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
// (message + objectstore + lifecycle), SemMachina's wire payloads, and
// SemMachina's entity.create provenance envelopes.
func RegisterAllPayloads(reg *payloadregistry.Registry) error {
	return errors.Join(
		message.RegisterPayloads(reg),
		objectstore.RegisterPayloads(reg),
		lifecycle.RegisterPayloads(reg),
		RegisterPayloads(reg),
		registerEntityProvenancePayloads(reg),
	)
}
